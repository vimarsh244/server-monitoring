package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadConfigFlagFormsAndPrecedence(t *testing.T) {
	isolateConfigEnv(t)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent.conf")
	content := "VITALS_URL=https://from-file.example.com\nVITALS_KEY=file-key-123456\nVITALS_NAME=file-name\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VITALS_NAME", "env-name")
	t.Setenv("VITALS_KEY", "env-key-123456")

	cases := []struct {
		args []string
		url  string
		key  string
		name string
		once bool
	}{
		{[]string{"-url", "http://a.example.com", "-key", "k", "-name", "n"}, "http://a.example.com", "k", "n", false},
		{[]string{"--url=http://b.example.com/", "--key=k2", "--name=n2", "--once"}, "http://b.example.com", "k2", "n2", true},
		{[]string{"-url", "https://c.example.com", "-url", "https://d.example.com", "-key", "k"}, "https://d.example.com", "k", "env-name", false},
		{[]string{"--once=false", "--config", cfgPath}, "https://from-file.example.com", "env-key-123456", "env-name", false},
		{[]string{"--config=" + cfgPath, "--url", "https://e.example.com", "--once=true", "positional", "ignored"}, "https://e.example.com", "env-key-123456", "env-name", true},
	}
	for _, tc := range cases {
		cfg, err := loadConfig(tc.args)
		if err != nil {
			t.Fatalf("loadConfig(%v): %v", tc.args, err)
		}
		if cfg.HubURL != tc.url || cfg.Key != tc.key || cfg.Name != tc.name || cfg.Once != tc.once {
			t.Fatalf("loadConfig(%v) = %+v", tc.args, cfg)
		}
	}

	// "--" stops flag parsing; later flags are positional and ignored.
	cfg, err := loadConfig([]string{"--url", "https://x.example.com", "--key", "key-123456", "--", "--once"})
	if err != nil || cfg.Once {
		t.Fatalf("expected -- to stop parsing: %+v err=%v", cfg, err)
	}

	// --version works without other required fields.
	if v, err := loadConfig([]string{"--version"}); err != nil || !v.ShowVer {
		t.Fatalf("version: %+v err=%v", v, err)
	}

	if _, err := loadConfig([]string{"--unknown"}); err == nil || !strings.Contains(err.Error(), "not defined") {
		t.Fatalf("unknown flag error: %v", err)
	}
	if _, err := loadConfig([]string{"--url"}); err == nil || !strings.Contains(err.Error(), "needs an argument") {
		t.Fatalf("missing value error: %v", err)
	}
	if _, err := loadConfig([]string{"--once=maybe", "--url", "https://x.example.com", "--key", "k"}); err == nil {
		t.Fatal("bad boolean should error")
	}
	if _, err := loadConfig([]string{"---url", "https://x.example.com"}); err == nil {
		t.Fatal("bad flag syntax should error")
	}
}

func TestLoadConfigHelp(t *testing.T) {
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	_, cfgErr := loadConfig([]string{"--help"})
	w.Close()
	os.Stdout = oldStdout
	defer r.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	if !errors.Is(cfgErr, errHelp) {
		t.Fatalf("expected errHelp, got %v", cfgErr)
	}
	text := buf.String()
	for _, want := range []string{"Usage of vitals-agent", "-url", "-key", "-once", "-version"} {
		if !strings.Contains(text, want) {
			t.Fatalf("usage output missing %q:\n%s", want, text)
		}
	}
}

func TestAgentLogger(t *testing.T) {
	var buf bytes.Buffer
	logger := newAgentLogger(&buf)
	logger.Info("enrolling agent", "hub", "https://mon.example.com", "name", "my vm")
	logger.Warn("report failed", "err", errors.New("dial tcp: refused"), "retry_in", 5*time.Second, "attempt", 2)
	logger.Error("stopped", "ok", true, "ratio", 0.5)

	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 log lines, got %d: %q", len(lines), buf.String())
	}
	if !strings.HasPrefix(lines[0], "time=") || !strings.Contains(lines[0], " level=INFO msg=\"enrolling agent\" hub=https://mon.example.com name=\"my vm\"") {
		t.Fatalf("unexpected info line: %q", lines[0])
	}
	if !strings.Contains(lines[1], " level=WARN msg=\"report failed\" err=\"dial tcp: refused\" retry_in=5s attempt=2") {
		t.Fatalf("unexpected warn line: %q", lines[1])
	}
	if !strings.Contains(lines[2], " level=ERROR msg=stopped ok=true ratio=0.5") {
		t.Fatalf("unexpected error line: %q", lines[2])
	}
}
