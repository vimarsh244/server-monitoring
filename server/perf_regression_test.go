package main

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

func TestQuerySeriesScanMatchesGroupBy(t *testing.T) {
	s := openTestStore(t)
	base, reports := seedSeriesFixture(t, s)
	ctx := context.Background()
	pointTS := reports[10].TS
	cases := []struct {
		name               string
		since, until, step int64
	}{
		{"scan-5s-partial", base + 1234, base + 4000, 5},
		{"scan-30s-gaps-dups", base + 7, base + 3*3600 + 11, 30},
		{"scan-300s", base, base + 12*3600, 300},
		{"scan-single-point", pointTS, pointTS, 30},
		{"scan-no-data", base + 30*86400, base + 31*86400, 30},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			scanPts, err := s.querySeriesScan(ctx, seriesFixtureDevice, c.since, c.until, c.step)
			if err != nil {
				t.Fatalf("querySeriesScan: %v", err)
			}
			if scanPts == nil {
				t.Fatal("querySeriesScan returned nil points")
			}
			groupPts, err := s.querySeriesGroupBy(ctx, seriesFixtureDevice, c.since, c.until, c.step)
			if err != nil {
				t.Fatalf("querySeriesGroupBy: %v", err)
			}
			compareSeries(t, c.name, scanPts, groupPts)

			// QuerySeries must route short non-negative windows through the scan.
			got, err := s.QuerySeries(ctx, seriesFixtureDevice, c.since, c.until, c.step)
			if err != nil {
				t.Fatalf("QuerySeries: %v", err)
			}
			compareSeries(t, c.name+" via QuerySeries", got, groupPts)
		})
	}
}

func TestQuerySparkMatchesReference(t *testing.T) {
	s := openTestStore(t)
	_, reports := seedSeriesFixture(t, s)
	ctx := context.Background()
	now := reports[len(reports)-1].TS + 5
	cases := []struct {
		name               string
		since, until, step int64
	}{
		{"spark-1h-120s", now - 3600, now, 120},
		{"spark-30s", now - 2*3600, now, 30},
		{"spark-no-data", now + 86400, now + 2*86400, 120},
		{"spark-single-point", reports[10].TS, reports[10].TS, 120},
		{"spark-negative-fallback", -1000, 1000, 120},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := s.QuerySpark(ctx, seriesFixtureDevice, c.since, c.until, c.step)
			if err != nil {
				t.Fatalf("QuerySpark: %v", err)
			}
			if got == nil || got.CPU == nil || got.Mem == nil || got.Disk == nil {
				t.Fatalf("QuerySpark returned nil spark/slices: %#v", got)
			}
			want := sparkFromSeries(referenceSeries(reports, c.since, c.until, c.step))
			for _, pair := range []struct {
				metric    string
				got, want []float64
			}{
				{"cpu", got.CPU, want.CPU}, {"mem", got.Mem, want.Mem}, {"disk", got.Disk, want.Disk},
			} {
				if len(pair.got) != len(pair.want) {
					t.Fatalf("%s length = %d, want %d", pair.metric, len(pair.got), len(pair.want))
				}
				for i := range pair.want {
					if diff := pair.got[i] - pair.want[i]; diff > 0.0101 || diff < -0.0101 {
						t.Fatalf("%s[%d] = %v, want %v", pair.metric, i, pair.got[i], pair.want[i])
					}
				}
			}
		})
	}
}

func TestSaveReportPreparedWritePath(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	dev, err := s.CreateDevice(ctx, "prep-device", "enroll-key-hash", 1000)
	if err != nil {
		t.Fatalf("CreateDevice: %v", err)
	}
	first := ReportInput{
		CPU: 12.5, Mem: 42.5, Disk: 61.2, MemUsed: 1, MemTotal: 2, DiskUsed: 3, DiskTotal: 4,
		Load1: 0.4, Uptime: 100, Cores: 4,
		TopCPU: []Process{{Name: "postgres", PID: 1, CPU: 1.2, Mem: 2}},
		TopMem: []Process{{Name: "node", PID: 2, CPU: 3.4, Mem: 5}},
	}
	if err := s.SaveReport(ctx, dev.ID, dev.TokenHash, "10.0.0.1", "v1", first, 1100); err != nil {
		t.Fatalf("SaveReport first: %v", err)
	}
	second := ReportInput{
		CPU: 55.5, Mem: 66.5, Disk: 77.5, MemUsed: 5, MemTotal: 6, DiskUsed: 7, DiskTotal: 8,
		Load1: 1.5, Uptime: 200, Cores: 8,
		TopCPU: []Process{{Name: "caddy", PID: 3, CPU: 2.5, Mem: 4}},
		TopMem: []Process{{Name: "redis", PID: 4, CPU: 0.5, Mem: 9}},
	}
	// Empty agent_version must keep the previously stored version.
	if err := s.SaveReport(ctx, dev.ID, dev.TokenHash, "10.0.0.2", "", second, 1140); err != nil {
		t.Fatalf("SaveReport second: %v", err)
	}
	latest, err := s.GetLatestReport(ctx, dev.ID)
	if err != nil || latest == nil {
		t.Fatalf("GetLatestReport: %v, %+v", err, latest)
	}
	if latest.TS != 1140 || latest.CPU != 55.5 || latest.Mem != 66.5 || latest.Disk != 77.5 {
		t.Fatalf("latest report mismatch: %+v", latest)
	}
	if len(latest.TopCPU) != 1 || latest.TopCPU[0].Name != "caddy" || len(latest.TopMem) != 1 || latest.TopMem[0].Name != "redis" {
		t.Fatalf("latest processes mismatch: cpu=%+v mem=%+v", latest.TopCPU, latest.TopMem)
	}
	var reportCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM reports WHERE device_id = ?`, dev.ID).Scan(&reportCount); err != nil {
		t.Fatalf("count reports: %v", err)
	}
	if reportCount != 2 {
		t.Fatalf("report count = %d, want 2", reportCount)
	}
	var lastSeen int64
	var lastIP, agentVersion string
	if err := s.db.QueryRow(`SELECT last_seen, last_ip, agent_version FROM devices WHERE id = ?`, dev.ID).Scan(&lastSeen, &lastIP, &agentVersion); err != nil {
		t.Fatalf("read device: %v", err)
	}
	if lastSeen != 1140 || lastIP != "10.0.0.2" || agentVersion != "v1" {
		t.Fatalf("device update mismatch: last_seen=%d last_ip=%q agent_version=%q", lastSeen, lastIP, agentVersion)
	}
	s.stmtMu.Lock()
	for _, key := range []string{"save-report", "save-processes", "save-device-seen"} {
		if s.stmts[key] == nil {
			t.Errorf("prepared statement %q was not cached", key)
		}
	}
	s.stmtMu.Unlock()
}

func TestConcurrentReadsAndWritesWithConnectionPool(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	dev, err := s.CreateDevice(ctx, "concurrent-device", "concurrent-enroll-hash", 1000)
	if err != nil {
		t.Fatalf("CreateDevice: %v", err)
	}
	rep := ReportInput{
		CPU: 12.5, Mem: 42.5, Disk: 61.2, MemUsed: 1, MemTotal: 2, DiskUsed: 3, DiskTotal: 4,
		Load1: 0.4, Uptime: 100, Cores: 4,
		TopCPU: []Process{{Name: "postgres", PID: 1, CPU: 1.2, Mem: 2}},
		TopMem: []Process{{Name: "postgres", PID: 1, CPU: 1.2, Mem: 2}},
	}
	const writers = 4
	const readerWorkers = 4
	const writesPerWriter = 15
	errCh := make(chan error, writers+readerWorkers+1)
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < writesPerWriter; i++ {
				ts := int64(1000 + w*writesPerWriter + i)
				if err := s.SaveReport(ctx, dev.ID, dev.TokenHash, fmt.Sprintf("10.0.0.%d", w+1), "v1", rep, ts); err != nil {
					errCh <- fmt.Errorf("writer %d save report: %w", w, err)
					return
				}
			}
		}(w)
	}
	for r := 0; r < readerWorkers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := s.GetSettings(ctx); err != nil {
					errCh <- fmt.Errorf("get settings: %w", err)
					return
				}
				if _, err := s.ListDevices(ctx); err != nil {
					errCh <- fmt.Errorf("list devices: %w", err)
					return
				}
				if _, err := s.GetLatestReport(ctx, dev.ID); err != nil {
					errCh <- fmt.Errorf("get latest: %w", err)
					return
				}
				// Short window uses the ordered index scan while writers append.
				if _, err := s.QuerySeries(ctx, dev.ID, 0, 2000, 30); err != nil {
					errCh <- fmt.Errorf("query series: %w", err)
					return
				}
			}
		}()
	}
	// CreateDevice reads then inserts inside one transaction; with a pooled
	// connection this exercises BEGIN IMMEDIATE + busy_timeout under contention.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 4; i++ {
			if _, err := s.CreateDevice(ctx, fmt.Sprintf("concurrent-new-%d", i), fmt.Sprintf("concurrent-new-hash-%d", i), 1000); err != nil {
				errCh <- fmt.Errorf("create device %d: %w", i, err)
				return
			}
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM reports WHERE device_id = ?`, dev.ID).Scan(&count); err != nil {
		t.Fatalf("count reports: %v", err)
	}
	if count != writers*writesPerWriter {
		t.Fatalf("report count = %d, want %d", count, writers*writesPerWriter)
	}
}
