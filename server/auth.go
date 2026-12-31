package main

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookieName = "vitals_session"
	sessionTTL        = 7 * 24 * time.Hour
	loginMaxFailures  = 8
	loginWindow       = 15 * time.Minute
	maxLimiterEntries = 4096

	// The admin password is stretched with PBKDF2-HMAC-SHA256 so neither the
	// in-memory verifier nor the fingerprint stored in the sessions table can
	// be turned into a cheap offline dictionary attack if the database leaks.
	// OWASP's current recommendation for PBKDF2-HMAC-SHA256 is 600k iterations.
	passwordHashIterations = 600_000
	passwordHashKeyLen     = 32
)

var (
	passwordHashSalt = []byte("vitals admin password hash v1")
	passwordFPSalt   = []byte("vitals session password fingerprint v1")
)

// Auth handles the admin password, cookie policy, proxy-header trust and
// per-client login throttling. Sessions themselves are opaque random tokens
// stored hashed in SQLite (see Store.CreateSession / SessionValid), so logout
// revokes a session on the server instead of only clearing the cookie.
type Auth struct {
	adminHash    [32]byte
	passwordFP   string
	cookieSecure string // "auto", "true" or "false"
	trustProxy   string // "auto", "true" or "false"
	limiter      *loginLimiter
}

func newAuth(adminPassword, cookieSecure, trustProxy string) *Auth {
	h := derivePasswordHash(adminPassword)
	fp := derivePasswordFingerprint(h)
	return &Auth{
		adminHash:    h,
		passwordFP:   hex.EncodeToString(fp[:]),
		cookieSecure: cookieSecure,
		trustProxy:   trustProxy,
		limiter:      &loginLimiter{entries: make(map[string]*limitEntry)},
	}
}

// derivePasswordHash stretches a candidate password with PBKDF2. It runs once
// per login attempt (and once at startup for the configured password).
func derivePasswordHash(password string) [32]byte {
	key, err := pbkdf2.Key(sha256.New, password, passwordHashSalt, passwordHashIterations, passwordHashKeyLen)
	if err != nil {
		// Only invalid KDF parameters (constants above) can cause this.
		panic("invalid password hash parameters: " + err.Error())
	}
	var out [32]byte
	copy(out[:], key)
	return out
}

// derivePasswordFingerprint turns the stretched admin hash into the value
// persisted in the sessions table. It is domain-separated so the database
// never contains the exact verifier held in memory; verifying a guessed
// password still requires the expensive PBKDF2 derivation above.
func derivePasswordFingerprint(adminHash [32]byte) [32]byte {
	h := sha256.New()
	_, _ = h.Write(passwordFPSalt)
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(adminHash[:])
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func (a *Auth) CheckPassword(password string) bool {
	h := derivePasswordHash(password)
	return subtle.ConstantTimeCompare(h[:], a.adminHash[:]) == 1
}

// PasswordFingerprint lets stored sessions be invalidated when ADMIN_PASSWORD
// changes, without storing the password itself.
func (a *Auth) PasswordFingerprint() string { return a.passwordFP }

// TrustsProxy decides whether X-Forwarded-* headers may be believed.
//   - "true": always trust them (explicitly configured reverse proxy).
//   - "false": never trust them.
//   - "auto": trust only when the TCP peer is loopback or a private address,
//     which covers Traefik/Coolify on a Docker network while preventing
//     direct internet clients from spoofing forwarded headers.
func (a *Auth) TrustsProxy(r *http.Request) bool {
	switch a.trustProxy {
	case "true", "1", "yes":
		return true
	case "false", "0", "no":
		return false
	}
	ip := net.ParseIP(remoteHost(r))
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

func forwardedProto(r *http.Request) string {
	proto := r.Header.Get("X-Forwarded-Proto")
	if i := strings.IndexByte(proto, ','); i >= 0 {
		proto = proto[:i]
	}
	return strings.ToLower(strings.TrimSpace(proto))
}

// RequestIsHTTPS reports whether the request reached the client over HTTPS,
// either directly or through a trusted TLS-terminating proxy.
func (a *Auth) RequestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return a.TrustsProxy(r) && forwardedProto(r) == "https"
}

func (a *Auth) cookieIsSecure(r *http.Request) bool {
	switch a.cookieSecure {
	case "true", "1", "yes":
		return true
	case "false", "0", "no":
		return false
	}
	return a.RequestIsHTTPS(r)
}

func (a *Auth) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, expires time.Time, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   a.cookieIsSecure(r),
		SameSite: http.SameSiteLaxMode,
		Expires:  expires,
		MaxAge:   maxAge,
	})
}

func (a *Auth) ClearSessionCookie(w http.ResponseWriter, r *http.Request) {
	a.setSessionCookie(w, r, "", time.Unix(1, 0), -1)
}

func hashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

type limitEntry struct {
	failures     int
	windowStart  time.Time
	blockedUntil time.Time
}

type loginLimiter struct {
	mu      sync.Mutex
	entries map[string]*limitEntry
}

// attempt reserves a login attempt for key and reports whether the caller may
// check the password. Counting the attempt before the password check (instead
// of after a failure) closes the check-then-act race where many concurrent
// requests all pass the throttle before any of them records a failure. A
// successful login clears the counter with reset.
func (l *loginLimiter) attempt(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[key]
	if ok {
		if !e.blockedUntil.IsZero() {
			if now.Before(e.blockedUntil) {
				return false, e.blockedUntil.Sub(now)
			}
			delete(l.entries, key)
			e, ok = nil, false
		} else if now.Sub(e.windowStart) > loginWindow {
			delete(l.entries, key)
			e, ok = nil, false
		}
	}
	if !ok {
		if len(l.entries) >= maxLimiterEntries {
			l.evictLocked(now)
		}
		e = &limitEntry{windowStart: now}
		l.entries[key] = e
	}
	e.failures++
	if e.failures >= loginMaxFailures {
		e.blockedUntil = now.Add(loginWindow)
	}
	return true, 0
}

// evictLocked keeps memory bounded under a distributed attack. It drops
// expired entries first, then entries that are not actively blocked, so a
// flood of fresh keys cannot lift a current block. If every entry is blocked
// it still evicts the soonest-expiring block.
func (l *loginLimiter) evictLocked(now time.Time) {
	for k, v := range l.entries {
		if now.Sub(v.windowStart) > loginWindow && (v.blockedUntil.IsZero() || !now.Before(v.blockedUntil)) {
			delete(l.entries, k)
		}
	}
	for len(l.entries) >= maxLimiterEntries {
		oldestKey := ""
		var oldest time.Time
		for k, v := range l.entries {
			if !v.blockedUntil.IsZero() && now.Before(v.blockedUntil) {
				continue
			}
			if oldestKey == "" || v.windowStart.Before(oldest) {
				oldestKey, oldest = k, v.windowStart
			}
		}
		if oldestKey == "" {
			for k, v := range l.entries {
				if oldestKey == "" || v.blockedUntil.Before(oldest) {
					oldestKey, oldest = k, v.blockedUntil
				}
			}
		}
		if oldestKey == "" {
			return
		}
		delete(l.entries, oldestKey)
	}
}

func (l *loginLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

// remoteHost is the address the TCP connection came from.
func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func parseIP(value string) net.IP {
	return net.ParseIP(strings.TrimSpace(value))
}

// clientIP returns the best available client address. Forwarded headers are
// only used from trusted proxies; the right-most X-Forwarded-For entry is the
// one appended by the nearest trusted proxy.
func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		// Join every header line: some proxies append the observed peer as a
		// separate X-Forwarded-For line instead of comma-joining values.
		if xff := strings.Join(r.Header.Values("X-Forwarded-For"), ","); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				if ip := parseIP(parts[i]); ip != nil {
					return ip.String()
				}
			}
		}
		if ip := parseIP(r.Header.Get("X-Real-IP")); ip != nil {
			return ip.String()
		}
	}
	host := remoteHost(r)
	if ip := parseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

// limiterKey buckets IPv6 clients by /64 so rotating addresses inside one
// allocation cannot bypass login throttling, and strips IPv4-mapped forms.
func limiterKey(ip string) string {
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return ip
	}
	if v4 := parsed.To4(); v4 != nil {
		return v4.String()
	}
	return parsed.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

func (s *Server) requestIP(r *http.Request) string {
	return clientIP(r, s.auth.TrustsProxy(r))
}

// sameOriginRequest blocks cross-site browser requests against authenticated
// cookie endpoints and auth actions. Non-browser clients (no Origin and no
// Sec-Fetch-Site headers) are unaffected. X-Forwarded-Host is only honoured
// when trustProxy is true (the request came from a trusted reverse proxy), so
// an untrusted client cannot make its own Origin pass as same-origin by
// supplying that header. All header lines are considered and the nearest
// (right-most) value wins.
func sameOriginRequest(r *http.Request, trustProxy bool) bool {
	if site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); site != "" {
		if site != "same-origin" && site != "none" {
			return false
		}
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	allowed := []string{r.Host}
	if trustProxy {
		if vals := r.Header.Values("X-Forwarded-Host"); len(vals) > 0 {
			// The nearest proxy's value is the right-most entry across all lines.
			parts := strings.Split(strings.Join(vals, ","), ",")
			if host := strings.TrimSpace(parts[len(parts)-1]); host != "" {
				allowed = append(allowed, host)
			}
		}
	}
	for _, host := range allowed {
		if host != "" && strings.EqualFold(u.Host, host) {
			return true
		}
	}
	return false
}
