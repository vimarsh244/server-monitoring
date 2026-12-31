package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookieName = "vitals_session"
	sessionTTL        = 14 * 24 * time.Hour
	loginMaxFailures  = 8
	loginWindow       = 15 * time.Minute
)

// Auth handles the admin password, stateless signed session cookies and
// per-client login throttling.
type Auth struct {
	adminHash    [32]byte
	signKey      []byte
	cookieSecure string // "auto", "true" or "false"
	limiter      *loginLimiter
}

func newAuth(adminPassword string, signKey []byte, cookieSecure string) *Auth {
	return &Auth{
		adminHash:    sha256.Sum256([]byte(adminPassword)),
		signKey:      signKey,
		cookieSecure: cookieSecure,
		limiter:      &loginLimiter{entries: make(map[string]*limitEntry)},
	}
}

func (a *Auth) CheckPassword(password string) bool {
	h := sha256.Sum256([]byte(password))
	return subtle.ConstantTimeCompare(h[:], a.adminHash[:]) == 1
}

// NewSession returns a signed token: v1.<unix expiry>.<signature>. The
// signature covers the payload and a fingerprint of the admin password, so
// changing ADMIN_PASSWORD invalidates every existing session.
func (a *Auth) NewSession(now time.Time) string {
	payload := fmt.Sprintf("v1.%d", now.Add(sessionTTL).Unix())
	return payload + "." + a.sign(payload)
}

func (a *Auth) ValidSession(token string, now time.Time) bool {
	i := strings.LastIndexByte(token, '.')
	if i <= 0 {
		return false
	}
	payload, sig := token[:i], token[i+1:]
	if !strings.HasPrefix(payload, "v1.") {
		return false
	}
	exp, err := strconv.ParseInt(strings.TrimPrefix(payload, "v1."), 10, 64)
	if err != nil || exp <= now.Unix() {
		return false
	}
	want := a.sign(payload)
	return subtle.ConstantTimeCompare([]byte(sig), []byte(want)) == 1
}

func (a *Auth) sign(payload string) string {
	mac := hmac.New(sha256.New, a.signKey)
	mac.Write([]byte(payload))
	mac.Write([]byte{0})
	mac.Write(a.adminHash[:])
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *Auth) cookieIsSecure(r *http.Request) bool {
	switch a.cookieSecure {
	case "true", "1", "yes":
		return true
	case "false", "0", "no":
		return false
	}
	if r.TLS != nil {
		return true
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	if i := strings.IndexByte(proto, ','); i >= 0 {
		proto = proto[:i]
	}
	return strings.EqualFold(strings.TrimSpace(proto), "https")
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

func (a *Auth) Authenticated(r *http.Request, now time.Time) bool {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return false
	}
	return a.ValidSession(c.Value, now)
}

func hashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func constantTimeEqual(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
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

func (l *loginLimiter) allow(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[key]
	if !ok {
		return true, 0
	}
	if !e.blockedUntil.IsZero() {
		if now.Before(e.blockedUntil) {
			return false, e.blockedUntil.Sub(now)
		}
		delete(l.entries, key)
		return true, 0
	}
	if now.Sub(e.windowStart) > loginWindow {
		delete(l.entries, key)
	}
	return true, 0
}

func (l *loginLimiter) fail(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[key]
	if !ok || now.Sub(e.windowStart) > loginWindow {
		e = &limitEntry{windowStart: now}
		l.entries[key] = e
	}
	e.failures++
	if e.failures >= loginMaxFailures {
		e.blockedUntil = now.Add(loginWindow)
	}
	if len(l.entries) > 1024 {
		for k, v := range l.entries {
			if now.Sub(v.windowStart) > loginWindow && (v.blockedUntil.IsZero() || now.After(v.blockedUntil)) {
				delete(l.entries, k)
			}
		}
	}
}

func (l *loginLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

// remoteHost is the address the TCP connection came from. It is used for
// login throttling so clients cannot bypass the limit with a spoofed
// X-Forwarded-For header.
func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// requestIP is the best-effort client address for display on the dashboard.
// Coolify/Traefik sets X-Forwarded-For, so prefer that when it parses as an IP.
func requestIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first := strings.TrimSpace(strings.Split(xff, ",")[0])
		if net.ParseIP(first) != nil {
			return first
		}
	}
	host := remoteHost(r)
	if len(host) > 64 {
		host = host[:64]
	}
	return host
}
