package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestEnv(t *testing.T) (*Server, *httptest.Server, *http.Client, *time.Time) {
	t.Helper()
	store, err := openStore(filepath.Join(t.TempDir(), "vitals-test.db"))
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	cfg := Config{
		AdminPassword: "correct-horse-battery",
		AgentKey:      "enroll-key-0123456789",
		SessionSecret: []byte("test-session-secret-0123456789"),
		CookieSecure:  "false",
		Version:       "test",
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := newServer(cfg, store, logger)
	clock := time.Unix(1_800_000_000, 0)
	srv.now = func() time.Time { return clock }
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	return srv, ts, client, &clock
}

func doReq(t *testing.T, client *http.Client, method, url string, body any, bearer string) (int, []byte, http.Header) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, data, resp.Header
}

func mustStatus(t *testing.T, got, want int, body []byte) {
	t.Helper()
	if got != want {
		t.Fatalf("status = %d, want %d; body: %s", got, want, strings.TrimSpace(string(body)))
	}
}

func decode[T any](t *testing.T, data []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("decode %s: %v", string(data), err)
	}
	return v
}

func enrollAgent(t *testing.T, client *http.Client, base, key, name string) agentConfigResponse {
	t.Helper()
	status, body, _ := doReq(t, client, http.MethodPost, base+"/api/agent/enroll", map[string]any{
		"name": name, "hostname": name, "os": "Ubuntu 24.04 LTS", "kernel": "6.8.0", "arch": "amd64", "agent_version": "test",
	}, key)
	mustStatus(t, status, http.StatusOK, body)
	return decode[agentConfigResponse](t, body)
}

func sampleReport(cpu float64) map[string]any {
	return map[string]any{
		"cpu": cpu, "mem": 42.5, "disk": 61.2,
		"mem_used": 6_800_000_000, "mem_total": 16_000_000_000,
		"disk_used": 240_000_000_000, "disk_total": 400_000_000_000,
		"load1": 0.42, "uptime": 123456, "cores": 4,
		"top_cpu":           []map[string]any{{"name": "postgres", "pid": 101, "cpu": 3.2, "mem": 200_000_000}},
		"top_mem":           []map[string]any{{"name": "postgres", "pid": 101, "cpu": 3.2, "mem": 200_000_000}},
		"reported_interval": 30, "agent_version": "0.1.0-test",
	}
}

func login(t *testing.T, client *http.Client, base, password string) (int, []byte) {
	t.Helper()
	status, body, _ := doReq(t, client, http.MethodPost, base+"/api/auth/login", map[string]string{"password": password}, "")
	return status, body
}

func TestAuthFlowAndSecurityHeaders(t *testing.T) {
	_, ts, client, _ := newTestEnv(t)
	base := ts.URL

	status, body, headers := doReq(t, client, http.MethodGet, base+"/healthz", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	if headers.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(headers.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatalf("missing security headers: %v", headers)
	}

	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/overview", nil, "")
	mustStatus(t, status, http.StatusUnauthorized, body)

	status, body = login(t, client, base, "wrong-password")
	mustStatus(t, status, http.StatusUnauthorized, body)
	if !strings.Contains(string(body), "Incorrect password") {
		t.Fatalf("unexpected error body: %s", body)
	}

	status, body = login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)

	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/auth/me", nil, "")
	mustStatus(t, status, http.StatusOK, body)

	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/overview", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	ov := decode[overviewResponse](t, body)
	if ov.Summary.Total != 0 || ov.Settings.IntervalSeconds != 30 || ov.Settings.OfflineAfterMisses != 3 || ov.Settings.RetentionDays != 30 || ov.Settings.ConfigVersion != 1 {
		t.Fatalf("unexpected initial overview: %+v", ov)
	}
	if ov.Devices == nil {
		t.Fatalf("devices should be an empty array, not null")
	}

	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/auth/logout", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/overview", nil, "")
	mustStatus(t, status, http.StatusUnauthorized, body)
}

func TestLoginRateLimit(t *testing.T) {
	srv, ts, client, clock := newTestEnv(t)
	base := ts.URL
	for i := 0; i < loginMaxFailures; i++ {
		status, body := login(t, client, base, "nope")
		mustStatus(t, status, http.StatusUnauthorized, body)
	}
	status, body := login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusTooManyRequests, body)
	*clock = clock.Add(loginWindow + time.Second)
	status, body = login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)
	_ = srv
}

func TestEnrollReportSettingsAndStatus(t *testing.T) {
	_, ts, client, clock := newTestEnv(t)
	base := ts.URL

	status, body := login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)

	// Enrollment requires the shared key.
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/enroll", map[string]string{"name": "atlas-01"}, "wrong-key-0123456789")
	mustStatus(t, status, http.StatusUnauthorized, body)

	enr := enrollAgent(t, client, base, "enroll-key-0123456789", "atlas-01")
	if enr.DeviceID == "" || enr.DeviceToken == "" || enr.IntervalSeconds != 30 || enr.OfflineAfterSeconds != 90 || enr.ConfigVersion != 1 || enr.Name != "atlas-01" {
		t.Fatalf("unexpected enroll response: %+v", enr)
	}

	// Reports require the per-device token, not the enrollment key.
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(10), "")
	mustStatus(t, status, http.StatusUnauthorized, body)
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(10), "enroll-key-0123456789")
	mustStatus(t, status, http.StatusUnauthorized, body)

	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(-1), enr.DeviceToken)
	mustStatus(t, status, http.StatusBadRequest, body)

	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(12.5), enr.DeviceToken)
	mustStatus(t, status, http.StatusOK, body)
	rep := decode[agentConfigResponse](t, body)
	if rep.IntervalSeconds != 30 || rep.ConfigVersion != 1 || rep.OfflineAfterSeconds != 90 {
		t.Fatalf("unexpected report response: %+v", rep)
	}

	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/overview", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	ov := decode[overviewResponse](t, body)
	if ov.Summary.Total != 1 || ov.Summary.Online != 1 || ov.Summary.Offline != 0 || ov.Summary.Pending != 0 {
		t.Fatalf("unexpected summary: %+v", ov.Summary)
	}
	dev := ov.Devices[0]
	if dev.Status != "online" || dev.Latest == nil || dev.Latest.CPU != 12.5 || dev.Latest.Mem != 42.5 || dev.Latest.Disk != 61.2 {
		t.Fatalf("unexpected device view: %+v", dev)
	}
	if len(dev.Latest.TopCPU) != 1 || dev.Latest.TopCPU[0].Name != "postgres" || dev.Latest.TopCPU[0].Mem != 200_000_000 {
		t.Fatalf("process list not stored: %+v", dev.Latest.TopCPU)
	}
	if dev.AgentVersion != "0.1.0-test" || dev.OS != "Ubuntu 24.04 LTS" || dev.LastIP == "" {
		t.Fatalf("metadata missing: %+v", dev)
	}
	if dev.Spark == nil || len(dev.Spark.CPU) != 1 || dev.Spark.CPU[0] != 12.5 {
		t.Fatalf("sparkline data missing: %+v", dev.Spark)
	}

	// Advance the clock past 3 * 30s of silence -> offline without any write.
	*clock = clock.Add(91 * time.Second)
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/overview", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	ov = decode[overviewResponse](t, body)
	if ov.Devices[0].Status != "offline" || ov.Summary.Offline != 1 || ov.Summary.Online != 0 {
		t.Fatalf("device should be offline after 91s, got %s / %+v", ov.Devices[0].Status, ov.Summary)
	}
	// Just inside the window, it is still online.
	*clock = clock.Add(-2 * time.Second) // 89s total
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/overview", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	ov = decode[overviewResponse](t, body)
	if ov.Devices[0].Status != "online" {
		t.Fatalf("device should be online at 89s, got %s", ov.Devices[0].Status)
	}

	// Changing settings bumps config_version and reaches the agent on its next report.
	status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/settings", map[string]int{"interval_seconds": 10, "offline_after_misses": 2, "retention_days": 7}, "")
	mustStatus(t, status, http.StatusOK, body)
	settings := decode[Settings](t, body)
	if settings.IntervalSeconds != 10 || settings.OfflineAfterMisses != 2 || settings.RetentionDays != 7 || settings.ConfigVersion != 2 {
		t.Fatalf("unexpected settings: %+v", settings)
	}
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(20), enr.DeviceToken)
	mustStatus(t, status, http.StatusOK, body)
	rep = decode[agentConfigResponse](t, body)
	if rep.IntervalSeconds != 10 || rep.OfflineAfterSeconds != 20 || rep.ConfigVersion != 2 {
		t.Fatalf("agent did not receive new interval: %+v", rep)
	}
	// 20s silent limit with the new interval.
	*clock = clock.Add(21 * time.Second)
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/overview", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	ov = decode[overviewResponse](t, body)
	if ov.Devices[0].Status != "offline" || ov.Devices[0].OfflineAfterSeconds != 20 {
		t.Fatalf("expected offline after 21s with 20s threshold: %+v", ov.Devices[0])
	}

	// Validation errors.
	for _, payload := range []map[string]any{
		{"interval_seconds": 2}, {"interval_seconds": 3601}, {"offline_after_misses": 1}, {"offline_after_misses": 21}, {"retention_days": 0}, {"retention_days": 366}, {},
	} {
		status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/settings", payload, "")
		mustStatus(t, status, http.StatusBadRequest, body)
	}

	// Device-level interval override, then clearing it.
	status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/devices/"+enr.DeviceID, map[string]any{"interval_override": 5}, "")
	mustStatus(t, status, http.StatusOK, body)
	patched := decode[struct {
		Device DeviceView `json:"device"`
	}](t, body)
	if patched.Device.IntervalSeconds != 5 || patched.Device.OfflineAfterSeconds != 10 || patched.Device.IntervalOverride == nil || *patched.Device.IntervalOverride != 5 {
		t.Fatalf("override not applied: %+v", patched.Device)
	}
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(20), enr.DeviceToken)
	mustStatus(t, status, http.StatusOK, body)
	rep = decode[agentConfigResponse](t, body)
	if rep.IntervalSeconds != 5 || rep.OfflineAfterSeconds != 10 {
		t.Fatalf("override not returned to agent: %+v", rep)
	}
	status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/devices/"+enr.DeviceID, map[string]any{"interval_override": nil}, "")
	mustStatus(t, status, http.StatusOK, body)
	patched = decode[struct {
		Device DeviceView `json:"device"`
	}](t, body)
	if patched.Device.IntervalSeconds != 10 || patched.Device.IntervalOverride != nil {
		t.Fatalf("override not cleared: %+v", patched.Device)
	}
	status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/devices/"+enr.DeviceID, map[string]any{"interval_override": 4}, "")
	mustStatus(t, status, http.StatusBadRequest, body)
}

func TestRenameReEnrollDeleteAndSeries(t *testing.T) {
	_, ts, client, clock := newTestEnv(t)
	base := ts.URL
	status, body := login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)

	a := enrollAgent(t, client, base, "enroll-key-0123456789", "alpha")
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(10), a.DeviceToken)
	mustStatus(t, status, http.StatusOK, body)

	// Second report two buckets later so the series has two points.
	*clock = clock.Add(25 * time.Minute)
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(30), a.DeviceToken)
	mustStatus(t, status, http.StatusOK, body)

	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+a.DeviceID+"?range=1h", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	detail := decode[deviceResponse](t, body)
	if detail.Device.Name != "alpha" || detail.Device.Status != "online" || detail.Device.Latest == nil || detail.Device.Latest.CPU != 30 {
		t.Fatalf("unexpected detail: %+v", detail.Device)
	}
	if detail.Series.Range != "1h" || detail.Series.Step != 30 || len(detail.Series.Points) != 2 {
		t.Fatalf("unexpected series: %+v", detail.Series)
	}
	if detail.Series.Points[0].CPU != 10 || detail.Series.Points[1].CPU != 30 {
		t.Fatalf("unexpected series points: %+v", detail.Series.Points)
	}
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+a.DeviceID+"?range=2h", nil, "")
	mustStatus(t, status, http.StatusBadRequest, body)
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/nope", nil, "")
	mustStatus(t, status, http.StatusNotFound, body)

	b := enrollAgent(t, client, base, "enroll-key-0123456789", "beta")
	status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/devices/"+a.DeviceID, map[string]any{"name": "beta"}, "")
	mustStatus(t, status, http.StatusConflict, body)
	status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/devices/"+a.DeviceID, map[string]any{"name": " alpha-renamed "}, "")
	mustStatus(t, status, http.StatusOK, body)
	patched := decode[struct {
		Device DeviceView `json:"device"`
	}](t, body)
	if patched.Device.Name != "alpha-renamed" {
		t.Fatalf("rename failed: %+v", patched.Device)
	}
	status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/devices/"+a.DeviceID, map[string]any{"name": "   "}, "")
	mustStatus(t, status, http.StatusBadRequest, body)

	// Re-enrolling the same name rotates the token and keeps the same ID/history.
	again := enrollAgent(t, client, base, "enroll-key-0123456789", "BETA")
	if again.DeviceID != b.DeviceID || again.DeviceToken == b.DeviceToken {
		t.Fatalf("re-enroll should reuse device ID and rotate token: old=%+v new=%+v", b, again)
	}
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(5), b.DeviceToken)
	mustStatus(t, status, http.StatusUnauthorized, body)
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(5), again.DeviceToken)
	mustStatus(t, status, http.StatusOK, body)

	// Delete a device: its reports are gone and its token stops working.
	status, body, _ = doReq(t, client, http.MethodDelete, base+"/api/devices/"+a.DeviceID, nil, "")
	mustStatus(t, status, http.StatusNoContent, body)
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(5), a.DeviceToken)
	mustStatus(t, status, http.StatusUnauthorized, body)
	status, body, _ = doReq(t, client, http.MethodDelete, base+"/api/devices/"+a.DeviceID, nil, "")
	mustStatus(t, status, http.StatusNotFound, body)

	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/overview", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	ov := decode[overviewResponse](t, body)
	if ov.Summary.Total != 1 || ov.Devices[0].Name != "beta" {
		t.Fatalf("unexpected overview after delete: %+v", ov)
	}
}

func TestSessionInvalidationAndCookies(t *testing.T) {
	srv, ts, client, clock := newTestEnv(t)
	base := ts.URL
	status, body := login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)

	token := srv.auth.NewSession(*clock)
	if !srv.auth.ValidSession(token, *clock) {
		t.Fatal("fresh token should be valid")
	}
	if srv.auth.ValidSession(token, clock.Add(sessionTTL+time.Second)) {
		t.Fatal("expired token should be invalid")
	}
	if srv.auth.ValidSession(token+"x", *clock) {
		t.Fatal("tampered token should be invalid")
	}

	// A different admin password invalidates the old token even with the same session secret.
	other := newAuth("a-new-admin-password", srv.cfg.SessionSecret, "false")
	if other.ValidSession(token, *clock) {
		t.Fatal("token should be invalid after the admin password changes")
	}

	// Auto cookie security trusts X-Forwarded-Proto from the TLS-terminating proxy.
	auto := newAuth("correct-horse-battery", srv.cfg.SessionSecret, "auto")
	req, _ := http.NewRequest(http.MethodPost, base+"/api/auth/login", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	auto.setSessionCookie(rec, req, token, clock.Add(sessionTTL), 100)
	if !strings.Contains(rec.Header().Get("Set-Cookie"), "Secure") {
		t.Fatalf("expected Secure cookie behind HTTPS proxy: %s", rec.Header().Get("Set-Cookie"))
	}
	req.Header.Del("X-Forwarded-Proto")
	rec = httptest.NewRecorder()
	auto.setSessionCookie(rec, req, token, clock.Add(sessionTTL), 100)
	if strings.Contains(rec.Header().Get("Set-Cookie"), "Secure") {
		t.Fatalf("did not expect Secure cookie on plain HTTP: %s", rec.Header().Get("Set-Cookie"))
	}
}

func TestChooseStep(t *testing.T) {
	cases := []struct {
		span int64
		max  int
		want int64
	}{
		{900, 180, 5},
		{3600, 180, 30},
		{21600, 180, 120},
		{86400, 180, 600},
		{604800, 180, 3600},
		{2592000, 180, 14400},
		{3600, 30, 120},
		{0, 10, 30},
	}
	for _, c := range cases {
		if got := chooseStep(c.span, c.max); got != c.want {
			t.Errorf("chooseStep(%d, %d) = %d, want %d", c.span, c.max, got, c.want)
		}
	}
}
