package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// This file implements the small HTTP/1.1 client the agent uses. The agent
// only ever sends two JSON POSTs to the hub, so pulling in net/http (HTTP/2,
// h2c, cookie jars, redirects, proxies, MIME parsing, gzip...) costs ~270 KB
// for no benefit. The subset implemented here keeps the important security
// properties: system root CAs and hostname verification for HTTPS, SNI,
// TLS >= 1.2, strict header/status/body parsing with size caps, hard
// deadlines and context cancellation, and HTTP(S)_PROXY / NO_PROXY support.

const (
	maxResponseBytes = 128 << 10
	maxHeaderBytes   = 64 << 10
	maxHeaderLine    = 16 << 10
	maxTrailerBytes  = 8 << 10
	clientTimeout    = 15 * time.Second
)

// hubEndpoint is the parsed form of a hub base URL or proxy URL.
type hubEndpoint struct {
	scheme     string // "http" or "https"
	host       string // hostname or IP literal without brackets
	port       string // decimal port
	addr       string // host:port suitable for net.Dial
	hostHeader string // value for the Host header
	basePath   string // optional path prefix without trailing slash
}

// parseEndpoint parses an absolute http(s) URL. It intentionally rejects
// userinfo, queries, fragments and non-ASCII bytes: the agent only needs a
// base URL, and rejecting them prevents header/request-line injection.
// If allowUserinfo is true the raw userinfo is returned separately.
func parseEndpoint(raw string, allowUserinfo bool) (*hubEndpoint, string, error) {
	if raw == "" {
		return nil, "", errors.New("empty URL")
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c <= 0x20 || c >= 0x7f {
			return nil, "", errors.New("URL contains spaces, control or non-ASCII characters")
		}
	}
	idx := strings.Index(raw, "://")
	if idx <= 0 {
		return nil, "", errors.New("missing scheme")
	}
	scheme := strings.ToLower(raw[:idx])
	if scheme != "http" && scheme != "https" {
		return nil, "", fmt.Errorf("unsupported scheme %q", scheme)
	}
	rest := raw[idx+3:]
	authority := rest
	path := ""
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		authority = rest[:slash]
		path = rest[slash:]
	}
	if authority == "" {
		return nil, "", errors.New("missing host")
	}
	if strings.ContainsAny(authority, "?#") || strings.ContainsAny(path, "?#") {
		return nil, "", errors.New("URL must not contain a query or fragment")
	}

	userinfo := ""
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		if !allowUserinfo {
			return nil, "", errors.New("URL must not contain userinfo")
		}
		userinfo = authority[:at]
		authority = authority[at+1:]
	}

	var host, port string
	portExplicit := false
	if strings.HasPrefix(authority, "[") {
		end := strings.IndexByte(authority, ']')
		if end < 0 {
			return nil, "", errors.New("unterminated IPv6 literal")
		}
		host = authority[1:end]
		after := authority[end+1:]
		if after != "" {
			if after[0] != ':' {
				return nil, "", errors.New("invalid authority")
			}
			port = after[1:]
			portExplicit = true
		}
		if net.ParseIP(host) == nil {
			return nil, "", errors.New("invalid IPv6 literal")
		}
	} else {
		if colon := strings.LastIndexByte(authority, ':'); colon >= 0 {
			if strings.IndexByte(authority, ':') != colon {
				return nil, "", errors.New("IPv6 literals must be bracketed")
			}
			host = authority[:colon]
			port = authority[colon+1:]
			portExplicit = true
		} else {
			host = authority
		}
	}
	if host == "" {
		return nil, "", errors.New("missing host")
	}
	if strings.ContainsAny(host, "/\\@?#[]") {
		return nil, "", errors.New("invalid host")
	}
	if portExplicit {
		if port == "" || len(port) > 5 {
			return nil, "", errors.New("invalid port")
		}
		for i := 0; i < len(port); i++ {
			if port[i] < '0' || port[i] > '9' {
				return nil, "", errors.New("invalid port")
			}
		}
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, "", errors.New("invalid port")
		}
	}
	defaultPort := "80"
	if scheme == "https" {
		defaultPort = "443"
	}
	if port == "" {
		port = defaultPort
	}
	headerHost := host
	if strings.Contains(host, ":") {
		headerHost = "[" + host + "]"
	}
	if portExplicit && port != defaultPort {
		headerHost += ":" + port
	}
	basePath := strings.TrimRight(path, "/")
	return &hubEndpoint{
		scheme:     scheme,
		host:       host,
		port:       port,
		addr:       net.JoinHostPort(host, port),
		hostHeader: headerHost,
		basePath:   basePath,
	}, userinfo, nil
}

type proxyEndpoint struct {
	ep   *hubEndpoint
	auth string // value for Proxy-Authorization, empty if no credentials
}

type proxyEnv struct {
	httpProxy  *proxyEndpoint
	httpsProxy *proxyEndpoint
	cgi        bool
	noProxy    []noProxyRule
}

type noProxyRule struct {
	all       bool
	cidr      *net.IPNet
	ip        net.IP
	host      string // lowercase, may start with '.' for suffix match
	matchHost bool   // also match the bare domain
	port      string
}

func loadProxyEnv() (*proxyEnv, error) {
	env := &proxyEnv{cgi: os.Getenv("REQUEST_METHOD") != ""}
	if raw := envAny("HTTP_PROXY", "http_proxy"); raw != "" {
		p, err := parseProxy(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid HTTP_PROXY: %w", err)
		}
		env.httpProxy = p
	}
	if raw := envAny("HTTPS_PROXY", "https_proxy"); raw != "" {
		p, err := parseProxy(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid HTTPS_PROXY: %w", err)
		}
		env.httpsProxy = p
	}
	for _, entry := range strings.Split(envAny("NO_PROXY", "no_proxy"), ",") {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "" {
			continue
		}
		if entry == "*" {
			env.noProxy = append(env.noProxy, noProxyRule{all: true})
			continue
		}
		if _, pnet, err := net.ParseCIDR(entry); err == nil {
			env.noProxy = append(env.noProxy, noProxyRule{cidr: pnet})
			continue
		}
		phost, pport, err := net.SplitHostPort(entry)
		if err == nil {
			if len(phost) == 0 {
				continue
			}
			if phost[0] == '[' && phost[len(phost)-1] == ']' {
				phost = phost[1 : len(phost)-1]
			}
		} else {
			phost = entry
		}
		if pip := net.ParseIP(phost); pip != nil {
			env.noProxy = append(env.noProxy, noProxyRule{ip: pip, port: pport})
			continue
		}
		if phost == "" {
			continue
		}
		if strings.HasPrefix(phost, "*.") {
			phost = phost[1:]
		}
		rule := noProxyRule{host: phost, port: pport}
		if phost[0] != '.' {
			rule.matchHost = true
			rule.host = "." + phost
		}
		env.noProxy = append(env.noProxy, rule)
	}
	return env, nil
}

func envAny(names ...string) string {
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			return v
		}
	}
	return ""
}

func parseProxy(raw string) (*proxyEndpoint, error) {
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	ep, userinfo, err := parseEndpoint(raw, true)
	if err != nil {
		return nil, err
	}
	if ep.basePath != "" {
		return nil, errors.New("proxy URL must not contain a path")
	}
	p := &proxyEndpoint{ep: ep}
	if userinfo != "" {
		user, pass, _ := strings.Cut(userinfo, ":")
		user = percentDecode(user)
		pass = percentDecode(pass)
		p.auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	}
	return p, nil
}

func percentDecode(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := unhex(s[i+1])
			lo, ok2 := unhex(s[i+2])
			if ok1 && ok2 {
				out = append(out, hi<<4|lo)
				i += 2
				continue
			}
		}
		out = append(out, s[i])
	}
	return string(out)
}

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func (p *proxyEnv) forTarget(scheme, host, port string) (*proxyEndpoint, error) {
	if host == "localhost" {
		return nil, nil
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() {
		return nil, nil
	}
	var proxy *proxyEndpoint
	if scheme == "https" {
		proxy = p.httpsProxy
	} else {
		proxy = p.httpProxy
		if proxy != nil && p.cgi {
			return nil, errors.New("refusing to use HTTP_PROXY in a CGI environment")
		}
	}
	if proxy == nil {
		return nil, nil
	}
	hostLower := strings.ToLower(host)
	for _, rule := range p.noProxy {
		if rule.all {
			return nil, nil
		}
		if rule.cidr != nil {
			if ip != nil && rule.cidr.Contains(ip) {
				return nil, nil
			}
			continue
		}
		if rule.ip != nil {
			if ip != nil && rule.ip.Equal(ip) && (rule.port == "" || rule.port == port) {
				return nil, nil
			}
			continue
		}
		if ip == nil && (rule.port == "" || rule.port == port) {
			if strings.HasSuffix(hostLower, rule.host) || (rule.matchHost && hostLower == rule.host[1:]) {
				return nil, nil
			}
		}
	}
	return proxy, nil
}

// sendJSONPost performs one HTTP/1.1 POST and returns the status and body.
func (c *apiClient) roundTrip(ctx context.Context, method, path, bearer string, payload []byte) (int, []byte, error) {
	ep := c.endpoint
	if method == "" || strings.ContainsAny(method, " \r\n") {
		return 0, nil, errors.New("invalid HTTP method")
	}
	if !validHeaderValue(bearer) {
		return 0, nil, errors.New("invalid authorization token")
	}
	if !validHeaderValue(c.version) {
		return 0, nil, errors.New("invalid agent version")
	}
	proxies, err := c.proxyEnv()
	if err != nil {
		return 0, nil, err
	}
	proxy, err := proxies.forTarget(ep.scheme, ep.host, ep.port)
	if err != nil {
		return 0, nil, err
	}

	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(clientTimeout)
	}

	dialAddr := ep.addr
	if proxy != nil {
		dialAddr = proxy.ep.addr
	}
	dialer := &net.Dialer{Timeout: clientTimeout}
	raw, err := dialer.DialContext(ctx, "tcp", dialAddr)
	if err != nil {
		return 0, nil, err
	}
	// Close the socket if the context is cancelled at any stage (TLS
	// handshake, proxy CONNECT, request/response I/O), and apply the request
	// deadline before the handshake so every stage is bounded.
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer func() {
		stop()
		raw.Close()
	}()
	if err := raw.SetDeadline(deadline); err != nil {
		return 0, nil, err
	}

	var conn net.Conn = raw
	if proxy == nil {
		if ep.scheme == "https" {
			conn, err = tlsHandshake(ctx, conn, ep.host, c.rootCAs)
			if err != nil {
				return 0, nil, err
			}
		}
	} else {
		if proxy.ep.scheme == "https" {
			conn, err = tlsHandshake(ctx, conn, proxy.ep.host, c.rootCAs)
			if err != nil {
				return 0, nil, err
			}
		}
		if ep.scheme == "https" {
			if err := sendConnect(conn, ep.addr, ep.hostHeader, proxy.auth); err != nil {
				return 0, nil, err
			}
			conn, err = tlsHandshake(ctx, conn, ep.host, c.rootCAs)
			if err != nil {
				return 0, nil, err
			}
		}
	}

	target := ep.basePath + path
	if proxy != nil && ep.scheme == "http" {
		target = "http://" + ep.hostHeader + target
	}

	var req bytes.Buffer
	req.Grow(len(payload) + 512)
	req.WriteString(method)
	req.WriteByte(' ')
	req.WriteString(target)
	req.WriteString(" HTTP/1.1\r\nHost: ")
	req.WriteString(ep.hostHeader)
	req.WriteString("\r\nUser-Agent: vitals-agent/")
	req.WriteString(c.version)
	req.WriteString("\r\nAuthorization: Bearer ")
	req.WriteString(bearer)
	req.WriteString("\r\nContent-Type: application/json\r\nAccept: application/json\r\n")
	if proxy != nil && ep.scheme == "http" && proxy.auth != "" {
		req.WriteString("Proxy-Authorization: ")
		req.WriteString(proxy.auth)
		req.WriteString("\r\n")
	}
	req.WriteString("Content-Length: ")
	req.WriteString(strconv.Itoa(len(payload)))
	req.WriteString("\r\nConnection: close\r\n\r\n")
	req.Write(payload)
	if err := writeAll(conn, req.Bytes()); err != nil {
		return 0, nil, err
	}

	// Hub responses are small (a few hundred bytes of headers and JSON).
	// A 1 KiB buffer covers them in one read without allocating 4 KiB per
	// report; longer header lines still work via the continuation path.
	br := bufio.NewReaderSize(conn, 1024)
	status, headers, err := readResponseHead(br)
	if err != nil {
		return 0, nil, err
	}
	body, err := readResponseBody(br, headers, status)
	if err != nil {
		return 0, nil, fmt.Errorf("read hub response: %w", err)
	}
	return status, body, nil
}

func tlsHandshake(ctx context.Context, raw net.Conn, serverName string, rootCAs *x509.CertPool) (net.Conn, error) {
	tc := tls.Client(raw, &tls.Config{
		ServerName: serverName,
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		RootCAs:    rootCAs, // nil means the system certificate pool
	})
	if err := tc.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	return tc, nil
}

func sendConnect(conn net.Conn, addr, hostHeader, proxyAuth string) error {
	var req bytes.Buffer
	req.WriteString("CONNECT ")
	req.WriteString(addr)
	req.WriteString(" HTTP/1.1\r\nHost: ")
	req.WriteString(hostHeader)
	req.WriteString("\r\n")
	if proxyAuth != "" {
		req.WriteString("Proxy-Authorization: ")
		req.WriteString(proxyAuth)
		req.WriteString("\r\n")
	}
	req.WriteString("\r\n")
	if err := writeAll(conn, req.Bytes()); err != nil {
		return err
	}
	br := bufio.NewReaderSize(conn, 1024)
	status, _, err := readResponseHead(br)
	if err != nil {
		return fmt.Errorf("proxy CONNECT failed: %w", err)
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("proxy CONNECT refused with HTTP %d", status)
	}
	return nil
}

func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

func validHeaderValue(v string) bool {
	for i := 0; i < len(v); i++ {
		if c := v[i]; c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func trimLineEnding(line []byte) []byte {
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	if n := len(line); n > 0 && line[n-1] == '\r' {
		line = line[:n-1]
	}
	return line
}

func readLineLimited(br *bufio.Reader, limit int) (string, error) {
	// Common case: the whole line is in the bufio buffer. Convert the
	// trimmed slice once instead of copying into a fresh []byte first.
	frag, err := br.ReadSlice('\n')
	if err == nil {
		if len(frag) > limit {
			return "", errors.New("HTTP header or line too long")
		}
		return string(trimLineEnding(frag)), nil
	}
	if err != bufio.ErrBufferFull {
		return "", err
	}
	line := append([]byte(nil), frag...)
	for {
		frag, err = br.ReadSlice('\n')
		if len(line)+len(frag) > limit {
			return "", errors.New("HTTP header or line too long")
		}
		line = append(line, frag...)
		if err == nil {
			break
		}
		if err != bufio.ErrBufferFull {
			return "", err
		}
	}
	return string(trimLineEnding(line)), nil
}

type responseHeaders struct {
	contentLength int64 // -1 when absent
	chunked       bool
}

func readResponseHead(br *bufio.Reader) (int, responseHeaders, error) {
	headers := responseHeaders{contentLength: -1}
	total := 0
	for informational := 0; ; informational++ {
		statusLine, err := readLineLimited(br, maxHeaderLine)
		if err != nil {
			return 0, headers, err
		}
		total += len(statusLine) + 2
		if total > maxHeaderBytes {
			return 0, headers, errors.New("HTTP response headers too large")
		}
		status, err := parseStatusLine(statusLine)
		if err != nil {
			return 0, headers, err
		}
		headers = responseHeaders{contentLength: -1}
		sawTE := false
		for {
			line, err := readLineLimited(br, maxHeaderLine)
			if err != nil {
				return 0, headers, err
			}
			total += len(line) + 2
			if total > maxHeaderBytes {
				return 0, headers, errors.New("HTTP response headers too large")
			}
			if line == "" {
				break
			}
			colon := strings.IndexByte(line, ':')
			if colon <= 0 {
				return 0, headers, errors.New("malformed HTTP response header")
			}
			name := strings.TrimSpace(line[:colon])
			value := strings.TrimSpace(line[colon+1:])
			switch {
			case strings.EqualFold(name, "content-length"):
				n, err := parseContentLength(value)
				if err != nil {
					return 0, headers, err
				}
				if headers.contentLength >= 0 && headers.contentLength != n {
					return 0, headers, errors.New("conflicting Content-Length headers")
				}
				headers.contentLength = n
			case strings.EqualFold(name, "transfer-encoding"):
				for _, token := range strings.Split(value, ",") {
					token = strings.TrimSpace(token)
					if token == "" || strings.EqualFold(token, "identity") {
						continue
					}
					if strings.EqualFold(token, "chunked") {
						if !sawTE {
							headers.chunked = true
							sawTE = true
						}
						continue
					}
					return 0, headers, fmt.Errorf("unsupported Transfer-Encoding %q", token)
				}
			case strings.EqualFold(name, "content-encoding"):
				if value != "" && !strings.EqualFold(value, "identity") {
					return 0, headers, fmt.Errorf("unsupported Content-Encoding %q", value)
				}
			}
		}
		if headers.chunked && headers.contentLength >= 0 {
			return 0, headers, errors.New("response has both Transfer-Encoding and Content-Length")
		}
		if status >= 100 && status < 200 {
			if status == 101 {
				return 0, headers, errors.New("unexpected HTTP 101 response")
			}
			if informational >= 4 {
				return 0, headers, errors.New("too many informational responses")
			}
			continue
		}
		return status, headers, nil
	}
}

func parseContentLength(v string) (int64, error) {
	if v == "" || len(v) > 18 {
		return 0, errors.New("invalid Content-Length")
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return 0, errors.New("invalid Content-Length")
		}
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New("invalid Content-Length")
	}
	return n, nil
}

func parseStatusLine(line string) (int, error) {
	if !strings.HasPrefix(line, "HTTP/1.") {
		return 0, errors.New("malformed HTTP status line")
	}
	rest := line[len("HTTP/1."):]
	if len(rest) < 4 || (rest[0] != '0' && rest[0] != '1') || rest[1] != ' ' {
		return 0, errors.New("malformed HTTP status line")
	}
	code := rest[2:]
	if len(code) < 3 {
		return 0, errors.New("malformed HTTP status line")
	}
	if len(code) > 3 && code[3] != ' ' {
		return 0, errors.New("malformed HTTP status line")
	}
	code = code[:3]
	for i := 0; i < 3; i++ {
		if code[i] < '0' || code[i] > '9' {
			return 0, errors.New("malformed HTTP status line")
		}
	}
	n, _ := strconv.Atoi(code)
	if n < 100 || n > 999 {
		return 0, errors.New("malformed HTTP status line")
	}
	return n, nil
}

func readResponseBody(br *bufio.Reader, h responseHeaders, status int) ([]byte, error) {
	if status == 204 || status == 304 || (status >= 100 && status < 200) {
		return nil, nil
	}
	if h.chunked {
		return readChunkedBody(br)
	}
	if h.contentLength >= 0 {
		n := h.contentLength
		if n > maxResponseBytes {
			n = maxResponseBytes
		}
		if n == 0 {
			return nil, nil
		}
		out := make([]byte, n)
		if _, err := io.ReadFull(br, out); err != nil {
			return nil, err
		}
		return out, nil
	}
	return io.ReadAll(io.LimitReader(br, maxResponseBytes))
}

func readChunkedBody(br *bufio.Reader) ([]byte, error) {
	var out []byte
	for {
		line, err := readLineLimited(br, 1024)
		if err != nil {
			return nil, err
		}
		sizeStr, _, _ := strings.Cut(line, ";")
		sizeStr = strings.TrimSpace(sizeStr)
		if sizeStr == "" || len(sizeStr) > 16 {
			return nil, errors.New("malformed chunked encoding")
		}
		size, err := strconv.ParseUint(sizeStr, 16, 64)
		if err != nil {
			return nil, errors.New("malformed chunked encoding")
		}
		if size == 0 {
			// Consume optional trailers, bounded in total size so a malicious
			// peer cannot keep the client reading until the deadline.
			total := 0
			for {
				trailer, err := readLineLimited(br, maxHeaderLine)
				if err != nil {
					return nil, err
				}
				if trailer == "" {
					return out, nil
				}
				total += len(trailer) + 2
				if total > maxTrailerBytes {
					return nil, errors.New("HTTP trailers too large")
				}
			}
		}
		if len(out) >= maxResponseBytes {
			return out, nil
		}
		remaining := uint64(maxResponseBytes - len(out))
		take := size
		if take > remaining {
			take = remaining
		}
		start := len(out)
		out = append(out, make([]byte, take)...)
		if _, err := io.ReadFull(br, out[start:]); err != nil {
			return nil, err
		}
		if size > take {
			// Response exceeded our cap; stop reading, same as io.LimitReader.
			return out, nil
		}
		crlf, err := readLineLimited(br, 2)
		if err != nil {
			return nil, err
		}
		if crlf != "" {
			return nil, errors.New("malformed chunked encoding")
		}
	}
}
