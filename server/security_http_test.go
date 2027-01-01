package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"unicode"
	"unicode/utf8"
)

func newSecurityTestEnv(t *testing.T, trustProxy string) (*Server, *httptest.Server, *http.Client) {
	t.Helper()
	store, err := openStore(filepath.Join(t.TempDir(), "vitals-test.db"))
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	cfg := Config{
		AdminPassword: "correct-horse-battery",
		CookieSecure:  "false",
		TrustProxy:    trustProxy,
		Version:       "test",
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := newServer(cfg, store, logger)
	clock := time.Unix(1_800_000_000, 0)
	srv.now = func() time.Time { return clock }
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	return srv, ts, &http.Client{Jar: jar}
}

func securityReq(t *testing.T, client *http.Client, method, url string, body []byte, headers map[string]string) (int, []byte, http.Header) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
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

func TestSameOriginRequestOnlyTrustsForwardedHostFromProxy(t *testing.T) {
	// Unit: a client-supplied X-Forwarded-Host must not make its own Origin
	// look same-origin unless the peer is a trusted proxy.
	req := httptest.NewRequest(http.MethodPatch, "http://hub.example/api/settings", nil)
	req.Host = "hub.example"
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("X-Forwarded-Host", "evil.example")
	if sameOriginRequest(req, false) {
		t.Fatal("untrusted X-Forwarded-Host must not satisfy the origin check")
	}
	if !sameOriginRequest(req, true) {
		t.Fatal("trusted proxy X-Forwarded-Host should still satisfy the origin check")
	}
	// Even with a spoofed Sec-Fetch-Site, the untrusted proxy header is ignored.
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if sameOriginRequest(req, false) {
		t.Fatal("untrusted X-Forwarded-Host must not satisfy the origin check")
	}
	// Direct host matches keep working without a proxy.
	direct := httptest.NewRequest(http.MethodPatch, "http://hub.example/api/settings", nil)
	direct.Host = "hub.example"
	direct.Header.Set("Origin", "http://hub.example")
	if !sameOriginRequest(direct, false) {
		t.Fatal("same-origin request to Host should be accepted")
	}
	for _, origin := range []string{"null", "https://hub.example.evil.example", "https://evil.example"} {
		direct.Header.Set("Origin", origin)
		if sameOriginRequest(direct, false) {
			t.Fatalf("origin %q should be rejected", origin)
		}
	}
	// Non-browser requests without Origin are unaffected.
	noOrigin := httptest.NewRequest(http.MethodPost, "http://hub.example/api/auth/login", nil)
	if !sameOriginRequest(noOrigin, false) {
		t.Fatal("requests without Origin should not be blocked")
	}

	// End to end: TRUST_PROXY=false ignores X-Forwarded-Host on login and
	// authenticated mutations.
	_, ts, client := newSecurityTestEnv(t, "false")
	base := ts.URL
	evilHeaders := map[string]string{"Origin": "https://evil.example", "X-Forwarded-Host": "evil.example"}
	status, body, _ := securityReq(t, client, http.MethodPost, base+"/api/auth/login",
		[]byte(`{"password":"correct-horse-battery"}`), evilHeaders)
	mustStatus(t, status, http.StatusForbidden, body)

	status, body = login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)
	status, body, _ = securityReq(t, client, http.MethodPatch, base+"/api/settings",
		[]byte(`{"interval_seconds":45}`), evilHeaders)
	mustStatus(t, status, http.StatusForbidden, body)
	status, body, _ = securityReq(t, client, http.MethodPatch, base+"/api/settings",
		[]byte(`{"interval_seconds":45}`), map[string]string{"Origin": base})
	mustStatus(t, status, http.StatusOK, body)

	// With an explicitly trusted proxy X-Forwarded-Host is still honoured.
	_, tsTrusted, clientTrusted := newSecurityTestEnv(t, "true")
	baseTrusted := tsTrusted.URL
	status, body = login(t, clientTrusted, baseTrusted, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)
	status, body, _ = securityReq(t, clientTrusted, http.MethodPatch, baseTrusted+"/api/settings",
		[]byte(`{"interval_seconds":45}`),
		map[string]string{"Origin": "https://public.example", "X-Forwarded-Host": "public.example"})
	mustStatus(t, status, http.StatusOK, body)
}

func TestSecurityHeadersAndDefaultNoStore(t *testing.T) {
	_, ts, client, _ := newTestEnv(t)
	base := ts.URL

	assertHardening := func(label string, headers http.Header) {
		t.Helper()
		if headers.Get("Cross-Origin-Opener-Policy") != "same-origin" {
			t.Fatalf("%s: Cross-Origin-Opener-Policy = %q", label, headers.Get("Cross-Origin-Opener-Policy"))
		}
		if headers.Get("Cross-Origin-Resource-Policy") != "same-origin" {
			t.Fatalf("%s: Cross-Origin-Resource-Policy = %q", label, headers.Get("Cross-Origin-Resource-Policy"))
		}
		if headers.Get("X-Content-Type-Options") != "nosniff" || headers.Get("X-Frame-Options") != "DENY" {
			t.Fatalf("%s: core security headers missing: %v", label, headers)
		}
	}

	status, body, headers := doReq(t, client, http.MethodGet, base+"/healthz", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	assertHardening("healthz", headers)
	if headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("healthz Cache-Control = %q", headers.Get("Cache-Control"))
	}

	// Static assets keep their own cache policy while still getting the
	// hardening headers, including on 304 responses.
	status, jsBody, headers := rawGet(t, client, base+"/assets/app.js", nil)
	mustStatus(t, status, http.StatusOK, jsBody)
	assertHardening("app.js", headers)
	if headers.Get("Cache-Control") != "no-cache" {
		t.Fatalf("app.js Cache-Control = %q", headers.Get("Cache-Control"))
	}
	status, body, headers = rawGet(t, client, base+"/assets/app.js", map[string]string{"If-None-Match": headers.Get("ETag")})
	if status != http.StatusNotModified || len(body) != 0 {
		t.Fatalf("revalidation status=%d body=%d", status, len(body))
	}
	assertHardening("app.js 304", headers)
	if headers.Get("Cache-Control") != "no-cache" {
		t.Fatalf("app.js 304 Cache-Control = %q", headers.Get("Cache-Control"))
	}
	status, _, headers = rawGet(t, client, base+"/assets/app.js", map[string]string{"If-None-Match": "*"})
	if status != http.StatusNotModified {
		t.Fatalf("If-None-Match * status = %d, want 304", status)
	}

	// Error responses from http.NotFound / http.Error must not be cacheable.
	status, _, headers = rawGet(t, client, base+"/assets/nope.js", nil)
	if status != http.StatusNotFound {
		t.Fatalf("missing asset status = %d", status)
	}
	assertHardening("missing asset", headers)
	if headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("missing asset Cache-Control = %q", headers.Get("Cache-Control"))
	}
	status, _, headers = rawGet(t, client, base+"/agent/vitals-agent-linux-amd64", nil)
	if status != http.StatusNotFound {
		t.Fatalf("agent download without embedded binary status = %d", status)
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("agent download 404 Cache-Control = %q", headers.Get("Cache-Control"))
	}

	// 204 responses to authenticated side-effect calls must be no-store too.
	status, body = login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)
	created := createDevice(t, client, base, "cache-vm")
	status, body, headers = securityReq(t, client, http.MethodDelete, base+"/api/devices/"+created.Device.ID, nil,
		map[string]string{"Origin": base})
	if status != http.StatusNoContent || len(body) != 0 {
		t.Fatalf("delete status=%d body=%d", status, len(body))
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("204 DELETE Cache-Control = %q", headers.Get("Cache-Control"))
	}
	assertHardening("204 delete", headers)
}

func TestWriteJSONEncodeFailureReturnsJSONError(t *testing.T) {
	rec := httptest.NewRecorder()
	// NaN cannot be JSON-encoded; the response must fail loudly instead of
	// returning an empty 2xx body.
	writeJSON(rec, http.StatusOK, map[string]float64{"cpu": math.NaN()})
	resp := rec.Result()
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body: %s", resp.StatusCode, body)
	}
	out := decode[map[string]string](t, body)
	if out["error"] == "" {
		t.Fatalf("expected generic JSON error, got %s", body)
	}
	if resp.Header.Get("Content-Type") != "application/json; charset=utf-8" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("error headers = %v", resp.Header)
	}
	if cl := resp.Header.Get("Content-Length"); cl != strconv.Itoa(len(body)) {
		t.Fatalf("Content-Length = %q, want %d", cl, len(body))
	}
}

func assertCleanDisplayText(t *testing.T, label, got string, max int) {
	t.Helper()
	if !utf8.ValidString(got) {
		t.Fatalf("%s contains invalid UTF-8: %q", label, got)
	}
	for _, r := range got {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			t.Fatalf("%s still contains control/format character %U: %q", label, r, got)
		}
	}
	if n := utf8.RuneCountInString(got); n > max {
		t.Fatalf("%s length = %d runes, want <= %d", label, n, max)
	}
}

func TestAgentMetadataAndProcessNamesSanitized(t *testing.T) {
	_, ts, client, _ := newTestEnv(t)
	base := ts.URL
	status, body := login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)
	created := createDevice(t, client, base, "meta-vm")

	// Enroll with control characters, bidi overrides and zero-width joiners
	// in every free-form metadata field, plus an over-long hostname.
	longHost := "h\u202e" + strings.Repeat("x", 300)
	enrollBody, err := json.Marshal(map[string]string{
		"hostname":      "web\u202e01\tprod\nnode\x00",
		"os":            "Ubuntu\u200b 24.04\u2028LTS",
		"kernel":        "6.8.0\x1b[31m",
		"arch":          "amd\u202e64",
		"agent_version": "0.1.0\u0000\u202e",
	})
	if err != nil {
		t.Fatal(err)
	}
	status, body, _ = securityReq(t, client, http.MethodPost, base+"/api/agent/enroll", enrollBody,
		map[string]string{"Authorization": "Bearer " + created.InstallKey})
	mustStatus(t, status, http.StatusOK, body)
	enrolled := decode[agentConfigResponse](t, body)

	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+created.Device.ID, nil, "")
	mustStatus(t, status, http.StatusOK, body)
	detail := decode[deviceResponse](t, body)
	got := detail.Device
	if got.Hostname != "web01 prod node" {
		t.Fatalf("hostname = %q", got.Hostname)
	}
	if got.OS != "Ubuntu 24.04 LTS" {
		t.Fatalf("os = %q", got.OS)
	}
	if got.Kernel != "6.8.0[31m" {
		t.Fatalf("kernel = %q", got.Kernel)
	}
	if got.Arch != "amd64" {
		t.Fatalf("arch = %q", got.Arch)
	}
	if got.AgentVersion != "0.1.0" {
		t.Fatalf("agent_version = %q", got.AgentVersion)
	}
	for label, v := range map[string]string{"hostname": got.Hostname, "os": got.OS, "kernel": got.Kernel, "arch": got.Arch, "agent_version": got.AgentVersion} {
		assertCleanDisplayText(t, label, v, 128)
	}

	// Process names and the report's agent_version get the same treatment.
	rep := sampleReport(12)
	rep["top_cpu"] = []map[string]any{{"name": "post\u202egres\x00\x1b", "pid": 42, "cpu": 1.5, "mem": 2048}}
	rep["top_mem"] = []map[string]any{{"name": "kworker\u200b/0:1", "pid": 7, "cpu": 0.2, "mem": 1024}}
	rep["agent_version"] = "9.9.9\u202e\u0007"
	status, body, _ = doReq(t, client, http.MethodPost, base+"/api/agent/report", rep, enrolled.DeviceToken)
	mustStatus(t, status, http.StatusOK, body)

	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+created.Device.ID+"?range=1h", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	detail = decode[deviceResponse](t, body)
	if detail.Device.AgentVersion != "9.9.9" {
		t.Fatalf("report agent_version = %q", detail.Device.AgentVersion)
	}
	if detail.Device.Latest == nil || len(detail.Device.Latest.TopCPU) != 1 || len(detail.Device.Latest.TopMem) != 1 {
		t.Fatalf("missing latest process data: %+v", detail.Device.Latest)
	}
	if name := detail.Device.Latest.TopCPU[0].Name; name != "postgres" {
		t.Fatalf("top_cpu process name = %q", name)
	}
	if name := detail.Device.Latest.TopMem[0].Name; name != "kworker/0:1" {
		t.Fatalf("top_mem process name = %q", name)
	}
	assertCleanDisplayText(t, "top_cpu name", detail.Device.Latest.TopCPU[0].Name, 64)
	assertCleanDisplayText(t, "top_mem name", detail.Device.Latest.TopMem[0].Name, 64)

	// Over-long metadata is truncated after cleaning.
	created2 := createDevice(t, client, base, "meta-vm-2")
	truncBody, _ := json.Marshal(map[string]string{"hostname": longHost, "os": strings.Repeat("é", 200)})
	status, body, _ = securityReq(t, client, http.MethodPost, base+"/api/agent/enroll", truncBody,
		map[string]string{"Authorization": "Bearer " + created2.InstallKey})
	mustStatus(t, status, http.StatusOK, body)
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+created2.Device.ID, nil, "")
	mustStatus(t, status, http.StatusOK, body)
	detail = decode[deviceResponse](t, body)
	assertCleanDisplayText(t, "long hostname", detail.Device.Hostname, 128)
	assertCleanDisplayText(t, "long os", detail.Device.OS, 128)
	if want := strings.Repeat("é", 128); detail.Device.OS != want {
		t.Fatalf("long os truncated to %d runes", utf8.RuneCountInString(detail.Device.OS))
	}
}

func TestAgentDownloadHeadersAndChecksum(t *testing.T) {
	srv, ts, client, _ := newTestEnv(t)
	base := ts.URL
	payload := []byte("#!/fake/agent-binary\x00\x01")
	srv.agentFS = fstest.MapFS{
		"vitals-agent-linux-amd64": &fstest.MapFile{Data: payload},
	}

	status, body, headers := rawGet(t, client, base+"/agent/vitals-agent-linux-amd64", nil)
	mustStatus(t, status, http.StatusOK, body)
	if !bytes.Equal(body, payload) {
		t.Fatalf("agent body mismatch: len=%d", len(body))
	}
	if headers.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("agent Content-Type = %q", headers.Get("Content-Type"))
	}
	if headers.Get("Content-Disposition") != `attachment; filename="vitals-agent-linux-amd64"` {
		t.Fatalf("agent Content-Disposition = %q", headers.Get("Content-Disposition"))
	}
	if headers.Get("Cache-Control") != "public, max-age=300" {
		t.Fatalf("agent Cache-Control = %q", headers.Get("Cache-Control"))
	}
	if headers.Get("Content-Length") != strconv.Itoa(len(payload)) {
		t.Fatalf("agent Content-Length = %q", headers.Get("Content-Length"))
	}
	if headers.Get("X-Content-Type-Options") != "nosniff" || headers.Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Fatalf("agent security headers = %v", headers)
	}

	// HEAD returns the same headers with no body.
	req, _ := http.NewRequest(http.MethodHead, base+"/agent/vitals-agent-linux-amd64", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("HEAD agent: %v", err)
	}
	headBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(headBody) != 0 || resp.Header.Get("Content-Length") != strconv.Itoa(len(payload)) {
		t.Fatalf("HEAD agent status=%d body=%d cl=%q", resp.StatusCode, len(headBody), resp.Header.Get("Content-Length"))
	}

	// The checksum manifest matches the served bytes and names that binary.
	sum := sha256.Sum256(payload)
	wantChecksum := hex.EncodeToString(sum[:]) + "  vitals-agent-linux-amd64\n"
	status, body, headers = rawGet(t, client, base+"/agent/vitals-agent-linux-amd64.sha256", nil)
	mustStatus(t, status, http.StatusOK, body)
	if string(body) != wantChecksum {
		t.Fatalf("checksum body = %q, want %q", body, wantChecksum)
	}
	if headers.Get("Content-Type") != "text/plain; charset=utf-8" || headers.Get("Cache-Control") != "public, max-age=300" {
		t.Fatalf("checksum headers = %v", headers)
	}

	// A whitelisted name missing from this build still 404s without caching.
	status, _, headers = rawGet(t, client, base+"/agent/vitals-agent-linux-arm64", nil)
	if status != http.StatusNotFound || headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("missing embedded agent status=%d headers=%v", status, headers)
	}
	// Non-GET/HEAD methods are rejected.
	status, body, _ = securityReq(t, client, http.MethodPost, base+"/agent/vitals-agent-linux-amd64", nil, nil)
	mustStatus(t, status, http.StatusMethodNotAllowed, body)
}

func TestStaticRoutingRejectsBadAgentNamesAndOpenRedirects(t *testing.T) {
	_, ts, client, _ := newTestEnv(t)
	base := ts.URL

	// Only the three known agent binary names (optionally with .sha256) are
	// considered; everything else 404s without touching the filesystem.
	for _, p := range []string{
		"/agent/unknown",
		"/agent/vitals-agent-linux-amd64.sha256.sha256",
		"/agent/vitals-agent-linux-amd64%0d%0aX-Injected:%201",
		"/agent/VITALS-AGENT-LINUX-AMD64",
		"/agent/..%2fvitals-agent-linux-amd64",
		"/agent/vitals-agent-darwin-amd64",
	} {
		status, body, headers := rawGet(t, client, base+p, nil)
		if status != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404; body: %s", p, status, body)
		}
		if headers.Get("X-Injected") != "" {
			t.Fatalf("GET %s leaked an injected header", p)
		}
	}

	// ServeMux path cleaning must not turn a scheme-relative path into an
	// off-site redirect.
	noFollow := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	// Embedded assets are only reachable under their exact names.
	for _, p := range []string{"/assets/install.sh", "/assets/index.html", "/assets/%2e%2e/install.sh"} {
		resp, err := noFollow.Get(base + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatalf("GET %s should not serve an embedded file", p)
		}
	}
	// A traversal path is canonicalised to the public install script, not
	// served through the assets route.
	req, _ := http.NewRequest(http.MethodGet, base+"/assets/../install.sh", nil)
	resp, err := noFollow.Do(req)
	if err != nil {
		t.Fatalf("GET /assets/../install.sh: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("GET /assets/../install.sh should be canonicalised, got 200")
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.Header.Get("Location") != "/install.sh" {
		t.Fatalf("traversal redirect Location = %q, want /install.sh", resp.Header.Get("Location"))
	}

	resp, err = noFollow.Get(base + "//evil.example/path")
	if err != nil {
		t.Fatalf("GET //evil.example: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := resp.Header.Get("Location")
		if loc != "/evil.example/path" {
			t.Fatalf("redirect Location = %q, want same-host relative path", loc)
		}
	}
}
