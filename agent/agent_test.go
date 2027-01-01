package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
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

// isolateConfigEnv keeps loadConfig tests from reading the developer's real
// ~/.config/vitals/agent.conf or VITALS_* environment variables.
func isolateConfigEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("VITALS_CONFIG", "")
	t.Setenv("VITALS_URL", "")
	t.Setenv("VITALS_KEY", "")
	t.Setenv("VITALS_NAME", "")
	t.Setenv("VITALS_STATE", "")
}

func TestConfigValidation(t *testing.T) {
	isolateConfigEnv(t)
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
	for _, perm := range []os.FileMode{0o644, 0o640, 0o660, 0o604} {
		if err := os.Chmod(statePath, perm); err != nil {
			t.Fatal(err)
		}
		if _, err := loadState(statePath); err == nil {
			t.Errorf("state file mode %04o should be rejected", perm)
		}
	}
}

func TestSecretFileOwnerAndTypeChecks(t *testing.T) {
	if !configOwnerAllowed(0, 1001) || !configOwnerAllowed(1001, 1001) {
		t.Fatal("root and the agent user should be allowed config owners")
	}
	if configOwnerAllowed(1002, 1001) {
		t.Fatal("another non-root user must not own the config file")
	}
	if !stateOwnerAllowed(1001, 1001) {
		t.Fatal("the agent user should own the state file")
	}
	for _, tc := range [][2]int{{0, 1001}, {1002, 1001}, {1001, 0}} {
		if stateOwnerAllowed(tc[0], tc[1]) {
			t.Fatalf("stateOwnerAllowed(%d, %d) should be false", tc[0], tc[1])
		}
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent.conf")
	if err := os.WriteFile(cfgPath, []byte("VITALS_URL=https://example.com\nVITALS_KEY=vtl_abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	uid, ok := fileOwner(info)
	if !ok {
		t.Skip("file ownership is not available on this platform")
	}
	if uid != os.Geteuid() {
		t.Fatalf("test config owner = %d, want euid %d", uid, os.Geteuid())
	}
	if _, err := readConfigFile(cfgPath); err != nil {
		t.Fatalf("config owned by the agent user should be accepted: %v", err)
	}

	// Non-regular files are rejected even when their mode looks private.
	if _, err := readConfigFile(dir); err == nil {
		t.Fatal("directory must not be accepted as a config file")
	}
	// Symlinks are validated against the file that is actually opened.
	link := filepath.Join(dir, "link.conf")
	if err := os.Symlink(cfgPath, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfigFile(link); err != nil {
		t.Fatalf("symlink to private config should be accepted: %v", err)
	}
	if err := os.Chmod(cfgPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfigFile(link); err == nil {
		t.Fatal("symlink to a world-readable config must be rejected")
	}
	if err := os.Chmod(cfgPath, 0o600); err != nil {
		t.Fatal(err)
	}

	statePath := filepath.Join(dir, "agent.json")
	st := State{HubURL: "https://example.com", DeviceID: "abc", Token: "secret", Name: "vm"}
	if err := saveState(statePath, st); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(dir); err == nil {
		t.Fatal("directory must not be accepted as a state file")
	}
	if got, err := loadState(statePath); err != nil || got == nil || *got != st {
		t.Fatalf("state saved by the agent user should load: got=%+v err=%v", got, err)
	}

	if os.Geteuid() != 0 {
		return
	}
	// As root we can also verify that foreign-owned secret files are refused.
	if err := os.Chown(cfgPath, 65534, 65534); err != nil {
		t.Skipf("cannot chown test files: %v", err)
	}
	if _, err := readConfigFile(cfgPath); err == nil {
		t.Fatal("config owned by another user must be rejected")
	}
	if err := os.Chown(statePath, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(statePath); err == nil {
		t.Fatal("state owned by another user must be rejected")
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
	if dirInfo, err := os.Stat(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	} else if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("state directory permissions = %o, want 700", dirInfo.Mode().Perm())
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

func TestLoadStateRejectsSymlinkAndOversize(t *testing.T) {
	dir := t.TempDir()
	realPath := filepath.Join(dir, "agent.json")
	st := State{HubURL: "https://mon.example.com", DeviceID: "abc", Token: "secret", Name: "vm"}
	if err := saveState(realPath, st); err != nil {
		t.Fatal(err)
	}

	linkPath := filepath.Join(dir, "link.json")
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(linkPath); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink state should be rejected, got %v", err)
	}

	// Missing state is not an error: the agent should enroll.
	if _, err := loadState(filepath.Join(dir, "missing.json")); err != nil {
		t.Fatalf("missing state should be nil,nil, got %v", err)
	}
	// A dangling symlink must not be treated as "no state yet".
	dangling := filepath.Join(dir, "dangling.json")
	if err := os.Symlink(filepath.Join(dir, "missing-target.json"), dangling); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(dangling); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("dangling symlink state should be rejected, got %v", err)
	}

	// Directories and oversized files are rejected before decoding.
	subdir := filepath.Join(dir, "state-dir")
	if err := os.Mkdir(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(subdir); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("directory state should be rejected, got %v", err)
	}
	bigPath := filepath.Join(dir, "big.json")
	big := append(bytes.Repeat([]byte(" "), maxStateBytes), []byte("{}\n")...)
	if err := os.WriteFile(bigPath, big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(bigPath); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized state should be rejected, got %v", err)
	}
}

func TestConfigFileBoundsAndNonRegular(t *testing.T) {
	dir := t.TempDir()

	bigPath := filepath.Join(dir, "big.conf")
	line := []byte("# comment padding padding padding\n")
	big := bytes.Repeat(line, maxConfigBytes/len(line)+2)
	if err := os.WriteFile(bigPath, big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfigFile(bigPath); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized config should be rejected, got %v", err)
	}

	if _, err := readConfigFile(dir); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("directory config should be rejected, got %v", err)
	}

	goodPath := filepath.Join(dir, "agent.conf")
	if err := os.WriteFile(goodPath, []byte("VITALS_URL=https://x.example.com\nVITALS_KEY=k\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "link.conf")
	if err := os.Symlink(goodPath, linkPath); err != nil {
		t.Fatal(err)
	}
	vals, err := readConfigFile(linkPath)
	if err != nil || vals["VITALS_KEY"] != "k" {
		t.Fatalf("symlink to safe config: vals=%v err=%v", vals, err)
	}
	if err := os.Chmod(goodPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfigFile(linkPath); err == nil || !strings.Contains(err.Error(), "permissions") {
		t.Fatalf("symlink to open config should be rejected, got %v", err)
	}

	// Oversized enrollment keys are rejected before they can produce an
	// oversized Authorization header.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("VITALS_URL", "")
	t.Setenv("VITALS_KEY", "")
	t.Setenv("VITALS_STATE", "")
	t.Setenv("VITALS_NAME", "")
	key := strings.Repeat("k", maxKeyBytes+1)
	if _, err := loadConfig([]string{"--url", "https://x.example.com", "--key", key}); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("oversized key should be rejected, got %v", err)
	}
}

func TestRunStateErrorsAreOperatorErrors(t *testing.T) {
	dir := t.TempDir()

	// Loose permissions on the state file need a human (chmod), not a restart.
	loose := filepath.Join(dir, "loose.json")
	if err := os.WriteFile(loose, []byte(`{"hub_url":"http://127.0.0.1:1","device_id":"d","device_token":"t","name":"n"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o644); err != nil {
		t.Fatal(err)
	}
	// Corrupt state also needs a human to remove it.
	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{loose, corrupt} {
		cfg := Config{HubURL: "http://127.0.0.1:1", Key: "key", Name: "vm", StatePath: path}
		err := run(context.Background(), cfg, newAgentLogger(io.Discard))
		var oe *operatorError
		if !errors.As(err, &oe) {
			t.Fatalf("run with bad state %s: expected operatorError, got %v", path, err)
		}
	}
}

func TestTruncateRunesAndEnrollMeta(t *testing.T) {
	cases := []struct {
		in   string
		max  int
		want string
	}{
		{"hello", 10, "hello"},
		{"hello", 3, "hel"},
		{"héllo", 3, "hél"},
		{"héllo", 2, "hé"},
		{"a\xffb", 2, "a\xff"},
		{"abc", 0, ""},
		{"abc", -1, ""},
		{"", 5, ""},
	}
	for _, tc := range cases {
		if got := truncateRunes(tc.in, tc.max); got != tc.want {
			t.Errorf("truncateRunes(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
	}
	if got := truncateRunes(strings.Repeat("é", 200), 128); utf8.RuneCountInString(got) != 128 || !utf8.ValidString(got) {
		t.Errorf("multibyte truncation invalid: runes=%d valid=%v", utf8.RuneCountInString(got), utf8.ValidString(got))
	}

	meta := enrollMeta(Config{Name: "vm"})
	if meta.Name != "vm" || meta.Arch != runtime.GOARCH || meta.AgentVersion != version {
		t.Fatalf("unexpected enroll meta: %+v", meta)
	}
	if utf8.RuneCountInString(meta.Hostname) > 128 || utf8.RuneCountInString(meta.OS) > 128 || utf8.RuneCountInString(meta.Kernel) > 128 {
		t.Fatalf("enroll metadata exceeds hub limits: %+v", meta)
	}
	if meta.OS == "" || meta.Kernel == "" {
		t.Fatalf("enroll metadata should include OS and kernel: %+v", meta)
	}
}

func TestPayloadFromMetricsSanitizes(t *testing.T) {
	orig := []Process{{Name: "a", PID: 1, CPU: math.NaN()}, {Name: "b", PID: 2, CPU: math.Inf(1)}, {Name: "c", PID: 3, CPU: 2.5}}
	m := Metrics{
		CPU:       math.NaN(),
		Mem:       math.Inf(1),
		Disk:      -5,
		MemUsed:   -1,
		MemTotal:  1 << 62,
		DiskUsed:  1 << 62,
		DiskTotal: -9,
		Load1:     math.Inf(-1),
		Uptime:    -7,
		Cores:     99999,
		TopCPU:    orig,
	}
	p := payloadFromMetrics(m, 30)
	if p.CPU != 0 || p.Mem != 0 || p.Disk != 0 || p.MemUsed != 0 || p.MemTotal != maxReportBytes ||
		p.DiskUsed != maxReportBytes || p.DiskTotal != 0 || p.Load1 != 0 || p.Uptime != 0 || p.Cores != maxReportCores {
		t.Fatalf("payload not clamped: %+v", p)
	}
	if p.TopMem == nil || len(p.TopMem) != 0 || len(p.TopCPU) != 3 || p.TopCPU[0].CPU != 0 || p.TopCPU[1].CPU != 0 || p.TopCPU[2].CPU != 2.5 {
		t.Fatalf("process CPU not sanitized: %+v", p.TopCPU)
	}
	if !math.IsNaN(orig[0].CPU) {
		t.Fatal("payloadFromMetrics must not mutate the caller's process slice")
	}
	data, err := encodeReport(p)
	if err != nil {
		t.Fatalf("sanitized payload should encode: %v", err)
	}
	if !utf8.Valid(data) {
		t.Fatal("encoded report is not valid UTF-8")
	}

	// Normal readings pass through unchanged.
	normal := payloadFromMetrics(Metrics{CPU: 12.5, Mem: 47.25, Disk: 63.1, MemUsed: 100, MemTotal: 1000, DiskUsed: 50, DiskTotal: 100, Load1: 0.5, Uptime: 1234, Cores: 4}, 30)
	if normal.CPU != 12.5 || normal.Mem != 47.25 || normal.Disk != 63.1 || normal.MemUsed != 100 || normal.MemTotal != 1000 ||
		normal.DiskUsed != 50 || normal.DiskTotal != 100 || normal.Load1 != 0.5 || normal.Uptime != 1234 || normal.Cores != 4 {
		t.Fatalf("normal metrics changed: %+v", normal)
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
