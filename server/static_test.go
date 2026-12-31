package main

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func rawGet(t *testing.T, client *http.Client, url string, headers map[string]string) (int, []byte, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, body, resp.Header
}

func TestStaticAssetsPreloadETagAndCaching(t *testing.T) {
	_, ts, client, _ := newTestEnv(t)
	base := ts.URL

	// app.js is served from memory with an ETag, Content-Length and no-cache.
	status, jsBody, headers := rawGet(t, client, base+"/assets/app.js", nil)
	mustStatus(t, status, http.StatusOK, jsBody)
	if !strings.Contains(string(jsBody), "use strict") {
		t.Fatalf("app.js body looks wrong (len=%d)", len(jsBody))
	}
	if ct := headers.Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
		t.Fatalf("app.js Content-Type = %q", ct)
	}
	if cc := headers.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("app.js Cache-Control = %q", cc)
	}
	etag := headers.Get("ETag")
	if etag == "" || !strings.HasPrefix(etag, `"`) {
		t.Fatalf("app.js ETag = %q", etag)
	}
	if cl := headers.Get("Content-Length"); cl != strconv.Itoa(len(jsBody)) {
		t.Fatalf("app.js Content-Length = %q, want %d", cl, len(jsBody))
	}
	if headers.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("security headers missing on static asset: %v", headers)
	}

	// Revalidation with the matching ETag returns an empty 304.
	status, body, headers304 := rawGet(t, client, base+"/assets/app.js", map[string]string{"If-None-Match": etag})
	if status != http.StatusNotModified {
		t.Fatalf("If-None-Match status = %d, want 304", status)
	}
	if len(body) != 0 {
		t.Fatalf("304 response should have no body, got %d bytes", len(body))
	}
	if headers304.Get("ETag") != etag || headers304.Get("Cache-Control") != "no-cache" {
		t.Fatalf("304 headers missing cache validators: %v", headers304)
	}
	if headers304.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("security headers missing on 304: %v", headers304)
	}

	// Weak validators and comma-separated lists are accepted; a mismatch is not.
	status, _, _ = rawGet(t, client, base+"/assets/app.js", map[string]string{"If-None-Match": `"other", W/` + etag})
	if status != http.StatusNotModified {
		t.Fatalf("weak ETag list status = %d, want 304", status)
	}
	status, jsBody2, _ := rawGet(t, client, base+"/assets/app.js", map[string]string{"If-None-Match": `"stale"`})
	if status != http.StatusOK || len(jsBody2) != len(jsBody) {
		t.Fatalf("stale If-None-Match status = %d len=%d", status, len(jsBody2))
	}

	// HEAD returns headers and no body.
	req, _ := http.NewRequest(http.MethodHead, base+"/assets/app.js", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("HEAD app.js: %v", err)
	}
	headBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(headBody) != 0 {
		t.Fatalf("HEAD app.js status=%d body=%d", resp.StatusCode, len(headBody))
	}
	if cl := resp.Header.Get("Content-Length"); cl != strconv.Itoa(len(jsBody)) {
		t.Fatalf("HEAD app.js Content-Length = %q, want %d", cl, len(jsBody))
	}

	// SPA routes and the root serve index.html with a stable ETag.
	status, rootBody, rootHeaders := rawGet(t, client, base+"/", nil)
	mustStatus(t, status, http.StatusOK, rootBody)
	if !strings.Contains(string(rootBody), "<div id=\"app\"") && !strings.Contains(string(rootBody), "app.js") {
		t.Fatalf("index body unexpected: %.120s", rootBody)
	}
	status, routeBody, routeHeaders := rawGet(t, client, base+"/devices/abc", nil)
	mustStatus(t, status, http.StatusOK, routeBody)
	if string(routeBody) != string(rootBody) || routeHeaders.Get("ETag") != rootHeaders.Get("ETag") {
		t.Fatalf("SPA fallback should return the same index.html")
	}
	if rootHeaders.Get("Cache-Control") != "no-cache" || rootHeaders.Get("ETag") == "" {
		t.Fatalf("index cache headers = %v", rootHeaders)
	}

	// Fonts keep the long-lived public cache policy.
	status, fontBody, fontHeaders := rawGet(t, client, base+"/assets/fonts/ibm-plex-sans-var.woff2", nil)
	mustStatus(t, status, http.StatusOK, fontBody)
	if fontHeaders.Get("Cache-Control") != "public, max-age=86400" || fontHeaders.Get("Content-Type") != "font/woff2" {
		t.Fatalf("font headers = %v", fontHeaders)
	}

	// favicon and install script keep their content types.
	status, favBody, favHeaders := rawGet(t, client, base+"/favicon.svg", nil)
	mustStatus(t, status, http.StatusOK, favBody)
	if favHeaders.Get("Content-Type") != "image/svg+xml" {
		t.Fatalf("favicon Content-Type = %q", favHeaders.Get("Content-Type"))
	}
	status, installBody, installHeaders := rawGet(t, client, base+"/install.sh", nil)
	mustStatus(t, status, http.StatusOK, installBody)
	if installHeaders.Get("Content-Type") != "text/x-shellscript; charset=utf-8" || installHeaders.Get("Cache-Control") != "no-cache" {
		t.Fatalf("install.sh headers = %v", installHeaders)
	}
	status, _, _ = rawGet(t, client, base+"/install.sh", map[string]string{"If-None-Match": installHeaders.Get("ETag")})
	if status != http.StatusNotModified {
		t.Fatalf("install.sh revalidation status = %d, want 304", status)
	}

	// Missing embedded file still 404s.
	status, _, _ = rawGet(t, client, base+"/assets/nope.js", nil)
	if status != http.StatusNotFound {
		t.Fatalf("missing asset status = %d, want 404", status)
	}
}

func TestJSONResponsesIncludeContentLength(t *testing.T) {
	_, ts, client, _ := newTestEnv(t)
	status, body, headers := doReq(t, client, http.MethodGet, ts.URL+"/healthz", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	if headers.Get("Content-Length") != strconv.Itoa(len(body)) {
		t.Fatalf("healthz Content-Length = %q, want %d", headers.Get("Content-Length"), len(body))
	}
	if headers.Get("Content-Type") != "application/json; charset=utf-8" || headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("healthz headers = %v", headers)
	}
}
