package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseCPUStat(t *testing.T) {
	data := []byte("cpu  100 20 30 800 50 5 5 10 999 999\ncpu0 50 10 15 400 25 2 2 5 0 0\n")
	s, err := parseCPUStat(data)
	if err != nil {
		t.Fatal(err)
	}
	if s.total != 1020 {
		t.Fatalf("total = %d, want 1020", s.total)
	}
	if s.idle != 850 {
		t.Fatalf("idle = %d, want 850 (idle + iowait)", s.idle)
	}
}

func TestParseMeminfo(t *testing.T) {
	withAvail := []byte("MemTotal:       16000000 kB\nMemFree:         1000000 kB\nMemAvailable:    6400000 kB\n")
	total, avail, err := parseMeminfo(withAvail)
	if err != nil {
		t.Fatal(err)
	}
	if total != 16000000*1024 || avail != 6400000*1024 {
		t.Fatalf("got total=%d avail=%d", total, avail)
	}

	fallback := []byte("MemTotal: 1000 kB\nMemFree: 100 kB\nBuffers: 50 kB\nCached: 200 kB\nSReclaimable: 30 kB\nShmem: 10 kB\n")
	total, avail, err = parseMeminfo(fallback)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1000*1024 || avail != 370*1024 {
		t.Fatalf("fallback got total=%d avail=%d, want %d", total, avail, 370*1024)
	}

	availClamped := []byte("MemTotal: 1000 kB\nMemAvailable: 5000 kB\n")
	_, avail, err = parseMeminfo(availClamped)
	if err != nil || avail != 1000*1024 {
		t.Fatalf("avail should clamp to total, got %d err=%v", avail, err)
	}

	if _, _, err := parseMeminfo([]byte("MemFree: 1 kB\n")); err == nil {
		t.Fatal("expected error without MemTotal")
	}
}

func TestParseProcStatLine(t *testing.T) {
	// comm contains spaces and parentheses; utime=25, stime=15, rss=789.
	line := "1234 (my (weird) proc) S 1 1234 1234 0 -1 4194560 100 0 0 0 25 15 0 0 20 0 1 0 999 123456 789 0 0 0 0 0"
	name, ticks, rss, ok := parseProcStatLine(line)
	if !ok {
		t.Fatal("expected line to parse")
	}
	if name != "my (weird) proc" {
		t.Fatalf("name = %q", name)
	}
	if ticks != 40 {
		t.Fatalf("ticks = %d, want 40", ticks)
	}
	if rss != 789 {
		t.Fatalf("rss = %d, want 789", rss)
	}
	if _, _, _, ok := parseProcStatLine("garbage"); ok {
		t.Fatal("garbage should not parse")
	}
}

func TestParseLoadavg(t *testing.T) {
	v, err := parseLoadavg([]byte("0.42 0.31 0.25 1/234 5678\n"))
	if err != nil || v != 0.42 {
		t.Fatalf("got %v, %v", v, err)
	}
}

func TestReadConfigFileAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent.conf")
	content := "# comment\nVITALS_URL=\"https://mon.example.com/\"\nVITALS_KEY='key-from-file-123'\nVITALS_NAME=from-file\nexport VITALS_STATE=/tmp/x.json\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	vals, err := readConfigFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if vals["VITALS_URL"] != "https://mon.example.com/" || vals["VITALS_KEY"] != "key-from-file-123" || vals["VITALS_STATE"] != "/tmp/x.json" {
		t.Fatalf("unexpected config values: %+v", vals)
	}

	t.Setenv("VITALS_NAME", "from-env")
	cfg, err := loadConfig([]string{"--config", cfgPath, "--key", "key-from-flag-123"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HubURL != "https://mon.example.com" {
		t.Fatalf("trailing slash not trimmed: %q", cfg.HubURL)
	}
	if cfg.Key != "key-from-flag-123" {
		t.Fatalf("flag should win over file, got %q", cfg.Key)
	}
	if cfg.Name != "from-env" {
		t.Fatalf("env should win over file, got %q", cfg.Name)
	}
	if cfg.StatePath != "/tmp/x.json" {
		t.Fatalf("state path from file, got %q", cfg.StatePath)
	}
}

func TestConfigValidation(t *testing.T) {
	if _, err := loadConfig([]string{"--url", "ftp://example.com", "--key", "x"}); err == nil {
		t.Fatal("expected invalid scheme error")
	}
	if _, err := loadConfig([]string{"--url", "https://example.com"}); err == nil {
		t.Fatal("expected missing key error")
	}
	v, err := loadConfig([]string{"--version"})
	if err != nil || !v.ShowVer {
		t.Fatalf("version flag: %+v %v", v, err)
	}
}

func TestSecretFilesRejectLoosePermissions(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent.conf")
	if err := os.WriteFile(cfgPath, []byte("VITALS_URL=https://example.com\nVITALS_KEY=vtl_abc\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfgPath, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfigFile(cfgPath); err != nil {
		t.Fatalf("0640 root-style config should be accepted: %v", err)
	}
	for _, perm := range []os.FileMode{0o644, 0o660, 0o604} {
		if err := os.Chmod(cfgPath, perm); err != nil {
			t.Fatal(err)
		}
		if _, err := readConfigFile(cfgPath); err == nil {
			t.Errorf("config mode %04o should be rejected", perm)
		}
	}

	statePath := filepath.Join(dir, "agent.json")
	st := State{HubURL: "https://example.com", DeviceID: "abc", Token: "secret", Name: "vm"}
	if err := saveState(statePath, st); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(statePath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(statePath); err == nil {
		t.Error("state file mode 0644 should be rejected")
	}
}

func TestStateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "agent.json")
	st := State{HubURL: "https://mon.example.com", DeviceID: "abc123", Token: "secret-token", Name: "vm1"}
	if err := saveState(path, st); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state permissions = %o, want 600", info.Mode().Perm())
	}
	got, err := loadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || *got != st {
		t.Fatalf("state mismatch: %+v", got)
	}
	if missing, err := loadState(filepath.Join(t.TempDir(), "nope.json")); err != nil || missing != nil {
		t.Fatalf("missing state should be nil,nil; got %+v %v", missing, err)
	}
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(path); err == nil {
		t.Fatal("corrupt state should error")
	}
}

func BenchmarkCollectorCollect(b *testing.B) {
	c, err := newCollector()
	if err != nil {
		b.Skipf("collector unavailable: %v", err)
	}
	if _, err := c.Collect(); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.Collect(); err != nil {
			b.Fatal(err)
		}
	}
}

func TestCollectorReadsThisMachine(t *testing.T) {
	c, err := newCollector()
	if err != nil {
		t.Skipf("collector unavailable: %v", err)
	}
	m, err := c.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if m.CPU < 0 || m.CPU > 100 || m.Mem < 0 || m.Mem > 100 || m.Disk < 0 || m.Disk > 100 {
		t.Fatalf("percentages out of range: %+v", m)
	}
	if m.MemTotal <= 0 || m.MemUsed <= 0 || m.DiskTotal <= 0 || m.Cores <= 0 || m.Uptime <= 0 {
		t.Fatalf("missing machine totals: %+v", m)
	}
	if len(m.TopCPU) > 5 || len(m.TopMem) > 5 || len(m.TopCPU) == 0 || len(m.TopMem) == 0 {
		t.Fatalf("unexpected process lists: cpu=%d mem=%d", len(m.TopCPU), len(m.TopMem))
	}
	// A second collection must work with the stored deltas and return sane values.
	m2, err := c.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if m2.CPU < 0 || m2.CPU > 100 || len(m2.TopCPU) == 0 {
		t.Fatalf("second collection invalid: %+v", m2)
	}
}
