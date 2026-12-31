package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestLoginRateLimitConcurrent proves that concurrent login attempts cannot
// all pass the throttle before failures are counted: at most loginMaxFailures
// password checks may happen in one window.
func TestLoginRateLimitConcurrent(t *testing.T) {
	_, ts, _, _ := newTestEnv(t)
	base := ts.URL
	const attempts = 64
	start := make(chan struct{})
	statuses := make(chan int, attempts)
	errs := make(chan error, attempts)
	var wg sync.WaitGroup
	body := []byte(`{"password":"wrong-password"}`)
	client := ts.Client()
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req, err := http.NewRequest(http.MethodPost, base+"/api/auth/login", bytes.NewReader(body))
			if err != nil {
				errs <- err
				return
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				errs <- err
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			statuses <- resp.StatusCode
		}()
	}
	close(start)
	wg.Wait()
	close(statuses)
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent login request: %v", err)
	}
	counts := map[int]int{}
	for status := range statuses {
		counts[status]++
	}
	if counts[http.StatusUnauthorized] != loginMaxFailures {
		t.Fatalf("concurrent failures checked = %d, want %d (all statuses: %v)", counts[http.StatusUnauthorized], loginMaxFailures, counts)
	}
	if counts[http.StatusTooManyRequests] != attempts-loginMaxFailures {
		t.Fatalf("concurrent throttled = %d, want %d (all statuses: %v)", counts[http.StatusTooManyRequests], attempts-loginMaxFailures, counts)
	}
	// Even the correct password is refused until the window passes.
	status, respBody := login(t, client, base, "correct-horse-battery")
	if status != http.StatusTooManyRequests {
		t.Fatalf("correct password while blocked = %d, want 429: %s", status, respBody)
	}
}

func TestLoginLimiterEvictionKeepsActiveBlock(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	l := &loginLimiter{entries: make(map[string]*limitEntry, maxLimiterEntries)}
	const blockedKey = "victim"
	for i := 0; i < loginMaxFailures; i++ {
		if ok, _ := l.attempt(blockedKey, now); !ok {
			t.Fatalf("attempt %d should have been allowed", i+1)
		}
	}
	if ok, _ := l.attempt(blockedKey, now); ok {
		t.Fatal("victim should be blocked after reaching the failure limit")
	}
	for i := 0; i < maxLimiterEntries-1; i++ {
		l.entries[fmt.Sprintf("filler-%d", i)] = &limitEntry{windowStart: now, failures: 1}
	}
	if len(l.entries) != maxLimiterEntries {
		t.Fatalf("setup entries = %d, want %d", len(l.entries), maxLimiterEntries)
	}
	// A fresh key at capacity triggers eviction, but must not lift the
	// active victim block.
	if ok, _ := l.attempt("newcomer", now); !ok {
		t.Fatal("new key should be allowed after evicting a non-blocked entry")
	}
	if _, exists := l.entries[blockedKey]; !exists {
		t.Fatal("active block was evicted under map pressure")
	}
	if ok, _ := l.attempt(blockedKey, now); ok {
		t.Fatal("victim block was lifted by eviction")
	}
	if len(l.entries) != maxLimiterEntries {
		t.Fatalf("limiter entries = %d, want bounded at %d", len(l.entries), maxLimiterEntries)
	}
}

func TestForwardedHostNotTrustedFromDirectClient(t *testing.T) {
	srv, _, _, clock := newTestEnv(t)
	token := "test-session-token-0123456789"
	now := clock.Unix()
	if err := srv.store.CreateSession(context.Background(), hashToken(token), srv.auth.PasswordFingerprint(), now, now+3600); err != nil {
		t.Fatalf("create session: %v", err)
	}
	doPatch := func(remoteAddr string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPatch, "/api/settings", strings.NewReader(`{"interval_seconds":45}`))
		req.RemoteAddr = remoteAddr
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("X-Forwarded-Host", "evil.example")
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec.Code
	}

	// auto mode: a public direct client is not a trusted proxy, so it cannot
	// make its Origin match by adding X-Forwarded-Host itself.
	if code := doPatch("203.0.113.9:4321"); code != http.StatusForbidden {
		t.Fatalf("direct client with spoofed X-Forwarded-Host = %d, want 403", code)
	}
	// TRUST_PROXY=false must ignore forwarded headers even from loopback.
	srv.auth.trustProxy = "false"
	if code := doPatch("127.0.0.1:4321"); code != http.StatusForbidden {
		t.Fatalf("TRUST_PROXY=false with spoofed X-Forwarded-Host = %d, want 403", code)
	}
}

func TestBindDeviceRejectsRotatedEnrollKey(t *testing.T) {
	store, err := openStore(filepath.Join(t.TempDir(), "bind-race.db"))
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	defer store.Close()
	ctx := context.Background()

	oldKeyHash := hashToken("vtl_old_key_0123456789")
	newKeyHash := hashToken("vtl_new_key_0123456789")
	dev, err := store.CreateDevice(ctx, "race-vm", oldKeyHash, 100)
	if err != nil {
		t.Fatalf("CreateDevice: %v", err)
	}
	// Simulate an enrollment request that has already looked up the device
	// with the old key when the admin rotates the key.
	inFlight, err := store.GetDeviceByEnrollKeyHash(ctx, oldKeyHash)
	if err != nil {
		t.Fatalf("GetDeviceByEnrollKeyHash: %v", err)
	}
	rotated, err := store.RotateEnrollKey(ctx, dev.ID, newKeyHash)
	if err != nil {
		t.Fatalf("RotateEnrollKey: %v", err)
	}
	_, err = store.BindDevice(ctx, inFlight.ID, oldKeyHash, EnrollMeta{
		TokenHash: hashToken("stolen-token"), Hostname: "race-vm", LastIP: "10.0.0.9",
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("BindDevice with rotated key error = %v, want ErrNotFound", err)
	}
	after, err := store.GetDevice(ctx, dev.ID)
	if err != nil {
		t.Fatalf("GetDevice: %v", err)
	}
	if after.TokenHash != rotated.TokenHash {
		t.Fatal("stale enrollment key replaced the revoked token after rotation")
	}

	// The new key still binds exactly once.
	if _, err := store.BindDevice(ctx, dev.ID, newKeyHash, EnrollMeta{
		TokenHash: hashToken("fresh-token"), Hostname: "race-vm",
	}); err != nil {
		t.Fatalf("BindDevice with fresh key: %v", err)
	}
	if _, err := store.BindDevice(ctx, dev.ID, newKeyHash, EnrollMeta{
		TokenHash: hashToken("replayed-token"), Hostname: "race-vm",
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replayed enrollment key error = %v, want ErrNotFound", err)
	}
	bound, err := store.GetDevice(ctx, dev.ID)
	if err != nil {
		t.Fatalf("GetDevice: %v", err)
	}
	if bound.TokenHash != hashToken("fresh-token") {
		t.Fatal("replayed enrollment key overwrote the bound token")
	}
}

func TestSaveReportChecksActiveToken(t *testing.T) {
	store, err := openStore(filepath.Join(t.TempDir(), "report-race.db"))
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	defer store.Close()
	ctx := context.Background()

	oldKeyHash := hashToken("vtl_report_old_0123456789")
	dev, err := store.CreateDevice(ctx, "report-vm", oldKeyHash, 100)
	if err != nil {
		t.Fatalf("CreateDevice: %v", err)
	}
	oldTokenHash := hashToken("device-token-one")
	if _, err := store.BindDevice(ctx, dev.ID, oldKeyHash, EnrollMeta{
		TokenHash: oldTokenHash, Hostname: "report-vm",
	}); err != nil {
		t.Fatalf("BindDevice: %v", err)
	}
	rep := ReportInput{
		CPU: 10, Mem: 20, Disk: 30, MemUsed: 1, MemTotal: 2, DiskUsed: 3, DiskTotal: 4,
		Load1: 0.5, Uptime: 100, Cores: 2,
		TopCPU: []Process{{Name: "init", PID: 1, CPU: 1, Mem: 10}},
		TopMem: []Process{{Name: "init", PID: 1, CPU: 1, Mem: 10}},
	}

	// An in-flight report authenticated with the old token must not persist
	// after the admin rotates the key / revokes the token.
	rotated, err := store.RotateEnrollKey(ctx, dev.ID, hashToken("vtl_report_new_0123456789"))
	if err != nil {
		t.Fatalf("RotateEnrollKey: %v", err)
	}
	if err := store.SaveReport(ctx, dev.ID, oldTokenHash, "10.0.0.9", "test", rep, 200); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SaveReport with revoked token error = %v, want ErrNotFound", err)
	}
	var count int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM reports WHERE device_id = ?`, dev.ID).Scan(&count); err != nil {
		t.Fatalf("count reports: %v", err)
	}
	if count != 0 {
		t.Fatalf("revoked in-flight report persisted %d rows, want 0", count)
	}
	after, err := store.GetDevice(ctx, dev.ID)
	if err != nil {
		t.Fatalf("GetDevice: %v", err)
	}
	if after.TokenHash != rotated.TokenHash || after.LastSeen != nil {
		t.Fatalf("revoked report mutated device: token_hash=%q last_seen=%v", after.TokenHash, after.LastSeen)
	}

	// A fresh enrollment can report normally.
	newKeyHash := hashToken("vtl_report_new_0123456789")
	newTokenHash := hashToken("device-token-two")
	if _, err := store.BindDevice(ctx, dev.ID, newKeyHash, EnrollMeta{
		TokenHash: newTokenHash, Hostname: "report-vm",
	}); err != nil {
		t.Fatalf("BindDevice new key: %v", err)
	}
	if err := store.SaveReport(ctx, dev.ID, newTokenHash, "10.0.0.9", "test", rep, 300); err != nil {
		t.Fatalf("SaveReport with active token: %v", err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM reports WHERE device_id = ?`, dev.ID).Scan(&count); err != nil {
		t.Fatalf("count reports: %v", err)
	}
	if count != 1 {
		t.Fatalf("active report persisted %d rows, want 1", count)
	}

	// Deleting a machine also rejects an in-flight report atomically.
	if _, err := store.DeleteDevice(ctx, dev.ID); err != nil {
		t.Fatalf("DeleteDevice: %v", err)
	}
	if err := store.SaveReport(ctx, dev.ID, newTokenHash, "10.0.0.9", "test", rep, 400); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SaveReport for deleted device error = %v, want ErrNotFound", err)
	}
}

func TestClientIPUsesAllForwardedForHeaderLines(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.RemoteAddr = "172.18.0.2:1234"
	// Client-supplied line first, proxy-appended line second.
	req.Header.Add("X-Forwarded-For", "198.51.100.7")
	req.Header.Add("X-Forwarded-For", "203.0.113.25")
	if got := clientIP(req, true); got != "203.0.113.25" {
		t.Fatalf("clientIP with trusted proxy = %q, want right-most proxy-appended IP", got)
	}
	if got := clientIP(req, false); got != "172.18.0.2" {
		t.Fatalf("clientIP without proxy trust = %q, want peer IP", got)
	}
}

func TestPasswordFingerprintIsStretched(t *testing.T) {
	a := newAuth("correct-horse-battery", "auto", "auto")
	raw := sha256.Sum256([]byte("correct-horse-battery"))
	if a.PasswordFingerprint() == hex.EncodeToString(raw[:]) {
		t.Fatal("session password fingerprint must not be a raw SHA-256 of ADMIN_PASSWORD")
	}
	if len(a.PasswordFingerprint()) != 64 {
		t.Fatalf("unexpected password fingerprint length: %d", len(a.PasswordFingerprint()))
	}
	if !a.CheckPassword("correct-horse-battery") || a.CheckPassword("wrong-horse-battery") {
		t.Fatal("CheckPassword returned the wrong result")
	}
}

func TestLoadConfigRejectsWeakPasswordStems(t *testing.T) {
	t.Setenv("PORT", "8080")
	t.Setenv("LISTEN_ADDR", "")
	t.Setenv("COOKIE_SECURE", "auto")
	t.Setenv("TRUST_PROXY", "auto")
	t.Setenv("VITALS_DB", "")
	for _, bad := range []string{"password1234", "admin123456", "PASSWORD-2026", "secret-2026!"} {
		t.Setenv("ADMIN_PASSWORD", bad)
		if _, err := loadConfig(); err == nil {
			t.Errorf("ADMIN_PASSWORD %q should be rejected", bad)
		}
	}
	for _, good := range []string{"dev-admin-password-123", "s3cure-admin-passphrase"} {
		t.Setenv("ADMIN_PASSWORD", good)
		if _, err := loadConfig(); err != nil {
			t.Errorf("ADMIN_PASSWORD %q should be accepted: %v", good, err)
		}
	}
}
