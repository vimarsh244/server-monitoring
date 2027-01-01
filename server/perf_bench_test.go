package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Performance benchmarks for the hub's hot paths.
//
// By default each top-level benchmark builds a deterministic 4-device
// synthetic fleet with VITALS_BENCH_DAYS days of 30-second reports (default 7;
// set 30 for the full ~345k-row demo-size dataset). To measure against a real
// seeded demo database instead, point VITALS_BENCH_DB at a closed SQLite file:
//
//	python3 scripts/seed_demo.py /tmp/vitals-demo.db
//	VITALS_BENCH_DB=/tmp/vitals-demo.db go test ./server -run '^$' -bench . -benchmem
const (
	benchAdminPassword = "correct-horse-battery"
	benchSessionToken  = "bench-session-token-0123456789"
)

type benchFixture struct {
	handler     http.Handler
	srv         *Server
	deviceID    string
	deviceToken string
	now         int64
	cookie      string
}

func benchDays() int {
	if raw := os.Getenv("VITALS_BENCH_DAYS"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return 7
}

func copyBenchDB(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if wal, err := os.Open(src + "-wal"); err == nil {
		defer wal.Close()
		if wout, err := os.Create(dst + "-wal"); err == nil {
			_, _ = io.Copy(wout, wal)
			_ = wout.Close()
		}
	}
	return nil
}

// seedBenchDB creates the latest schema and fills it with four devices of
// 30-second reports generated inside SQLite (fast enough for benchmark setup).
func seedBenchDB(tb testing.TB, path string, days int) error {
	tb.Helper()
	store, err := openStore(path)
	if err != nil {
		return err
	}
	defer store.Close()
	ctx := context.Background()
	now := time.Now().Unix()
	now -= now % 30
	count := days * 86400 / 30
	start := now - int64(count)*30 + 30

	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for d := 0; d < 4; d++ {
		id := fmt.Sprintf("bench%012d", d+1)
		name := fmt.Sprintf("bench-%02d", d+1)
		lastTS := now
		rows := count
		if d == 3 {
			// Fourth machine stopped reporting 47 minutes ago (offline).
			rows -= 47 * 60 / 30
			lastTS = now - 47*60
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO devices (id, name, token_hash, created_at, last_seen, last_ip, hostname, os, kernel, arch, agent_version)
			VALUES (?, ?, ?, ?, ?, '10.0.4.12', ?, 'Ubuntu 24.04 LTS', '6.8.0', 'amd64', '0.1.0')`,
			id, name, fmt.Sprintf("%064x", d+1), start-12*86400, lastTS, name); err != nil {
			return err
		}
		procs := `[{"name":"postgres","pid":1421,"cpu":4.4,"mem":7172},{"name":"node","pid":2218,"cpu":2.6,"mem":1489},{"name":"caddy","pid":911,"cpu":0.9,"mem":102}]`
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO device_processes (device_id, top_cpu, top_mem) VALUES (?, ?, ?)`, id, procs, procs); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			WITH RECURSIVE seq(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM seq WHERE i < ?1)
			INSERT INTO reports (device_id, ts, cpu, mem, disk, mem_used, mem_total, disk_used, disk_total, load1, uptime, cores)
			SELECT ?2, ?3 + i * 30,
			       20.0 + 10.0 * ((i * 37 + ?4 * 11) % 100) / 100.0 + CASE WHEN i % 397 = 0 THEN 14.0 ELSE 0.0 END,
			       50.0 + 10.0 * ((i * 53 + ?4 * 7) % 100) / 100.0,
			       40.0 + 10.0 * (?4 * 3 + i) / ?1,
			       ?5, ?6, ?7, ?8,
			       0.5 + (i % 7) * 0.1, 1000 + i * 30, 4
			FROM seq`, rows-1, id, start, d, int64(8)<<30, int64(16)<<30, int64(40)<<30, int64(100)<<30); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}

func newBenchFixture(tb testing.TB) *benchFixture {
	tb.Helper()
	dir := tb.TempDir()
	dbPath := filepath.Join(dir, "bench.db")
	if src := os.Getenv("VITALS_BENCH_DB"); src != "" {
		if err := copyBenchDB(src, dbPath); err != nil {
			tb.Fatalf("copy VITALS_BENCH_DB: %v", err)
		}
	} else {
		days := benchDays()
		started := time.Now()
		if err := seedBenchDB(tb, dbPath, days); err != nil {
			tb.Fatalf("seed benchmark db: %v", err)
		}
		tb.Logf("generated 4 devices x %d days of 30s reports in %v", days, time.Since(started).Round(time.Millisecond))
	}
	store, err := openStore(dbPath)
	if err != nil {
		tb.Fatalf("openStore: %v", err)
	}
	tb.Cleanup(func() { _ = store.Close() })
	srv := newServer(Config{
		AdminPassword: benchAdminPassword,
		CookieSecure:  "false",
		TrustProxy:    "auto",
		Version:       "bench",
	}, store, slog.New(slog.NewTextHandler(io.Discard, nil)))

	var maxTS int64
	if err := store.db.QueryRow(`SELECT MAX(ts) FROM reports`).Scan(&maxTS); err != nil {
		tb.Fatalf("read max ts: %v", err)
	}
	var deviceID, deviceToken string
	if err := store.db.QueryRow(`SELECT id, token_hash FROM devices ORDER BY name COLLATE NOCASE ASC LIMIT 1`).Scan(&deviceID, &deviceToken); err != nil {
		tb.Fatalf("read device id: %v", err)
	}
	clock := time.Unix(maxTS, 0)
	srv.now = func() time.Time { return clock }
	if err := store.CreateSession(context.Background(), hashToken(benchSessionToken), srv.auth.PasswordFingerprint(), maxTS, maxTS+86400); err != nil {
		tb.Fatalf("create benchmark session: %v", err)
	}
	return &benchFixture{handler: srv.Handler(), srv: srv, deviceID: deviceID, deviceToken: deviceToken, now: maxTS, cookie: benchSessionToken}
}

func benchAuthedRequest(fx *benchFixture, method, path string, body []byte) *http.Request {
	var r io.Reader
	if body != nil {
		r = strings.NewReader(string(body))
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: fx.cookie})
	return req
}

func BenchmarkOverview4Devices(b *testing.B) {
	fx := newBenchFixture(b)
	req := benchAuthedRequest(fx, http.MethodGet, "/api/overview", nil)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		fx.handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
	}
}

func BenchmarkDeviceRange(b *testing.B) {
	fx := newBenchFixture(b)
	for _, r := range []string{"15m", "1h", "6h", "24h", "7d", "30d"} {
		b.Run(r, func(b *testing.B) {
			req := benchAuthedRequest(fx, http.MethodGet, "/api/devices/"+fx.deviceID+"?range="+r, nil)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				w := httptest.NewRecorder()
				fx.handler.ServeHTTP(w, req)
				if w.Code != http.StatusOK {
					b.Fatalf("status %d: %s", w.Code, w.Body.String())
				}
			}
		})
	}
}

func BenchmarkQuerySeries(b *testing.B) {
	fx := newBenchFixture(b)
	for _, r := range []struct {
		name string
		span int64
	}{
		{"15m-group", 15 * 60},
		{"1h-group", 3600},
		{"6h-group", 6 * 3600},
		{"24h-range", 24 * 3600},
		{"7d-range", 7 * 86400},
		{"30d-range", 30 * 86400},
	} {
		b.Run(r.name, func(b *testing.B) {
			step := chooseStep(r.span, 180)
			since := fx.now - r.span
			ctx := context.Background()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				pts, err := fx.srv.store.QuerySeries(ctx, fx.deviceID, since, fx.now, step)
				if err != nil || len(pts) == 0 {
					b.Fatalf("QuerySeries: %v (points=%d)", err, len(pts))
				}
			}
		})
	}
}

type discardResponseWriter struct {
	header http.Header
	status int
	bytes  int
}

func newDiscardResponseWriter() *discardResponseWriter {
	return &discardResponseWriter{header: make(http.Header)}
}

func (d *discardResponseWriter) Header() http.Header  { return d.header }
func (d *discardResponseWriter) WriteHeader(code int) { d.status = code }
func (d *discardResponseWriter) Write(p []byte) (int, error) {
	d.bytes += len(p)
	return len(p), nil
}

func BenchmarkStaticAssets(b *testing.B) {
	fx := newBenchFixture(b)
	etag := fx.srv.webAssets["assets/app.js"].etag
	cases := []struct {
		name    string
		path    string
		headers map[string]string
		want    int
	}{
		{"app.js-200", "/assets/app.js", nil, http.StatusOK},
		{"app.js-304", "/assets/app.js", map[string]string{"If-None-Match": etag}, http.StatusNotModified},
		{"index-200", "/", nil, http.StatusOK},
		{"index-304", "/", map[string]string{"If-None-Match": fx.srv.webAssets["index.html"].etag}, http.StatusNotModified},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			req := httptest.NewRequest(http.MethodGet, c.path, nil)
			for k, v := range c.headers {
				req.Header.Set(k, v)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				w := newDiscardResponseWriter()
				fx.handler.ServeHTTP(w, req)
				if w.status != c.want {
					b.Fatalf("status = %d, want %d", w.status, c.want)
				}
			}
		})
	}
}

func BenchmarkAuth(b *testing.B) {
	fx := newBenchFixture(b)
	b.Run("authed-me", func(b *testing.B) {
		req := benchAuthedRequest(fx, http.MethodGet, "/api/auth/me", nil)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			w := httptest.NewRecorder()
			fx.handler.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				b.Fatalf("status %d", w.Code)
			}
		}
	})
	b.Run("login", func(b *testing.B) {
		payload, _ := json.Marshal(map[string]string{"password": benchAdminPassword})
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(string(payload)))
			req.Header.Set("Content-Type", "application/json")
			req.RemoteAddr = fmt.Sprintf("192.0.2.1:%d", 40000+i%1000)
			w := httptest.NewRecorder()
			fx.handler.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				b.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
		}
	})
}

func BenchmarkSaveReport(b *testing.B) {
	fx := newBenchFixture(b)
	ctx := context.Background()
	rep := ReportInput{
		CPU: 12.5, Mem: 42.5, Disk: 61.2, MemUsed: 1, MemTotal: 2, DiskUsed: 3, DiskTotal: 4,
		Load1: 0.4, Uptime: 100, Cores: 4,
		TopCPU: []Process{{Name: "postgres", PID: 1, CPU: 1.2, Mem: 2}},
		TopMem: []Process{{Name: "postgres", PID: 1, CPU: 1.2, Mem: 2}},
	}
	now := fx.now
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := fx.srv.store.SaveReport(ctx, fx.deviceID, fx.deviceToken, "10.0.4.12", "0.1.0", rep, now+int64(i)+1); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkConcurrentMixed measures a realistic concurrent dashboard + agent
// ingest workload. Run with -cpu 8 (or more) to exercise the SQLite pool.
func BenchmarkConcurrentMixed(b *testing.B) {
	fx := newBenchFixture(b)
	ctx := context.Background()
	rep := ReportInput{
		CPU: 12.5, Mem: 42.5, Disk: 61.2, MemUsed: 1, MemTotal: 2, DiskUsed: 3, DiskTotal: 4,
		Load1: 0.4, Uptime: 100, Cores: 4,
		TopCPU: []Process{{Name: "postgres", PID: 1, CPU: 1.2, Mem: 2}},
		TopMem: []Process{{Name: "postgres", PID: 1, CPU: 1.2, Mem: 2}},
	}
	b.Run("overview", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			req := benchAuthedRequest(fx, http.MethodGet, "/api/overview", nil)
			for pb.Next() {
				w := newDiscardResponseWriter()
				fx.handler.ServeHTTP(w, req)
				if w.status != http.StatusOK {
					b.Errorf("status %d", w.status)
					return
				}
			}
		})
	})
	b.Run("overview-and-ingest", func(b *testing.B) {
		var seq atomic.Int64
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			req := benchAuthedRequest(fx, http.MethodGet, "/api/overview", nil)
			for pb.Next() {
				if seq.Add(1)%8 == 0 {
					if err := fx.srv.store.SaveReport(ctx, fx.deviceID, fx.deviceToken, "10.0.4.12", "0.1.0", rep, fx.now+seq.Load()); err != nil {
						b.Error(err)
						return
					}
					continue
				}
				w := newDiscardResponseWriter()
				fx.handler.ServeHTTP(w, req)
				if w.status != http.StatusOK {
					b.Errorf("status %d", w.status)
					return
				}
			}
		})
	})
}
