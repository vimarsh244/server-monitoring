package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseEndpoint(t *testing.T) {
	cases := []struct {
		raw        string
		scheme     string
		host       string
		port       string
		addr       string
		hostHeader string
		basePath   string
	}{
		{"http://example.com", "http", "example.com", "80", "example.com:80", "example.com", ""},
		{"https://example.com/", "https", "example.com", "443", "example.com:443", "example.com", ""},
		{"HTTPS://Monitor.Example.com:8443/vitals/", "https", "Monitor.Example.com", "8443", "Monitor.Example.com:8443", "Monitor.Example.com:8443", "/vitals"},
		{"http://127.0.0.1:8080", "http", "127.0.0.1", "8080", "127.0.0.1:8080", "127.0.0.1:8080", ""},
		{"http://[::1]", "http", "::1", "80", "[::1]:80", "[::1]", ""},
		{"https://[2001:db8::1]:9443/base", "https", "2001:db8::1", "9443", "[2001:db8::1]:9443", "[2001:db8::1]:9443", "/base"},
		{"https://example.com:443", "https", "example.com", "443", "example.com:443", "example.com", ""},
	}
	for _, tc := range cases {
		ep, _, err := parseEndpoint(tc.raw, false)
		if err != nil {
			t.Fatalf("parseEndpoint(%q): %v", tc.raw, err)
		}
		if ep.scheme != tc.scheme || ep.host != tc.host || ep.port != tc.port || ep.addr != tc.addr || ep.hostHeader != tc.hostHeader || ep.basePath != tc.basePath {
			t.Fatalf("parseEndpoint(%q) = %+v", tc.raw, ep)
		}
	}

	bad := []string{
		"",
		"example.com",
		"ftp://example.com",
		"http://",
		"http:///path",
		"http://user:pass@example.com",
		"http://example.com?x=1",
		"http://example.com/#frag",
		"http://example.com/a?b",
		"http://exa mple.com",
		"http://example.com/\x01",
		"http://exämple.com",
		"http://example.com:0",
		"http://example.com:65536",
		"http://example.com:abc",
		"http://example.com:",
		"http://::1",
		"http://[::1",
		"http://[not-ip]",
		"http://example.com:80:80",
	}
	for _, raw := range bad {
		if _, _, err := parseEndpoint(raw, false); err == nil {
			t.Fatalf("parseEndpoint(%q) should fail", raw)
		}
	}
	// Proxy URLs allow userinfo, which is returned separately.
	ep, userinfo, err := parseEndpoint("http://user:p%40ss@proxy.example.com:3128", true)
	if err != nil || ep.host != "proxy.example.com" || ep.port != "3128" || userinfo != "user:p%40ss" {
		t.Fatalf("proxy parse: ep=%+v userinfo=%q err=%v", ep, userinfo, err)
	}
}

func TestClientPlainHTTPRequestAndResponse(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotCT, gotAccept, gotUA, gotHost string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		gotAccept = r.Header.Get("Accept")
		gotUA = r.Header.Get("User-Agent")
		gotHost = r.Host
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"device_id":"dev-1","device_token":"tok-1","name":"web-1","interval_seconds":30,"offline_after_seconds":180,"config_version":4,"server_time":123}`)
	}))
	defer srv.Close()

	client, err := newAPIClient(srv.URL+"/prefix", "enroll-key", "9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := client.report(context.Background(), "device-token", reportPayload{
		CPU: 1.5, Mem: 2.5, Disk: 3.5, TopCPU: []Process{{Name: "init", PID: 1}}, TopMem: []Process{}, ReportedInterval: 30, AgentVersion: "9.9.9",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.OK || cfg.DeviceID != "dev-1" || cfg.DeviceToken != "tok-1" || cfg.IntervalSeconds != 30 || cfg.ConfigVersion != 4 || cfg.ServerTime != 123 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if gotMethod != "POST" || gotPath != "/prefix/api/agent/report" {
		t.Fatalf("method=%q path=%q", gotMethod, gotPath)
	}
	if gotAuth != "Bearer device-token" || gotCT != "application/json" || gotAccept != "application/json" || gotUA != "vitals-agent/9.9.9" {
		t.Fatalf("headers: auth=%q ct=%q accept=%q ua=%q", gotAuth, gotCT, gotAccept, gotUA)
	}
	if gotHost != strings.TrimPrefix(srv.URL, "http://") {
		t.Fatalf("Host header = %q, server URL %q", gotHost, srv.URL)
	}
	var sent map[string]any
	if err := json.Unmarshal(gotBody, &sent); err != nil {
		t.Fatalf("request body invalid JSON: %v", err)
	}
	if sent["cpu"] != 1.5 || sent["reported_interval"] != float64(30) || sent["agent_version"] != "9.9.9" {
		t.Fatalf("unexpected request body: %s", gotBody)
	}
}

func TestClientErrorResponses(t *testing.T) {
	mode := "json401"
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "json401":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"Invalid device token"}`)
		case "text500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, body)
		case "badjson":
			_, _ = io.WriteString(w, `{not json`)
		}
	}))
	defer srv.Close()
	client, err := newAPIClient(srv.URL, "key", "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.report(context.Background(), "tok", reportPayload{})
	var ae *apiError
	if !errors.As(err, &ae) || ae.Status != 401 || ae.Message != "Invalid device token" {
		t.Fatalf("expected 401 apiError, got %v (%+v)", err, ae)
	}
	if !isAuthRefusal(err) {
		t.Fatal("401 should be an auth refusal")
	}
	if (&apiError{Status: 500}).Error() != "hub returned HTTP 500" {
		t.Fatal("unexpected fallback error message")
	}

	mode = "text500"
	body = strings.Repeat("x", 500)
	_, err = client.enroll(context.Background(), enrollRequest{Name: "vm"})
	ae = nil
	if !errors.As(err, &ae) || ae.Status != 500 || len(ae.Message) != 200 {
		t.Fatalf("expected truncated 500 apiError, got %v", err)
	}

	mode = "badjson"
	if _, err := client.enroll(context.Background(), enrollRequest{Name: "vm"}); err == nil || !strings.Contains(err.Error(), "decode hub response") {
		t.Fatalf("expected decode error, got %v", err)
	}
}

type rawServer struct {
	ln   net.Listener
	addr string
	wg   sync.WaitGroup
}

func startRawServer(t *testing.T, handler func(net.Conn)) *rawServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rs := &rawServer{ln: ln, addr: ln.Addr().String()}
	rs.wg.Add(1)
	go func() {
		defer rs.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			rs.wg.Add(1)
			go func() {
				defer rs.wg.Done()
				defer conn.Close()
				handler(conn)
			}()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		rs.wg.Wait()
	})
	return rs
}

func readRawRequest(conn net.Conn) (string, error) {
	br := bufio.NewReader(conn)
	var head strings.Builder
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return "", err
		}
		head.WriteString(line)
		if line == "\r\n" {
			break
		}
	}
	// Drain the body so the client never blocks on write.
	for _, line := range strings.Split(head.String(), "\r\n") {
		if strings.HasPrefix(strings.ToLower(line), "content-length: ") {
			var n int
			_, _ = fmt.Sscanf(strings.TrimSpace(line[len("content-length: "):]), "%d", &n)
			if n > 0 {
				if _, err := io.CopyN(io.Discard, br, int64(n)); err != nil {
					return "", err
				}
			}
		}
	}
	return head.String(), nil
}

func rawClient(t *testing.T, addr string) *apiClient {
	t.Helper()
	client, err := newAPIClient("http://"+addr, "key", "1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func rawExchange(t *testing.T, response string) (int, []byte, error) {
	t.Helper()
	rs := startRawServer(t, func(conn net.Conn) {
		if _, err := readRawRequest(conn); err != nil {
			return
		}
		_, _ = io.WriteString(conn, response)
	})
	return rawClient(t, rs.addr).roundTrip(context.Background(), "POST", "/x", "tok", []byte(`{}`))
}

func TestClientResponseFraming(t *testing.T) {
	status, body, err := rawExchange(t, "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello")
	if err != nil || status != 200 || string(body) != "hello" {
		t.Fatalf("content-length: status=%d body=%q err=%v", status, body, err)
	}

	status, body, err = rawExchange(t, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5;ext=1\r\nhello\r\n6\r\n world\r\n0\r\nX-Trailer: yes\r\n\r\n")
	if err != nil || status != 200 || string(body) != "hello world" {
		t.Fatalf("chunked: status=%d body=%q err=%v", status, body, err)
	}

	status, body, err = rawExchange(t, "HTTP/1.1 200 OK\r\n\r\nclose-delimited")
	if err != nil || status != 200 || string(body) != "close-delimited" {
		t.Fatalf("close-delimited: status=%d body=%q err=%v", status, body, err)
	}

	status, body, err = rawExchange(t, "HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
	if err != nil || status != 200 || string(body) != "ok" {
		t.Fatalf("informational: status=%d body=%q err=%v", status, body, err)
	}

	status, body, err = rawExchange(t, "HTTP/1.1 204 No Content\r\nContent-Length: 0\r\n\r\n")
	if err != nil || status != 204 || len(body) != 0 {
		t.Fatalf("204: status=%d body=%q err=%v", status, body, err)
	}

	// Truncated body must be an error.
	if _, _, err := rawExchange(t, "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nabc"); err == nil {
		t.Fatal("truncated content-length body should error")
	}

	// Malformed/unsafe responses must be rejected.
	badResponses := []string{
		"garbage\r\n\r\n",
		"HTTP/2.0 200 OK\r\nContent-Length: 0\r\n\r\n",
		"HTTP/1.1 20 OK\r\n\r\n",
		"HTTP/1.1 200 OK\r\nContent-Length: nope\r\n\r\n",
		"HTTP/1.1 200 OK\r\nContent-Length: 2\r\nContent-Length: 3\r\n\r\nabc",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nContent-Length: 2\r\n\r\n0\r\n\r\n",
		"HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nContent-Length: 2\r\n\r\nab",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: gzip\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nzz\r\nhello\r\n0\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhelloXX0\r\n\r\n",
		"HTTP/1.1 101 Switching Protocols\r\n\r\n",
		"HTTP/1.1 200 OK\r\nBadHeader\r\n\r\n",
	}
	for _, resp := range badResponses {
		if _, _, err := rawExchange(t, resp); err == nil {
			t.Fatalf("response should fail: %q", resp)
		}
	}
}

func TestClientLongHeaderLine(t *testing.T) {
	// A single header line longer than the bufio reader buffer exercises the
	// continuation path in readLineLimited.
	long := strings.Repeat("a", 5000)
	status, body, err := rawExchange(t, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nX-Long: "+long+"\r\n\r\nok")
	if err != nil || status != 200 || string(body) != "ok" {
		t.Fatalf("long header line: status=%d body=%q err=%v", status, body, err)
	}
	// A line beyond the per-line cap is still rejected.
	tooLong := strings.Repeat("a", maxHeaderLine+10)
	if _, _, err := rawExchange(t, "HTTP/1.1 200 OK\r\nX-Long: "+tooLong+"\r\nContent-Length: 0\r\n\r\n"); err == nil {
		t.Fatal("overlong header line should be rejected")
	}
}

func TestClientProxyEnvReadOnce(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"device_id":"d","device_token":"t","name":"n","interval_seconds":30,"config_version":1}`)
	}))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	t.Setenv("http_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("REQUEST_METHOD", "")

	client, err := newAPIClient("http://hub.invalid:8080", "key", "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.proxyEnv(); err != nil {
		t.Fatal(err)
	}
	// Proxy environment is captured once per client; later environment changes
	// (which a daemon never makes) must not re-parse or break the connection.
	t.Setenv("HTTP_PROXY", "socks5://127.0.0.1:1")
	if _, err := client.enroll(context.Background(), enrollRequest{Name: "vm"}); err != nil {
		t.Fatalf("cached proxy config should be reused: %v", err)
	}
}

func TestClientResponseSizeCaps(t *testing.T) {
	// Content-Length larger than the cap is truncated at maxResponseBytes,
	// matching io.LimitReader in the old implementation.
	big := bytes.Repeat([]byte("a"), maxResponseBytes)
	rs := startRawServer(t, func(conn net.Conn) {
		if _, err := readRawRequest(conn); err != nil {
			return
		}
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n", maxResponseBytes*2)
		_, _ = conn.Write(big)
	})
	_, body, err := rawClient(t, rs.addr).roundTrip(context.Background(), "POST", "/x", "tok", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(body) != maxResponseBytes {
		t.Fatalf("content-length cap: got %d bytes, want %d", len(body), maxResponseBytes)
	}

	rs2 := startRawServer(t, func(conn net.Conn) {
		if _, err := readRawRequest(conn); err != nil {
			return
		}
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n", maxResponseBytes*2)
		_, _ = conn.Write(big)
	})
	_, body, err = rawClient(t, rs2.addr).roundTrip(context.Background(), "POST", "/x", "tok", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(body) != maxResponseBytes {
		t.Fatalf("chunked cap: got %d bytes, want %d", len(body), maxResponseBytes)
	}

	// Header cap.
	rs3 := startRawServer(t, func(conn net.Conn) {
		if _, err := readRawRequest(conn); err != nil {
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n")
		line := "X-Pad: " + strings.Repeat("a", 1000) + "\r\n"
		for i := 0; i < 80; i++ {
			if _, err := io.WriteString(conn, line); err != nil {
				return
			}
		}
	})
	if _, _, err := rawClient(t, rs3.addr).roundTrip(context.Background(), "POST", "/x", "tok", []byte(`{}`)); err == nil {
		t.Fatal("oversized headers should error")
	}
}

func TestClientTimeoutAndCancel(t *testing.T) {
	rs := startRawServer(t, func(conn net.Conn) {
		if _, err := readRawRequest(conn); err != nil {
			return
		}
		// Stall until the client times out and closes the connection.
		_, _ = conn.Read(make([]byte, 1))
	})
	client := rawClient(t, rs.addr)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := client.roundTrip(ctx, "POST", "/x", "tok", []byte(`{}`))
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("timeout took too long: %v", elapsed)
	}

	// A cancelled parent context must abort quickly too, including while dialing.
	ctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	start = time.Now()
	if _, err := client.enroll(ctx2, enrollRequest{Name: "vm"}); err == nil {
		t.Fatal("expected error for cancelled context")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("cancel took too long: %v", elapsed)
	}
}

func TestClientRejectsHeaderInjection(t *testing.T) {
	client := rawClient(t, "127.0.0.1:1")
	if _, err := client.report(context.Background(), "tok\r\nX-Injected: yes", reportPayload{}); err == nil {
		t.Fatal("token with CRLF should be rejected")
	}
	client.version = "1.0\r\nX-Injected: yes"
	if _, _, err := client.roundTrip(context.Background(), "POST", "/x", "tok", nil); err == nil {
		t.Fatal("version with CRLF should be rejected")
	}
	if _, _, err := client.roundTrip(context.Background(), "PO ST", "/x", "tok", nil); err == nil {
		t.Fatal("method with space should be rejected")
	}
}

type testPKI struct {
	pool *x509.CertPool
	cert tls.Certificate
}

func newTestPKI(t *testing.T, dnsNames []string, ips []net.IP) testPKI {
	t.Helper()
	caPub, caPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "vitals test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(nil, caTmpl, caTmpl, caPub, caPriv)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafPub, leafPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "vitals test hub"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     dnsNames,
		IPAddresses:  ips,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(nil, leafTmpl, caCert, leafPub, caPriv)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return testPKI{
		pool: pool,
		cert: tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafPriv},
	}
}

func startTLSServer(t *testing.T, pki testPKI, handler http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pki.cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func TestClientTLSVerificationAndSNI(t *testing.T) {
	pki := newTestPKI(t, []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")})
	var gotSNI, gotProto string
	var mu sync.Mutex
	srv := startTLSServer(t, pki, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotSNI = r.TLS.ServerName
		gotProto = r.Proto
		mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true,"device_id":"d","device_token":"t","name":"n","interval_seconds":30,"config_version":1}`)
	}))
	addr := srv.Listener.Addr().String()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Default client (system roots) must reject the private test CA.
	defaultClient, err := newAPIClient("https://localhost:"+port, "key", "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := defaultClient.enroll(context.Background(), enrollRequest{Name: "vm"}); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("expected certificate verification failure, got %v", err)
	}

	// 2. Trusting the CA, dialing by DNS name succeeds and sends SNI.
	client, err := newAPIClient("https://localhost:"+port, "key", "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	client.rootCAs = pki.pool
	if _, err := client.enroll(context.Background(), enrollRequest{Name: "vm"}); err != nil {
		t.Fatalf("trusted TLS request failed: %v", err)
	}
	mu.Lock()
	if gotSNI != "localhost" || gotProto != "HTTP/1.1" {
		t.Fatalf("server saw SNI=%q proto=%q", gotSNI, gotProto)
	}
	mu.Unlock()

	// 3. Hostname verification still applies when the CA is trusted.
	wrongPKI := newTestPKI(t, []string{"other.example.com"}, nil)
	wrongSrv := startTLSServer(t, wrongPKI, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler must not be reached when hostname verification fails")
	}))
	wrongClient, err := newAPIClient("https://"+wrongSrv.Listener.Addr().String(), "key", "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	wrongClient.rootCAs = wrongPKI.pool
	if _, err := wrongClient.enroll(context.Background(), enrollRequest{Name: "vm"}); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("expected hostname verification failure, got %v", err)
	}

	// 4. Old TLS versions are refused (client requires TLS >= 1.2).
	oldPKI := newTestPKI(t, []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")})
	oldSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	oldSrv.TLS = &tls.Config{Certificates: []tls.Certificate{oldPKI.cert}, MaxVersion: tls.VersionTLS11}
	oldSrv.StartTLS()
	defer oldSrv.Close()
	_, oldPort, _ := net.SplitHostPort(oldSrv.Listener.Addr().String())
	oldClient, err := newAPIClient("https://localhost:"+oldPort, "key", "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	oldClient.rootCAs = oldPKI.pool
	if _, err := oldClient.enroll(context.Background(), enrollRequest{Name: "vm"}); err == nil {
		t.Fatal("TLS 1.1 server should be rejected")
	}
}

func TestProxyForTarget(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy-http.example.com:8080")
	t.Setenv("HTTPS_PROXY", "http://proxy-https.example.com:8443")
	t.Setenv("NO_PROXY", "direct.example.com, .suffix.example.com, *.wild.example.com, port.example.com:9090, 10.0.0.1, 10.2.0.0/16, 2001:db8::1, 2001:db9::/32")
	t.Setenv("http_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("no_proxy", "")
	t.Setenv("REQUEST_METHOD", "")

	pe, err := loadProxyEnv()
	if err != nil {
		t.Fatal(err)
	}
	check := func(scheme, host, port string, wantProxy string) {
		t.Helper()
		p, err := pe.forTarget(scheme, host, port)
		if err != nil {
			t.Fatalf("forTarget(%s %s:%s): %v", scheme, host, port, err)
		}
		got := ""
		if p != nil {
			got = p.ep.host
		}
		if got != wantProxy {
			t.Fatalf("forTarget(%s %s:%s) proxy = %q, want %q", scheme, host, port, got, wantProxy)
		}
	}
	check("http", "example.com", "80", "proxy-http.example.com")
	check("https", "example.com", "443", "proxy-https.example.com")
	check("http", "localhost", "80", "")
	check("http", "127.0.0.1", "80", "")
	check("https", "::1", "443", "")
	check("https", "direct.example.com", "443", "")
	check("https", "sub.direct.example.com", "443", "")
	check("https", "baddirect.example.com", "443", "proxy-https.example.com")
	check("https", "a.suffix.example.com", "443", "")
	check("https", "suffix.example.com", "443", "proxy-https.example.com")
	check("https", "a.wild.example.com", "443", "")
	check("https", "wild.example.com", "443", "proxy-https.example.com")
	check("https", "port.example.com", "9090", "")
	check("https", "port.example.com", "443", "proxy-https.example.com")
	check("https", "10.0.0.1", "443", "")
	check("https", "10.0.0.2", "443", "proxy-https.example.com")
	check("https", "10.2.3.4", "443", "")
	check("https", "2001:db8::1", "443", "")
	check("https", "2001:db9::5", "443", "")

	t.Setenv("NO_PROXY", "*")
	pe, _ = loadProxyEnv()
	check("https", "example.com", "443", "")

	// CGI environments must not honour HTTP_PROXY (httpoxy defence).
	t.Setenv("NO_PROXY", "")
	t.Setenv("REQUEST_METHOD", "GET")
	pe, _ = loadProxyEnv()
	if _, err := pe.forTarget("http", "example.com", "80"); err == nil {
		t.Fatal("expected CGI HTTP_PROXY refusal")
	}
	p, err := pe.forTarget("https", "example.com", "443")
	if err != nil || p == nil || p.ep.host != "proxy-https.example.com" {
		t.Fatalf("HTTPS_PROXY should still work in CGI env: p=%+v err=%v", p, err)
	}

	for _, env := range []string{"HTTP_PROXY", "HTTPS_PROXY"} {
		t.Setenv(env, "socks5://127.0.0.1:1080")
		if _, err := loadProxyEnv(); err == nil {
			t.Fatalf("unsupported proxy scheme in %s should error", env)
		}
		t.Setenv(env, "")
	}
	if p, err := parseProxy("proxy.local:3128"); err != nil || p.ep.host != "proxy.local" || p.ep.port != "3128" {
		t.Fatalf("proxy without scheme: %+v err=%v", p, err)
	}
	if p, err := parseProxy("http://user:p%40ss@proxy.local:3128"); err != nil || p.auth != "Basic dXNlcjpwQHNz" {
		t.Fatalf("proxy auth: %+v err=%v", p, err)
	}
}

func TestClientHTTPProxy(t *testing.T) {
	var gotTarget, gotAuth, gotMethod string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTarget = r.URL.String()
		gotAuth = r.Header.Get("Proxy-Authorization")
		gotMethod = r.Method
		_, _ = io.WriteString(w, `{"ok":true,"device_id":"d","device_token":"t","name":"n","interval_seconds":30,"config_version":1}`)
	}))
	defer proxy.Close()
	proxyURL := strings.Replace(proxy.URL, "http://", "http://user:p%40ss@", 1)
	t.Setenv("HTTP_PROXY", proxyURL)
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	t.Setenv("http_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("REQUEST_METHOD", "")

	client, err := newAPIClient("http://hub.invalid:8080", "key", "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.enroll(context.Background(), enrollRequest{Name: "vm"}); err != nil {
		t.Fatalf("proxied HTTP request failed: %v", err)
	}
	if gotTarget != "http://hub.invalid:8080/api/agent/enroll" || gotMethod != "POST" {
		t.Fatalf("proxy saw target=%q method=%q", gotTarget, gotMethod)
	}
	if gotAuth != "Basic dXNlcjpwQHNz" {
		t.Fatalf("proxy auth header = %q", gotAuth)
	}
}

func TestClientHTTPSProxyConnect(t *testing.T) {
	pki := newTestPKI(t, []string{"hub.test"}, nil)
	var gotAuth, gotPath, gotSNI string
	var mu sync.Mutex
	target := startTLSServer(t, pki, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotSNI = r.TLS.ServerName
		mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true,"device_id":"d","device_token":"t","name":"n","interval_seconds":30,"config_version":1}`)
	}))
	targetAddr := target.Listener.Addr().String()

	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxyLn.Close()
	var connectLine, connectAuth string
	var connectMu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := proxyLn.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				br := bufio.NewReader(conn)
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				auth := ""
				for {
					h, err := br.ReadString('\n')
					if err != nil {
						return
					}
					if h == "\r\n" {
						break
					}
					if strings.HasPrefix(strings.ToLower(h), "proxy-authorization: ") {
						auth = strings.TrimSpace(h[len("proxy-authorization: "):])
					}
				}
				connectMu.Lock()
				connectLine = strings.TrimSpace(line)
				connectAuth = auth
				connectMu.Unlock()
				upstream, err := net.Dial("tcp", targetAddr)
				if err != nil {
					return
				}
				defer upstream.Close()
				if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
					return
				}
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(upstream, br); done <- struct{}{} }()
				go func() { _, _ = io.Copy(conn, upstream); done <- struct{}{} }()
				<-done
			}()
		}
	}()
	t.Cleanup(func() {
		proxyLn.Close()
		wg.Wait()
	})

	t.Setenv("HTTPS_PROXY", "http://user:secret@"+proxyLn.Addr().String())
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("http_proxy", "")
	t.Setenv("REQUEST_METHOD", "")

	client, err := newAPIClient("https://hub.test", "key", "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	client.rootCAs = pki.pool
	if _, err := client.report(context.Background(), "device-tok", reportPayload{CPU: 1}); err != nil {
		t.Fatalf("proxied HTTPS request failed: %v", err)
	}
	connectMu.Lock()
	if connectLine != "CONNECT hub.test:443 HTTP/1.1" || connectAuth != "Basic dXNlcjpzZWNyZXQ=" {
		t.Fatalf("proxy saw CONNECT %q auth %q", connectLine, connectAuth)
	}
	connectMu.Unlock()
	mu.Lock()
	if gotPath != "/api/agent/report" || gotAuth != "Bearer device-tok" || gotSNI != "hub.test" {
		t.Fatalf("target saw path=%q auth=%q sni=%q", gotPath, gotAuth, gotSNI)
	}
	mu.Unlock()
}

func TestClientProxyRefusal(t *testing.T) {
	// A proxy that refuses CONNECT must surface an error.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				br := bufio.NewReader(conn)
				for {
					line, err := br.ReadString('\n')
					if err != nil || line == "\r\n" {
						break
					}
				}
				_, _ = io.WriteString(conn, "HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\n\r\n")
			}()
		}
	}()
	t.Setenv("HTTPS_PROXY", "http://"+ln.Addr().String())
	t.Setenv("NO_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("no_proxy", "")
	t.Setenv("REQUEST_METHOD", "")

	client, err := newAPIClient("https://hub.test", "key", "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.enroll(context.Background(), enrollRequest{Name: "vm"}); err == nil || !strings.Contains(err.Error(), "407") {
		t.Fatalf("expected CONNECT 407 error, got %v", err)
	}
}

func TestClientRejectsOversizedChunkedTrailers(t *testing.T) {
	// A zero chunk followed by an endless stream of trailers must be rejected
	// by the trailer cap instead of reading until the request deadline.
	resp := "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n" +
		strings.Repeat("X-Pad: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\r\n", 300)
	if _, _, err := rawExchange(t, resp); err == nil || !strings.Contains(err.Error(), "trailers too large") {
		t.Fatalf("oversized trailers should error, got %v", err)
	}
}

func TestClientCancelDuringProxyConnect(t *testing.T) {
	// A proxy that accepts the CONNECT but never answers must not delay
	// context cancellation until the 15s request deadline.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	connCh := make(chan net.Conn, 1)
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		connCh <- conn
		br := bufio.NewReader(conn)
		for {
			line, err := br.ReadString('\n')
			if err != nil || line == "\r\n" {
				break
			}
		}
		// Stall until the client closes the connection.
		_, _ = io.Copy(io.Discard, br)
		conn.Close()
	}()
	t.Cleanup(func() {
		ln.Close()
		select {
		case conn := <-connCh:
			conn.Close()
		default:
		}
		<-done
	})

	t.Setenv("HTTPS_PROXY", "http://"+ln.Addr().String())
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("http_proxy", "")
	t.Setenv("REQUEST_METHOD", "")

	client, err := newAPIClient("https://hub.test", "key", "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	if _, err := client.enroll(ctx, enrollRequest{Name: "vm"}); err == nil {
		t.Fatal("expected error from stalled proxy CONNECT")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("cancellation during CONNECT took too long: %v", elapsed)
	}
}

func BenchmarkParseEndpoint(b *testing.B) {
	for i := 0; i < b.N; i++ {
		if _, _, err := parseEndpoint("https://monitor.example.com:8443/vitals/", false); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkClientReport(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, `{"ok":true,"interval_seconds":30,"config_version":1}`)
	}))
	defer srv.Close()
	client, err := newAPIClient(srv.URL, "key", "0.1.0")
	if err != nil {
		b.Fatal(err)
	}
	payload := reportPayload{
		CPU: 12.5, Mem: 47.25, Disk: 63.1, MemUsed: 123456789, MemTotal: 987654321,
		DiskUsed: 1111111111, DiskTotal: 2222222222, Load1: 1.23, Uptime: 86400, Cores: 8,
		TopCPU:           []Process{{Name: "systemd", PID: 1, CPU: 0.5, Mem: 4096}, {Name: "postgres", PID: 42, CPU: 2.5, Mem: 8192}},
		TopMem:           []Process{{Name: "postgres", PID: 42, CPU: 2.5, Mem: 8192}, {Name: "systemd", PID: 1, CPU: 0.5, Mem: 4096}},
		ReportedInterval: 30, AgentVersion: "0.1.0",
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := client.report(ctx, "tok", payload); err != nil {
			b.Fatal(err)
		}
	}
}
