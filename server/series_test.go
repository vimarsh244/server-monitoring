package main

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := openStore(filepath.Join(t.TempDir(), "series-test.db"))
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

const seriesFixtureDevice = "fixture-device-01"

// seedSeriesFixture writes a device with ~37 hours of irregular reports,
// including gaps, partial buckets and duplicate timestamps. The span is wide
// enough to exercise the range-scan path at step=600 (which needs more than a
// dozen hours of history) while staying under the compound-select cap.
func seedSeriesFixture(t *testing.T, s *Store) (int64, []Report) {
	t.Helper()
	const base int64 = 1_800_000_000
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO devices (id, name, token_hash, created_at, hostname, os, arch, agent_version)
		VALUES (?, 'fixture-01', ?, ?, 'fixture-01', 'Linux', 'amd64', 'test')`,
		seriesFixtureDevice, "fixture-token-hash", base-86400); err != nil {
		t.Fatalf("insert device: %v", err)
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO reports (device_id, ts, cpu, mem, disk, load1, uptime, cores)
		VALUES (?, ?, ?, ?, ?, ?, 1000, 4)`)
	if err != nil {
		t.Fatalf("prepare insert: %v", err)
	}
	defer stmt.Close()

	reports := make([]Report, 0, 1600)
	ts := base
	for i := 0; i < 1500; i++ {
		// Cycle gaps through 30/60/90/120/150s so buckets have irregular counts.
		ts += int64(30 + (i*7)%5*30)
		r := Report{
			TS:    ts,
			CPU:   round2(15 + float64(i%89)*0.71),
			Mem:   round2(35 + float64(i%67)*0.47),
			Disk:  round2(40 + float64(i%41)*0.33),
			Load1: round2(0.1 + float64(i%23)*0.07),
		}
		reports = append(reports, r)
		if _, err := stmt.ExecContext(ctx, seriesFixtureDevice, r.TS, r.CPU, r.Mem, r.Disk, r.Load1); err != nil {
			t.Fatalf("insert report: %v", err)
		}
		// Every so often two reports land in the same second.
		if i%113 == 0 {
			dup := r
			dup.CPU = round2(r.CPU + 3.25)
			dup.Mem = round2(r.Mem + 1.5)
			dup.Load1 = round2(r.Load1 + 0.4)
			reports = append(reports, dup)
			if _, err := stmt.ExecContext(ctx, seriesFixtureDevice, dup.TS, dup.CPU, dup.Mem, dup.Disk, dup.Load1); err != nil {
				t.Fatalf("insert duplicate report: %v", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit fixture: %v", err)
	}
	return base, reports
}

// referenceSeries computes the documented series contract directly from the
// raw reports: filter to [since, until], bucket by (ts/step)*step on the Unix
// epoch grid, average each metric, round to two decimals, drop empty buckets
// and order ascending.
func referenceSeries(reports []Report, since, until, step int64) []SeriesPoint {
	type acc struct {
		cpu, mem, disk, load float64
		n                    int
	}
	buckets := map[int64]*acc{}
	for _, r := range reports {
		if r.TS < since || r.TS > until {
			continue
		}
		b := (r.TS / step) * step
		a := buckets[b]
		if a == nil {
			a = &acc{}
			buckets[b] = a
		}
		a.cpu += r.CPU
		a.mem += r.Mem
		a.disk += r.Disk
		a.load += r.Load1
		a.n++
	}
	points := make([]SeriesPoint, 0, len(buckets))
	for b, a := range buckets {
		n := float64(a.n)
		points = append(points, SeriesPoint{
			T:    b,
			CPU:  round2(a.cpu / n),
			Mem:  round2(a.mem / n),
			Disk: round2(a.disk / n),
			Load: round2(a.load / n),
			N:    a.n,
		})
	}
	// Insertion sort keeps the reference dependency-free and stable.
	for i := 1; i < len(points); i++ {
		for j := i; j > 0 && points[j].T < points[j-1].T; j-- {
			points[j], points[j-1] = points[j-1], points[j]
		}
	}
	return points
}

func compareSeries(t *testing.T, label string, got, want []SeriesPoint) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s: points must be an empty slice, got nil", label)
	}
	if len(got) != len(want) {
		t.Fatalf("%s: got %d points, want %d\ngot:  %+v\nwant: %+v", label, len(got), len(want), got, want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.T != w.T || g.N != w.N {
			t.Fatalf("%s: point %d bucket/count mismatch: got t=%d n=%d, want t=%d n=%d", label, i, g.T, g.N, w.T, w.N)
		}
		for _, pair := range []struct {
			name      string
			got, want float64
		}{
			{"cpu", g.CPU, w.CPU}, {"mem", g.Mem, w.Mem}, {"disk", g.Disk, w.Disk}, {"load", g.Load, w.Load},
		} {
			if math.Abs(pair.got-pair.want) > 0.0101 {
				t.Fatalf("%s: point %d (bucket %d) %s = %v, want %v", label, i, g.T, pair.name, pair.got, pair.want)
			}
		}
	}
}

func TestQuerySeriesMatchesReference(t *testing.T) {
	s := openTestStore(t)
	base, reports := seedSeriesFixture(t, s)
	ctx := context.Background()
	pointTS := reports[10].TS

	cases := []struct {
		name               string
		since, until, step int64
		forcesRangeScan    bool
	}{
		{"group-5s-partial", base + 1234, base + 4000, 5, false},
		{"group-30s", base + 7, base + 3*3600 + 11, 30, false},
		{"group-300s", base, base + 12*3600, 300, false},
		{"range-600s", base + 13, base + 36*3600 + 91, 600, true},
		{"range-3600s", base + 59, base + 37*3600, 3600, true},
		{"range-14400s", base + 7, base + 37*3600 + 13, 14400, true},
		{"range-86400s", base + 1, base + 37*3600, 86400, true},
		{"range-single-point", pointTS, pointTS, 600, true},
		{"range-no-data", base + 30*86400, base + 31*86400, 3600, true},
		{"group-fallback-over-union-cap", base + 13, base + 50*3600, 600, false},
		{"group-no-data", base + 30*86400, base + 31*86400, 30, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := s.QuerySeries(ctx, seriesFixtureDevice, c.since, c.until, c.step)
			if err != nil {
				t.Fatalf("QuerySeries: %v", err)
			}
			want := referenceSeries(reports, c.since, c.until, c.step)
			compareSeries(t, c.name, got, want)

			// On the range-scan path, also assert it agrees with the
			// GROUP BY implementation for the exact same inputs.
			if c.forcesRangeScan {
				first := (c.since / c.step) * c.step
				buckets := int((c.until-first)/c.step) + 1
				if c.since < 0 || buckets <= 0 || buckets > seriesUnionMaxBuckets {
					t.Fatalf("case %s does not fit the range-scan path: buckets=%d", c.name, buckets)
				}
				rangePts, err := s.querySeriesRangeScan(ctx, seriesFixtureDevice, c.since, c.until, c.step, first, buckets)
				if err != nil {
					t.Fatalf("querySeriesRangeScan: %v", err)
				}
				groupPts, err := s.querySeriesGroupBy(ctx, seriesFixtureDevice, c.since, c.until, c.step)
				if err != nil {
					t.Fatalf("querySeriesGroupBy: %v", err)
				}
				compareSeries(t, c.name+" range-vs-group", rangePts, groupPts)
			}
		})
	}

	t.Run("until-before-since", func(t *testing.T) {
		got, err := s.QuerySeries(ctx, seriesFixtureDevice, base+1000, base, 600)
		if err != nil {
			t.Fatalf("QuerySeries: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("expected empty non-nil series, got %#v", got)
		}
	})

	t.Run("unknown-device", func(t *testing.T) {
		got, err := s.QuerySeries(ctx, "does-not-exist", base, base+3600, 600)
		if err != nil {
			t.Fatalf("QuerySeries: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("expected empty non-nil series, got %#v", got)
		}
	})
}

func TestOverviewAndDeviceSeriesMatchReference(t *testing.T) {
	s := openTestStore(t)
	_, reports := seedSeriesFixture(t, s)
	now := reports[len(reports)-1].TS + 5

	cfg := Config{
		AdminPassword: "correct-horse-battery",
		CookieSecure:  "false",
		TrustProxy:    "auto",
		Version:       "test",
	}
	srv := newServer(cfg, s, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.now = func() time.Time { return time.Unix(now, 0) }
	const testCookie = "series-test-session-token"
	if err := s.CreateSession(context.Background(), hashToken(testCookie), srv.auth.PasswordFingerprint(), now, now+3600); err != nil {
		t.Fatalf("create session: %v", err)
	}
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: testCookie})
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d body %s", path, w.Code, w.Body.String())
		}
		return w
	}

	// Overview sparkline: last hour, 120s buckets, matching the handler's
	// chooseStep(3600, 30).
	ov := decode[overviewResponse](t, get("/api/overview").Body.Bytes())
	if len(ov.Devices) != 1 {
		t.Fatalf("expected 1 device, got %d", len(ov.Devices))
	}
	wantSpark := sparkFromSeries(referenceSeries(reports, now-3600, now, 120))
	gotSpark := ov.Devices[0].Spark
	if gotSpark == nil {
		t.Fatal("overview spark missing")
	}
	for _, pair := range []struct {
		name      string
		got, want []float64
	}{
		{"cpu", gotSpark.CPU, wantSpark.CPU}, {"mem", gotSpark.Mem, wantSpark.Mem}, {"disk", gotSpark.Disk, wantSpark.Disk},
	} {
		if len(pair.got) != len(pair.want) {
			t.Fatalf("spark %s length = %d, want %d", pair.name, len(pair.got), len(pair.want))
		}
		for i := range pair.want {
			if math.Abs(pair.got[i]-pair.want[i]) > 0.0101 {
				t.Fatalf("spark %s[%d] = %v, want %v", pair.name, i, pair.got[i], pair.want[i])
			}
		}
	}

	// Device 24h range uses the range-scan path (step 600).
	detail := decode[deviceResponse](t, get("/api/devices/"+seriesFixtureDevice+"?range=24h").Body.Bytes())
	wantSeries := referenceSeries(reports, now-86400, now, 600)
	if detail.Series.Step != 600 || detail.Series.Until != now || detail.Series.Since != now-86400 {
		t.Fatalf("unexpected series window: %+v", detail.Series)
	}
	compareSeries(t, "device-24h", detail.Series.Points, wantSeries)
}

func TestMigrateFromV1ToCoveringIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	raw := `
CREATE TABLE settings (key TEXT PRIMARY KEY, value INTEGER NOT NULL);
INSERT INTO settings(key, value) VALUES ('interval_seconds',30),('offline_after_misses',3),('retention_days',30),('config_version',1);
CREATE TABLE devices (id TEXT PRIMARY KEY, name TEXT NOT NULL COLLATE NOCASE UNIQUE, token_hash TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL, last_seen INTEGER, last_ip TEXT NOT NULL DEFAULT '', hostname TEXT NOT NULL DEFAULT '', os TEXT NOT NULL DEFAULT '', kernel TEXT NOT NULL DEFAULT '', arch TEXT NOT NULL DEFAULT '', agent_version TEXT NOT NULL DEFAULT '', interval_override INTEGER);
CREATE TABLE reports (id INTEGER PRIMARY KEY AUTOINCREMENT, device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE, ts INTEGER NOT NULL, cpu REAL NOT NULL, mem REAL NOT NULL, disk REAL NOT NULL, mem_used INTEGER NOT NULL DEFAULT 0, mem_total INTEGER NOT NULL DEFAULT 0, disk_used INTEGER NOT NULL DEFAULT 0, disk_total INTEGER NOT NULL DEFAULT 0, load1 REAL NOT NULL DEFAULT 0, uptime INTEGER NOT NULL DEFAULT 0, cores INTEGER NOT NULL DEFAULT 0);
CREATE INDEX idx_reports_device_ts ON reports(device_id, ts);
CREATE INDEX idx_reports_ts ON reports(ts);
CREATE TABLE device_processes (device_id TEXT PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE, top_cpu TEXT NOT NULL DEFAULT '[]', top_mem TEXT NOT NULL DEFAULT '[]');
INSERT INTO devices (id, name, token_hash, created_at, last_seen) VALUES ('v1device00000001', 'legacy', 'legacyhash', 1000, 2000);
INSERT INTO reports (device_id, ts, cpu, mem, disk, load1, cores) VALUES ('v1device00000001', 2000, 12.5, 42.5, 61.2, 0.4, 4);
INSERT INTO device_processes (device_id, top_cpu, top_mem) VALUES ('v1device00000001', '[{"name":"postgres","pid":1,"cpu":1.5,"mem":10}]', '[]');
PRAGMA user_version = 1;`
	if _, err := db.Exec(raw); err != nil {
		db.Close()
		t.Fatalf("seed v1 schema: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	store, err := openStore(path)
	if err != nil {
		t.Fatalf("openStore migrate: %v", err)
	}
	defer store.Close()

	var version int
	if err := store.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatalf("read version: %v", err)
	}
	if version != schemaVersion {
		t.Fatalf("user_version = %d, want %d", version, schemaVersion)
	}
	var oldCount, newCount int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_reports_device_ts'`).Scan(&oldCount); err != nil {
		t.Fatalf("check old index: %v", err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_reports_device_ts_metrics'`).Scan(&newCount); err != nil {
		t.Fatalf("check new index: %v", err)
	}
	if oldCount != 0 || newCount != 1 {
		t.Fatalf("index migration wrong: old=%d new=%d", oldCount, newCount)
	}
	var indexSQL string
	if err := store.db.QueryRow(`SELECT sql FROM sqlite_master WHERE name='idx_reports_device_ts_metrics'`).Scan(&indexSQL); err != nil {
		t.Fatalf("read index sql: %v", err)
	}
	if indexSQL == "" || !strings.Contains(indexSQL, "device_id, ts, id, cpu, mem, disk, load1") {
		t.Fatalf("covering index missing columns: %s", indexSQL)
	}

	// Existing data is preserved and readable through the new paths.
	latest, err := store.GetLatestReport(context.Background(), "v1device00000001")
	if err != nil || latest == nil {
		t.Fatalf("GetLatestReport after migrate: %v, %+v", err, latest)
	}
	if latest.CPU != 12.5 || len(latest.TopCPU) != 1 || latest.TopCPU[0].Name != "postgres" {
		t.Fatalf("migrated report mismatch: %+v", latest)
	}
	pts, err := store.QuerySeries(context.Background(), "v1device00000001", 0, 3600, 600)
	if err != nil || len(pts) != 1 || pts[0].CPU != 12.5 {
		t.Fatalf("QuerySeries after migrate: %v, %+v", err, pts)
	}
	// Settings and devices still load through the prepared statements.
	if st, err := store.GetSettings(context.Background()); err != nil || st.IntervalSeconds != 30 {
		t.Fatalf("GetSettings after migrate: %v, %+v", err, st)
	}
	devs, err := store.ListDevices(context.Background())
	if err != nil || len(devs) != 1 {
		t.Fatalf("ListDevices after migrate: %v, %+v", err, devs)
	}
	if devs[0].RetentionOverride != nil {
		t.Fatalf("v1 device should inherit global retention after migrate, got %v", *devs[0].RetentionOverride)
	}
	var hasRetention int
	_ = store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('devices') WHERE name = 'retention_override'`).Scan(&hasRetention)
	if hasRetention != 1 {
		t.Fatalf("retention_override column missing after v1 migration")
	}
}

func TestMigrateFromV2Variants(t *testing.T) {
	// A v2 database can come from either in-flight branch: one added per-machine
	// enrollment keys/sessions, the other replaced the report index. Both must
	// upgrade cleanly to the combined schema.
	for _, tc := range []struct {
		name     string
		privacy  bool
		covering bool
	}{
		{"privacy-only", true, false},
		{"covering-only", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "v2.db")
			db, err := sql.Open("sqlite", "file:"+path)
			if err != nil {
				t.Fatal(err)
			}
			deviceCols := `id TEXT PRIMARY KEY, name TEXT NOT NULL COLLATE NOCASE UNIQUE, token_hash TEXT NOT NULL UNIQUE,
				created_at INTEGER NOT NULL, last_seen INTEGER, last_ip TEXT NOT NULL DEFAULT '',
				hostname TEXT NOT NULL DEFAULT '', os TEXT NOT NULL DEFAULT '', kernel TEXT NOT NULL DEFAULT '',
				arch TEXT NOT NULL DEFAULT '', agent_version TEXT NOT NULL DEFAULT '', interval_override INTEGER`
			if tc.privacy {
				deviceCols += ", enroll_key_hash TEXT"
			}
			schema := `CREATE TABLE settings (key TEXT PRIMARY KEY, value INTEGER NOT NULL);
				INSERT INTO settings(key, value) VALUES ('interval_seconds',30),('offline_after_misses',3),('retention_days',30),('config_version',1);
				CREATE TABLE devices (` + deviceCols + `);
				INSERT INTO devices (id, name, token_hash, created_at) VALUES ('v2device00000001', 'legacy-v2', 'legacyhash2', 1000);
				CREATE TABLE reports (id INTEGER PRIMARY KEY AUTOINCREMENT, device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE, ts INTEGER NOT NULL, cpu REAL NOT NULL, mem REAL NOT NULL, disk REAL NOT NULL, mem_used INTEGER NOT NULL DEFAULT 0, mem_total INTEGER NOT NULL DEFAULT 0, disk_used INTEGER NOT NULL DEFAULT 0, disk_total INTEGER NOT NULL DEFAULT 0, load1 REAL NOT NULL DEFAULT 0, uptime INTEGER NOT NULL DEFAULT 0, cores INTEGER NOT NULL DEFAULT 0);
				CREATE TABLE device_processes (device_id TEXT PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE, top_cpu TEXT NOT NULL DEFAULT '[]', top_mem TEXT NOT NULL DEFAULT '[]');
				INSERT INTO reports (device_id, ts, cpu, mem, disk, load1, cores) VALUES ('v2device00000001', 2000, 12.5, 42.5, 61.2, 0.4, 4);`
			if tc.privacy {
				schema += `
				CREATE TABLE sessions (token_hash TEXT PRIMARY KEY, password_fp TEXT NOT NULL, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL);
				CREATE INDEX idx_sessions_expires_at ON sessions(expires_at);`
			}
			if tc.covering {
				schema += `CREATE INDEX idx_reports_device_ts_metrics ON reports(device_id, ts, id, cpu, mem, disk, load1);`
			} else {
				schema += `CREATE INDEX idx_reports_device_ts ON reports(device_id, ts);`
			}
			schema += `PRAGMA user_version = 2;`
			if _, err := db.Exec(schema); err != nil {
				db.Close()
				t.Fatalf("seed v2 schema: %v", err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			store, err := openStore(path)
			if err != nil {
				t.Fatalf("openStore migrate: %v", err)
			}
			defer store.Close()
			var version, hasEnroll, hasRetention, oldCount, newCount, hasSessions int
			if err := store.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
				t.Fatalf("user_version = %d (err %v), want %d", version, err, schemaVersion)
			}
			_ = store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('devices') WHERE name = 'enroll_key_hash'`).Scan(&hasEnroll)
			_ = store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('devices') WHERE name = 'retention_override'`).Scan(&hasRetention)
			_ = store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_reports_device_ts'`).Scan(&oldCount)
			_ = store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_reports_device_ts_metrics'`).Scan(&newCount)
			_ = store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='sessions'`).Scan(&hasSessions)
			if hasEnroll != 1 || hasRetention != 1 || oldCount != 0 || newCount != 1 || hasSessions != 1 {
				t.Fatalf("v2 migration incomplete: enroll=%d retention=%d oldIndex=%d newIndex=%d sessions=%d", hasEnroll, hasRetention, oldCount, newCount, hasSessions)
			}
			dev, err := store.GetDevice(context.Background(), "v2device00000001")
			if err != nil || dev.RetentionOverride != nil {
				t.Fatalf("v2 device should inherit global retention: %+v %v", dev, err)
			}
			if err := store.CreateSession(context.Background(), hashToken("v2-session-token"), "fp", 3000, 4000); err != nil {
				t.Fatalf("CreateSession after migration: %v", err)
			}
			latest, err := store.GetLatestReport(context.Background(), "v2device00000001")
			if err != nil || latest == nil || latest.CPU != 12.5 {
				t.Fatalf("GetLatestReport after migration: %v, %+v", err, latest)
			}
			pts, err := store.QuerySeries(context.Background(), "v2device00000001", 0, 3600, 600)
			if err != nil || len(pts) != 1 || pts[0].CPU != 12.5 {
				t.Fatalf("QuerySeries after migration: %v, %+v", err, pts)
			}
		})
	}
}

func TestPreparedStatementCacheConcurrent(t *testing.T) {
	s := openTestStore(t)
	base, _ := seedSeriesFixture(t, s)
	ctx := context.Background()
	steps := []int64{30, 600, 3600, 14400}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				if _, err := s.GetSettings(ctx); err != nil {
					t.Errorf("GetSettings: %v", err)
					return
				}
				if _, err := s.ListDevices(ctx); err != nil {
					t.Errorf("ListDevices: %v", err)
					return
				}
				if _, err := s.GetLatestReport(ctx, seriesFixtureDevice); err != nil {
					t.Errorf("GetLatestReport: %v", err)
					return
				}
				step := steps[(g+i)%len(steps)]
				if _, err := s.QuerySeries(ctx, seriesFixtureDevice, base+13, base+36*3600+91, step); err != nil {
					t.Errorf("QuerySeries step=%d: %v", step, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}
