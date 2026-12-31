package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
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
		CookieSecure:  "false",
		TrustProxy:    "auto",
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

type createdDeviceResponse struct {
	Device     DeviceView `json:"device"`
	InstallKey string     `json:"install_key"`
	Settings   Settings   `json:"settings"`
}

func createDevice(t *testing.T, client *http.Client, base, name string) createdDeviceResponse {
	t.Helper()
	status, body, _ := doReq(t, client, http.MethodPost, base+"/api/devices", map[string]string{"name": name}, "")
	mustStatus(t, status, http.StatusCreated, body)
	out := decode[createdDeviceResponse](t, body)
	if out.InstallKey == "" || out.Device.ID == "" || out.Device.Status != "pending" {
		t.Fatalf("unexpected create-device response: %+v", out)
	}
	return out
}

func enrollWithKey(t *testing.T, client *http.Client, base, key, name string) agentConfigResponse {
	t.Helper()
	status, body, _ := doReq(t, client, http.MethodPost, base+"/api/agent/enroll", map[string]any{
		"name": name, "hostname": name, "os": "Ubuntu 24.04 LTS", "kernel": "6.8.0", "arch": "amd64", "agent_version": "test",
	}, key)
	mustStatus(t, status, http.StatusOK, body)
	return decode[agentConfigResponse](t, body)
}

func enrollAgent(t *testing.T, client *http.Client, base, name string) agentConfigResponse {
	t.Helper()
	created := createDevice(t, client, base, name)
	resp := enrollWithKey(t, client, base, created.InstallKey, name)
	if resp.DeviceID != created.Device.ID {
		t.Fatalf("enroll returned device %q, want %q", resp.DeviceID, created.Device.ID)
	}
	return resp
}

func rotateInstallKey(t *testing.T, client *http.Client, base, id string) createdDeviceResponse {
	t.Helper()
	status, body, _ := doReq(t, client, http.MethodPost, base+"/api/devices/"+id+"/install-key", map[string]string{}, "")
	mustStatus(t, status, http.StatusOK, body)
	out := decode[createdDeviceResponse](t, body)
	if out.InstallKey == "" || out.Device.ID != id || out.Device.Status != "pending" || out.Device.Latest != nil {
		t.Fatalf("unexpected install-key response: %+v", out)
	}
	return out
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
	if headers.Get("Strict-Transport-Security") != "" {
		t.Fatalf("HSTS must not be sent over plain HTTP: %q", headers.Get("Strict-Transport-Security"))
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

	// Logout requires a JSON body (cross-site HTML forms cannot send it).
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/auth/logout", nil, "")
	mustStatus(t, status, http.StatusBadRequest, body)
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/auth/logout", map[string]string{}, "")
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

	// Creating a machine requires the admin session and returns one unique key.
	created := createDevice(t, client, base, "atlas-01")
	if !strings.HasPrefix(created.InstallKey, enrollmentKeyPrefix) || len(created.InstallKey) < 40 {
		t.Fatalf("unexpected enrollment key shape: %q", created.InstallKey)
	}
	other := createDevice(t, client, base, "atlas-02")
	if other.InstallKey == created.InstallKey {
		t.Fatal("two machines must never share an enrollment key")
	}
	// Names are unique (case-insensitive).
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/devices", map[string]string{"name": "ATLAS-01"}, "")
	mustStatus(t, status, http.StatusConflict, body)
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/devices", map[string]string{"name": "  "}, "")
	mustStatus(t, status, http.StatusBadRequest, body)

	// Enrollment requires a valid per-machine key; no key and unknown keys fail.
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/enroll", map[string]string{"hostname": "x"}, "")
	mustStatus(t, status, http.StatusUnauthorized, body)
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/enroll", map[string]string{"hostname": "x"}, "vtl_wrong-key-0123456789")
	mustStatus(t, status, http.StatusUnauthorized, body)

	enr := enrollWithKey(t, client, base, created.InstallKey, "atlas-01")
	if enr.DeviceID != created.Device.ID || enr.DeviceToken == "" || enr.IntervalSeconds != 30 || enr.OfflineAfterSeconds != 90 || enr.ConfigVersion != 1 || enr.Name != "atlas-01" {
		t.Fatalf("unexpected enroll response: %+v", enr)
	}
	// The agent cannot choose a different dashboard name with its key.
	otherEnr := enrollWithKey(t, client, base, other.InstallKey, "renamed-by-agent")
	if otherEnr.DeviceID != other.Device.ID || otherEnr.Name != "atlas-02" {
		t.Fatalf("enrollment key must stay bound to its own machine: %+v", otherEnr)
	}

	// Reports require the per-device token, not the enrollment key.
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(10), "")
	mustStatus(t, status, http.StatusUnauthorized, body)
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(10), created.InstallKey)
	mustStatus(t, status, http.StatusUnauthorized, body)
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(10), other.InstallKey)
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
	if ov.Summary.Total != 2 || ov.Summary.Online != 1 || ov.Summary.Offline != 0 || ov.Summary.Pending != 1 {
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
		{"interval_seconds": 2}, {"interval_seconds": 3601}, {"offline_after_misses": 1}, {"offline_after_misses": 21}, {"retention_days": -1}, {"retention_days": 366}, {},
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

	createdA := createDevice(t, client, base, "alpha")
	a := enrollWithKey(t, client, base, createdA.InstallKey, "alpha")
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

	createdB := createDevice(t, client, base, "beta")
	b := enrollWithKey(t, client, base, createdB.InstallKey, "beta")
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

	// Install keys are single-use: enrolling beta consumed its key. Reusing it
	// fails, and only a fresh key from the dashboard can enroll that machine
	// again. That new key rotates the token and keeps the same ID/history.
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/enroll", map[string]any{"hostname": "beta", "os": "Linux"}, createdB.InstallKey)
	mustStatus(t, status, http.StatusUnauthorized, body)
	rotated := rotateInstallKey(t, client, base, b.DeviceID)
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(5), b.DeviceToken)
	mustStatus(t, status, http.StatusUnauthorized, body)
	again := enrollWithKey(t, client, base, rotated.InstallKey, "beta")
	if again.DeviceID != b.DeviceID || again.DeviceToken == b.DeviceToken {
		t.Fatalf("re-enroll should reuse device ID and rotate token: old=%+v new=%+v", b, again)
	}
	// The fresh key is also consumed after use.
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/enroll", map[string]any{"hostname": "beta"}, rotated.InstallKey)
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

func TestSessionLifecycleAndCookies(t *testing.T) {
	srv, ts, client, clock := newTestEnv(t)
	base := ts.URL
	status, body := login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)

	u, _ := url.Parse(base)
	cookies := client.Jar.Cookies(u)
	if len(cookies) != 1 || cookies[0].Name != sessionCookieName || len(cookies[0].Value) < 40 {
		t.Fatalf("expected one opaque session cookie, got %+v", cookies)
	}
	token := cookies[0].Value
	// Only a hash of the session token is stored server-side.
	var storedHash string
	if err := srv.store.db.QueryRow(`SELECT token_hash FROM sessions LIMIT 1`).Scan(&storedHash); err != nil {
		t.Fatalf("session row missing: %v", err)
	}
	if storedHash == token || storedHash != hashToken(token) {
		t.Fatalf("session token should be stored hashed: stored=%q", storedHash)
	}

	// Replaying the captured cookie after logout fails because the server
	// session was deleted, not just because the browser dropped its cookie.
	replayURL, _ := url.Parse(base)
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/auth/logout", map[string]string{}, "")
	mustStatus(t, status, http.StatusOK, body)
	// The original client's cookie was cleared by the jar, so force the captured
	// token back into a cookie header to prove server-side revocation.
	req, _ := http.NewRequest(http.MethodGet, base+"/api/overview", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("captured session cookie still worked after logout: HTTP %d", resp.StatusCode)
	}

	// A tampered token is rejected.
	req, _ = http.NewRequest(http.MethodGet, base+"/api/overview", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token + "x"})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("tampered token accepted: HTTP %d", resp.StatusCode)
	}

	// Sessions expire after sessionTTL.
	status, body = login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)
	fresh := client.Jar.Cookies(replayURL)[0].Value
	*clock = clock.Add(sessionTTL + time.Second)
	req, _ = http.NewRequest(http.MethodGet, base+"/api/overview", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: fresh})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired session accepted: HTTP %d", resp.StatusCode)
	}

	// Changing ADMIN_PASSWORD invalidates sessions created with the old
	// password, even though the session row still exists.
	status, body = login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)
	oldToken := client.Jar.Cookies(replayURL)[0].Value
	cfg2 := srv.cfg
	cfg2.AdminPassword = "a-new-admin-password"
	rotated := newServer(cfg2, srv.store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rotated.now = srv.now
	ts2 := httptest.NewServer(rotated.Handler())
	defer ts2.Close()
	req, _ = http.NewRequest(http.MethodGet, ts2.URL+"/api/overview", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: oldToken})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old-password session accepted after password change: HTTP %d", resp.StatusCode)
	}
	status, body = login(t, client, ts2.URL, "a-new-admin-password")
	mustStatus(t, status, http.StatusOK, body)

	// Cookie security + proxy trust.
	auto := newAuth("correct-horse-battery", "auto", "auto")
	proxyReq, _ := http.NewRequest(http.MethodPost, base+"/api/auth/login", nil)
	proxyReq.RemoteAddr = "172.18.0.2:4321" // private Docker/Traefik peer
	proxyReq.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	auto.setSessionCookie(rec, proxyReq, "t", clock.Add(sessionTTL), 100)
	if !strings.Contains(rec.Header().Get("Set-Cookie"), "Secure") || !auto.RequestIsHTTPS(proxyReq) {
		t.Fatalf("expected Secure cookie + HTTPS through a private proxy: %s", rec.Header().Get("Set-Cookie"))
	}
	// A public peer cannot spoof X-Forwarded-Proto in auto mode.
	proxyReq.RemoteAddr = "203.0.113.9:4321"
	rec = httptest.NewRecorder()
	auto.setSessionCookie(rec, proxyReq, "t", clock.Add(sessionTTL), 100)
	if strings.Contains(rec.Header().Get("Set-Cookie"), "Secure") || auto.RequestIsHTTPS(proxyReq) {
		t.Fatalf("public peer must not control Secure/HSTS via X-Forwarded-Proto: %s", rec.Header().Get("Set-Cookie"))
	}
	// TRUST_PROXY=false ignores forwarded proto even from a private peer.
	noTrust := newAuth("correct-horse-battery", "auto", "false")
	proxyReq.RemoteAddr = "127.0.0.1:4321"
	rec = httptest.NewRecorder()
	noTrust.setSessionCookie(rec, proxyReq, "t", clock.Add(sessionTTL), 100)
	if strings.Contains(rec.Header().Get("Set-Cookie"), "Secure") {
		t.Fatal("TRUST_PROXY=false should not trust X-Forwarded-Proto")
	}
	// TRUST_PROXY=true trusts forwarded proto from any peer.
	always := newAuth("correct-horse-battery", "auto", "true")
	proxyReq.RemoteAddr = "203.0.113.9:4321"
	rec = httptest.NewRecorder()
	always.setSessionCookie(rec, proxyReq, "t", clock.Add(sessionTTL), 100)
	if !strings.Contains(rec.Header().Get("Set-Cookie"), "Secure") {
		t.Fatal("TRUST_PROXY=true should honour X-Forwarded-Proto")
	}
}

func TestOriginChecksAndCSRF(t *testing.T) {
	_, ts, client, _ := newTestEnv(t)
	base := ts.URL
	status, body := login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)

	// Cross-origin state change with a valid session cookie is rejected.
	req, _ := http.NewRequest(http.MethodPatch, base+"/api/settings", strings.NewReader(`{"interval_seconds": 45}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin PATCH = %d, want 403", resp.StatusCode)
	}
	// Same-origin browser request is accepted (Origin matches Host).
	req, _ = http.NewRequest(http.MethodPatch, base+"/api/settings", strings.NewReader(`{"interval_seconds": 45}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", base)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("same-origin PATCH = %d, want 200", resp.StatusCode)
	}
	// Cross-origin logout is rejected and does not clear the session.
	req, _ = http.NewRequest(http.MethodPost, base+"/api/auth/logout", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin logout = %d, want 403", resp.StatusCode)
	}
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/overview", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	// Missing Content-Type on JSON endpoints is rejected.
	req, _ = http.NewRequest(http.MethodPatch, base+"/api/settings", strings.NewReader(`{"interval_seconds": 45}`))
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing Content-Type PATCH = %d, want 400", resp.StatusCode)
	}

	// HTTPS seen through a trusted local proxy gets HSTS.
	req, _ = http.NewRequest(http.MethodGet, base+"/healthz", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Strict-Transport-Security") == "" {
		t.Fatal("expected HSTS when the request arrived via a trusted HTTPS proxy")
	}
}

func rangeKeys(ranges []RangeOption) string {
	keys := make([]string, len(ranges))
	for i, r := range ranges {
		keys[i] = r.Key
	}
	return strings.Join(keys, ",")
}

func TestAvailableRangesFollowRetention(t *testing.T) {
	cases := []struct {
		retention int
		want      string
	}{
		{1, "15m,1h,6h,24h"},
		{7, "15m,1h,6h,24h,7d"},
		{30, "15m,1h,6h,24h,7d,30d"},
		{45, "15m,1h,6h,24h,7d,30d,45d"},
		{90, "15m,1h,6h,24h,7d,30d,90d"},
		{120, "15m,1h,6h,24h,7d,30d,90d,120d"},
		{180, "15m,1h,6h,24h,7d,30d,90d,180d"},
		{200, "15m,1h,6h,24h,7d,30d,90d,180d,200d"},
		{365, "15m,1h,6h,24h,7d,30d,90d,180d,365d"},
	}
	for _, c := range cases {
		if got := rangeKeys(availableRanges(c.retention)); got != c.want {
			t.Errorf("availableRanges(%d) = %s, want %s", c.retention, got, c.want)
		}
	}
}

func TestResolveRangeAndCustomWindow(t *testing.T) {
	now := int64(1_800_000_000)
	label, since, until, ok := resolveRange("90d", 45, now)
	if !ok || label != "45d" || until != now || since != now-45*daySeconds {
		t.Fatalf("90d with 45d retention should clamp: %q %d %d %v", label, since, until, ok)
	}
	label, since, _, ok = resolveRange("7d", 30, now)
	if !ok || label != "7d" || since != now-7*daySeconds {
		t.Fatalf("7d failed: %q %d %v", label, since, ok)
	}
	for _, bad := range []string{"", "2h", "0d", "366d", "07d", "+7d", "1y", "30D", "d"} {
		if _, _, _, ok := resolveRange(bad, 365, now); ok {
			t.Errorf("range %q should be rejected", bad)
		}
	}
	for _, good := range []string{"15m", "1h", "6h", "24h", "1d", "30d", "365d"} {
		if _, _, _, ok := resolveRange(good, 365, now); !ok {
			t.Errorf("range %q should be accepted", good)
		}
	}

	from, to, ok := resolveCustomRange(now-3600, now+500, 30, now)
	if !ok || to != now || from != now-3600 {
		t.Fatalf("custom window should clamp the future end: %d %d %v", from, to, ok)
	}
	from, to, ok = resolveCustomRange(10, now-60, 7, now)
	wantEarliest := now - 7*daySeconds
	if !ok || from != wantEarliest || to != now-60 {
		t.Fatalf("custom window should clamp to retention: %d %d %v (want from %d)", from, to, ok, wantEarliest)
	}
	for _, c := range [][2]int64{{now, now}, {now + 10, now + 20}, {now - 10, now - 20}} {
		if _, _, ok := resolveCustomRange(c[0], c[1], 30, now); ok {
			t.Errorf("custom window %v should be rejected", c)
		}
	}
}

func TestRangesRetentionAndCustomWindowAPI(t *testing.T) {
	_, ts, client, clock := newTestEnv(t)
	base := ts.URL
	status, body := login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)
	enr := enrollAgent(t, client, base, "range-vm")

	// Three reports 30 minutes apart.
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(10), enr.DeviceToken)
	mustStatus(t, status, http.StatusOK, body)
	*clock = clock.Add(30 * time.Minute)
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(30), enr.DeviceToken)
	mustStatus(t, status, http.StatusOK, body)
	*clock = clock.Add(30 * time.Minute)
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", sampleReport(50), enr.DeviceToken)
	mustStatus(t, status, http.StatusOK, body)
	now := clock.Unix()

	// 45 days of retention unlocks a 45d range and nothing longer.
	status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/settings", map[string]int{"retention_days": 45}, "")
	mustStatus(t, status, http.StatusOK, body)
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+enr.DeviceID+"?range=30d", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	detail := decode[deviceResponse](t, body)
	if detail.Series.Range != "30d" || rangeKeys(detail.Ranges) != "15m,1h,6h,24h,7d,30d,45d" {
		t.Fatalf("unexpected 45d-retention response: range=%q ranges=%s", detail.Series.Range, rangeKeys(detail.Ranges))
	}
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+enr.DeviceID+"?range=45d", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	detail = decode[deviceResponse](t, body)
	if detail.Series.Range != "45d" || detail.Series.Since != now-45*daySeconds || detail.Series.Step != 21600 {
		t.Fatalf("45d series unexpected: %+v", detail.Series)
	}
	if len(detail.Series.Points) != 1 || detail.Series.Points[0].N != 3 || detail.Series.Points[0].CPU != 30 {
		t.Fatalf("45d series should average all three reports into one 6h bucket: %+v", detail.Series.Points)
	}
	// A stale client asking for 90d is clamped to the whole 45d retention window.
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+enr.DeviceID+"?range=90d", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	detail = decode[deviceResponse](t, body)
	if detail.Series.Range != "45d" || detail.Series.Since != now-45*daySeconds {
		t.Fatalf("90d should clamp to 45d: %+v", detail.Series)
	}
	// Unknown or unsupported range keys are still rejected.
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+enr.DeviceID+"?range=2h", nil, "")
	mustStatus(t, status, http.StatusBadRequest, body)
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+enr.DeviceID+"?range=366d", nil, "")
	mustStatus(t, status, http.StatusBadRequest, body)

	// 200 days of retention adds 90d, 180d and 200d (no 365d yet).
	status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/settings", map[string]int{"retention_days": 200}, "")
	mustStatus(t, status, http.StatusOK, body)
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+enr.DeviceID+"?range=90d", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	detail = decode[deviceResponse](t, body)
	if detail.Series.Range != "90d" || rangeKeys(detail.Ranges) != "15m,1h,6h,24h,7d,30d,90d,180d,200d" {
		t.Fatalf("unexpected 200d-retention response: range=%q ranges=%s", detail.Series.Range, rangeKeys(detail.Ranges))
	}
	if len(detail.Series.Points) != 1 || detail.Series.Points[0].N != 3 || detail.Series.Step != 43200 {
		t.Fatalf("90d series should average all three reports into one 12h bucket: %+v", detail.Series)
	}

	// Drag selection: a custom window between the first and last reports.
	from := now - 45*60
	to := now - 15*60
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+enr.DeviceID+"?from="+strconv.FormatInt(from, 10)+"&to="+strconv.FormatInt(to, 10), nil, "")
	mustStatus(t, status, http.StatusOK, body)
	detail = decode[deviceResponse](t, body)
	if detail.Series.Range != "custom" || detail.Series.Since != from || detail.Series.Until != to {
		t.Fatalf("custom window bounds mismatch: %+v", detail.Series)
	}
	if detail.Series.Step != 10 || len(detail.Series.Points) != 1 || detail.Series.Points[0].CPU != 30 || detail.Series.Points[0].N != 1 {
		t.Fatalf("custom window should contain only the middle report: %+v", detail.Series.Points)
	}

	// Custom windows clamp to retention and now.
	future := now + 3600
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+enr.DeviceID+"?from=10&to="+strconv.FormatInt(future, 10), nil, "")
	mustStatus(t, status, http.StatusOK, body)
	detail = decode[deviceResponse](t, body)
	if detail.Series.Until != now || detail.Series.Since != now-200*daySeconds {
		t.Fatalf("custom window should clamp to [retention, now]: since=%d until=%d", detail.Series.Since, detail.Series.Until)
	}

	// Bad custom window parameters.
	for _, qs := range []string{
		"from=100",
		"to=100",
		"from=abc&to=200",
		"from=100&to=100",
		"from=200&to=100",
	} {
		status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+enr.DeviceID+"?"+qs, nil, "")
		mustStatus(t, status, http.StatusBadRequest, body)
	}
}

func TestDeviceNameValidationRejectsSpoofing(t *testing.T) {
	_, ts, client, _ := newTestEnv(t)
	base := ts.URL
	status, body := login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)
	created := createDevice(t, client, base, "name-vm")

	for _, bad := range []string{"ev\u202eil", "zero\u200bwidth", "line\u2028sep", "a/b", "<b>x</b>", "tab\tname", strings.Repeat("a", 49)} {
		status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/devices/"+created.Device.ID, map[string]string{"name": bad}, "")
		mustStatus(t, status, http.StatusBadRequest, body)
	}
	status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/devices/"+created.Device.ID, map[string]string{"name": "café-01"}, "")
	mustStatus(t, status, http.StatusOK, body)
	patched := decode[struct {
		Device DeviceView `json:"device"`
	}](t, body)
	if patched.Device.Name != "café-01" {
		t.Fatalf("valid unicode name rejected or changed: %q", patched.Device.Name)
	}
}

func TestReportLimiterCapsRunawayAgent(t *testing.T) {
	l := newReportLimiter()
	now := int64(1_800_000_000)
	allowedCount := 0
	for i := 0; i < 500; i++ {
		ok, retry := l.allow("dev1", now, 3600) // slow machine => floor of 120 reports/hour
		if !ok {
			if retry <= 0 || retry > 3600 {
				t.Fatalf("unexpected retry-after: %d", retry)
			}
			break
		}
		allowedCount++
	}
	if allowedCount != 120 {
		t.Fatalf("allowed %d reports, want 120", allowedCount)
	}
	// A different device has its own allowance.
	if ok, _ := l.allow("dev2", now, 30); !ok {
		t.Fatal("second device should have its own quota")
	}
	// After the window passes, dev1 is allowed again.
	if ok, _ := l.allow("dev1", now+3601, 3600); !ok {
		t.Fatal("device should be allowed again after the rolling window passes")
	}
}

func TestLoadConfigValidation(t *testing.T) {
	t.Setenv("PORT", "8080")
	t.Setenv("LISTEN_ADDR", "")
	t.Setenv("COOKIE_SECURE", "auto")
	t.Setenv("TRUST_PROXY", "auto")
	t.Setenv("VITALS_DB", "")

	for _, bad := range []string{"", "short-pass", "change-me-to-a-long-password", "replace-me-please-123", "password123"} {
		t.Setenv("ADMIN_PASSWORD", bad)
		if _, err := loadConfig(); err == nil {
			t.Errorf("ADMIN_PASSWORD %q should be rejected", bad)
		}
	}
	t.Setenv("ADMIN_PASSWORD", "s3cure-admin-passphrase")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if cfg.TrustProxy != "auto" || cfg.CookieSecure != "auto" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	t.Setenv("TRUST_PROXY", "sometimes")
	if _, err := loadConfig(); err == nil {
		t.Fatal("invalid TRUST_PROXY should be rejected")
	}
}

func TestMigrateV1ToV2(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	// Minimal v1 schema with one existing machine.
	if _, err := db.Exec(`
		CREATE TABLE devices (
			id TEXT PRIMARY KEY, name TEXT NOT NULL COLLATE NOCASE UNIQUE, token_hash TEXT NOT NULL UNIQUE,
			created_at INTEGER NOT NULL, last_seen INTEGER, last_ip TEXT NOT NULL DEFAULT '',
			hostname TEXT NOT NULL DEFAULT '', os TEXT NOT NULL DEFAULT '', kernel TEXT NOT NULL DEFAULT '',
			arch TEXT NOT NULL DEFAULT '', agent_version TEXT NOT NULL DEFAULT '', interval_override INTEGER
		);
		INSERT INTO devices (id, name, token_hash, created_at) VALUES ('old1', 'old-vm', 'oldhash', 123);
		CREATE TABLE reports (
			id INTEGER PRIMARY KEY AUTOINCREMENT, device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
			ts INTEGER NOT NULL, cpu REAL NOT NULL, mem REAL NOT NULL, disk REAL NOT NULL,
			mem_used INTEGER NOT NULL DEFAULT 0, mem_total INTEGER NOT NULL DEFAULT 0,
			disk_used INTEGER NOT NULL DEFAULT 0, disk_total INTEGER NOT NULL DEFAULT 0,
			load1 REAL NOT NULL DEFAULT 0, uptime INTEGER NOT NULL DEFAULT 0, cores INTEGER NOT NULL DEFAULT 0
		);
		CREATE INDEX idx_reports_device_ts ON reports(device_id, ts);
		PRAGMA user_version = 1;`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	store, err := openStore(path)
	if err != nil {
		t.Fatalf("openStore v1 database: %v", err)
	}
	defer store.Close()
	var version int
	if err := store.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("schema version = %d (err %v), want %d", version, err, schemaVersion)
	}
	dev, err := store.GetDevice(t.Context(), "old1")
	if err != nil || dev.Name != "old-vm" {
		t.Fatalf("existing device lost during migration: %+v %v", dev, err)
	}
	// Enroll key column + sessions table + retention override exist and new
	// machines can be created. Existing devices inherit the global retention.
	var count int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('devices') WHERE name = 'enroll_key_hash'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("enroll_key_hash column missing after migration: %d %v", count, err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('devices') WHERE name = 'retention_override'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("retention_override column missing after migration: %d %v", count, err)
	}
	if dev.RetentionOverride != nil {
		t.Fatalf("migrated device should inherit global retention, got %v", *dev.RetentionOverride)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&count); err != nil {
		t.Fatalf("sessions table missing after migration: %v", err)
	}
	created, err := store.CreateDevice(t.Context(), "new-vm", hashToken("vtl_key"), 456)
	if err != nil || created.Name != "new-vm" {
		t.Fatalf("CreateDevice after migration failed: %+v %v", created, err)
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
