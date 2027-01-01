package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed all:web
var webEmbed embed.FS

//go:embed agentbin/*
var agentBinEmbed embed.FS

var agentBinaries = map[string]bool{
	"vitals-agent-linux-amd64": true,
	"vitals-agent-linux-arm64": true,
	"vitals-agent-linux-armv7": true,
}

// webAsset is an embedded static file read once at startup so requests do
// not re-read and re-decompress the embed FS, and so assets can carry an ETag
// for cheap 304 revalidation. Text assets are also gzip-compressed once at
// startup and served when the client accepts gzip, cutting the dashboard's
// first-load transfer from ~145 KB of JS/CSS to ~33 KB.
type webAsset struct {
	data         []byte
	gzipData     []byte // nil when not compressible or already compressed
	contentType  string
	cacheControl string
	etag         string
	gzipEtag     string
}

func etagFor(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:12]) + `"`
}

func gzipAsset(data []byte) []byte {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		return nil
	}
	if _, err := zw.Write(data); err != nil {
		_ = zw.Close()
		return nil
	}
	if err := zw.Close(); err != nil {
		return nil
	}
	return buf.Bytes()
}

func loadWebAssets(webFS fs.FS) (map[string]webAsset, error) {
	assets := make(map[string]webAsset)
	err := fs.WalkDir(webFS, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(webFS, name)
		if err != nil {
			return err
		}
		ext := strings.ToLower(path.Ext(name))
		ctype := mime.TypeByExtension(ext)
		cache := "no-cache"
		compressible := false
		switch ext {
		case ".html":
			ctype = "text/html; charset=utf-8"
			compressible = true
		case ".js":
			ctype = "text/javascript; charset=utf-8"
			compressible = true
		case ".css":
			ctype = "text/css; charset=utf-8"
			compressible = true
		case ".svg":
			ctype = "image/svg+xml"
			compressible = true
		case ".sh":
			compressible = true
		case ".woff2":
			ctype = "font/woff2"
			cache = "public, max-age=86400"
		}
		asset := webAsset{
			data:         data,
			contentType:  ctype,
			cacheControl: cache,
			etag:         etagFor(data),
		}
		if compressible && len(data) > 512 {
			if gz := gzipAsset(data); len(gz) > 0 && len(gz) < len(data) {
				asset.gzipData = gz
				asset.gzipEtag = etagFor(gz)
			}
		}
		assets[name] = asset
		return nil
	})
	if err != nil {
		return nil, err
	}
	return assets, nil
}

// acceptsGzip reports whether an Accept-Encoding header value allows gzip.
// Only gzip and identity are supported, so other encodings are ignored.
func acceptsGzip(header string) bool {
	if header == "" {
		return false
	}
	sawGzip := false
	gzipOK := false
	wildcardOK := false
	for _, part := range strings.Split(header, ",") {
		encoding, params, _ := strings.Cut(part, ";")
		encoding = strings.ToLower(strings.TrimSpace(encoding))
		if encoding != "gzip" && encoding != "*" {
			continue
		}
		q := 1.0
		for params != "" {
			var param string
			param, params, _ = strings.Cut(params, ";")
			key, value, ok := strings.Cut(strings.TrimSpace(param), "=")
			if ok && strings.EqualFold(strings.TrimSpace(key), "q") {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil {
					q = parsed
				}
			}
		}
		if encoding == "gzip" {
			sawGzip = true
			gzipOK = q > 0
		} else {
			wildcardOK = q > 0
		}
	}
	if sawGzip {
		return gzipOK
	}
	return wildcardOK
}

type Server struct {
	cfg           Config
	store         *Store
	auth          *Auth
	logger        *slog.Logger
	now           func() time.Time
	webAssets     map[string]webAsset
	agentFS       fs.FS
	mux           *http.ServeMux
	reportLimiter *reportLimiter
}

func newServer(cfg Config, store *Store, logger *slog.Logger) *Server {
	webFS, err := fs.Sub(webEmbed, "web")
	if err != nil {
		panic(err)
	}
	webAssets, err := loadWebAssets(webFS)
	if err != nil {
		panic(err)
	}
	agentFS, err := fs.Sub(agentBinEmbed, "agentbin")
	if err != nil {
		panic(err)
	}
	s := &Server{
		cfg:           cfg,
		store:         store,
		auth:          newAuth(cfg.AdminPassword, cfg.CookieSecure, cfg.TrustProxy),
		logger:        logger,
		now:           time.Now,
		webAssets:     webAssets,
		agentFS:       agentFS,
		reportLimiter: newReportLimiter(),
	}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.securityHeaders(recoverJSON(s.logger, s.mux))
}

func (s *Server) routes() {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealth)

	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/auth/me", s.authed(s.handleMe))

	mux.HandleFunc("GET /api/overview", s.authed(s.handleOverview))
	mux.HandleFunc("POST /api/devices", s.authed(s.handleDeviceCreate))
	mux.HandleFunc("POST /api/devices/{id}/install-key", s.authed(s.handleDeviceInstallKey))
	mux.HandleFunc("GET /api/devices/{id}", s.authed(s.handleDeviceGet))
	mux.HandleFunc("PATCH /api/devices/{id}", s.authed(s.handleDevicePatch))
	mux.HandleFunc("DELETE /api/devices/{id}", s.authed(s.handleDeviceDelete))
	mux.HandleFunc("GET /api/settings", s.authed(s.handleSettingsGet))
	mux.HandleFunc("PATCH /api/settings", s.authed(s.handleSettingsPatch))

	mux.HandleFunc("POST /api/agent/enroll", s.handleEnroll)
	mux.HandleFunc("POST /api/agent/report", s.handleReport)

	mux.HandleFunc("GET /agent/{name}", s.handleAgentDownload)
	mux.HandleFunc("GET /install.sh", s.handleInstallScript)
	mux.HandleFunc("/", s.handleWeb)

	s.mux = mux
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		// Authenticated JSON, errors, redirects and side-effect-only responses
		// (204) must never be stored by browsers or shared caches. Static
		// asset handlers replace this with their own explicit cache policy.
		h.Set("Cache-Control", "no-store")
		if s.auth.RequestIsHTTPS(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func recoverJSON(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				logger.Error("panic serving request", "path", r.URL.Path, "panic", rec)
				writeError(w, http.StatusInternalServerError, "Something went wrong on the hub.")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// sessionValid checks the opaque session token against the sessions table.
// Sessions are server-side revocable, expire automatically, and are bound to
// the current admin password via its fingerprint.
func (s *Server) sessionValid(r *http.Request) (bool, error) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return false, nil
	}
	return s.store.SessionValid(r.Context(), hashToken(c.Value), s.auth.PasswordFingerprint(), s.now().Unix())
}

func (s *Server) authed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ok, err := s.sessionValid(r)
		if err != nil {
			s.logger.Error("session check", "err", err)
			writeError(w, http.StatusInternalServerError, "Could not verify session.")
			return
		}
		if !ok {
			writeError(w, http.StatusUnauthorized, "Not signed in.")
			return
		}
		// Cookie-authenticated state changes must come from this origin.
		// GET/HEAD/OPTIONS are read-only and exempt.
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if !sameOriginRequest(r, s.auth.TrustsProxy(r)) {
				writeError(w, http.StatusForbidden, "Cross-origin request rejected.")
				return
			}
		}
		next(w, r)
	}
}

var jsonBufferPool = sync.Pool{
	New: func() any { return bytes.NewBuffer(make([]byte, 0, 8<<10)) },
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	buf := jsonBufferPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer func() {
		// Do not retain buffers that grew for an unusually large response.
		if buf.Cap() <= 64<<10 {
			jsonBufferPool.Put(buf)
		}
	}()
	if err := json.NewEncoder(buf).Encode(v); err != nil {
		// A value that cannot be encoded (for example NaN) must never become
		// an empty 2xx response: fall back to a generic JSON error instead.
		buf.Reset()
		status = http.StatusInternalServerError
		_ = json.NewEncoder(buf).Encode(map[string]string{"error": "Something went wrong on the hub."})
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	ct := r.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		return errors.New("Content-Type must be application/json")
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	// Reject multiple JSON values in one request.
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("request body must contain a single JSON object")
	}
	return nil
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": s.cfg.Version})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true, "version": s.cfg.Version})
}

func (s *Server) handleWeb(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "Method not allowed.")
		return
	}
	clean := path.Clean("/" + r.URL.Path)
	if strings.HasPrefix(clean, "/api/") {
		writeError(w, http.StatusNotFound, "Not found.")
		return
	}

	// Static files served straight from the embedded web directory.
	if strings.HasPrefix(clean, "/assets/") || clean == "/favicon.svg" {
		s.serveWebFile(w, r, strings.TrimPrefix(clean, "/"))
		return
	}

	// Anything that looks like a file but isn't embedded should 404.
	if clean != "/" && path.Ext(clean) != "" {
		http.NotFound(w, r)
		return
	}

	// Client-side routes all boot the single-page app.
	s.serveWebFile(w, r, "index.html")
}

func (s *Server) serveWebFile(w http.ResponseWriter, r *http.Request, name string) {
	asset, ok := s.webAssets[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.serveWebAsset(w, r, asset)
}

func etagMatches(header, etag string) bool {
	if header == "" || etag == "" {
		return false
	}
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || strings.TrimPrefix(candidate, "W/") == etag {
			return true
		}
	}
	return false
}

func (s *Server) serveWebAsset(w http.ResponseWriter, r *http.Request, asset webAsset) {
	h := w.Header()
	if asset.contentType != "" {
		h.Set("Content-Type", asset.contentType)
	}
	if asset.cacheControl != "" {
		h.Set("Cache-Control", asset.cacheControl)
	}
	data, etag := asset.data, asset.etag
	if len(asset.gzipData) > 0 {
		h.Add("Vary", "Accept-Encoding")
		if acceptsGzip(r.Header.Get("Accept-Encoding")) {
			data, etag = asset.gzipData, asset.gzipEtag
			h.Set("Content-Encoding", "gzip")
		}
	}
	if etag != "" {
		h.Set("ETag", etag)
	}
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (s *Server) handleInstallScript(w http.ResponseWriter, r *http.Request) {
	asset, ok := s.webAssets["install.sh"]
	if !ok {
		http.NotFound(w, r)
		return
	}
	asset.contentType = "text/x-shellscript; charset=utf-8"
	asset.cacheControl = "no-cache"
	s.serveWebAsset(w, r, asset)
}

func (s *Server) handleAgentDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	wantChecksum := strings.HasSuffix(name, ".sha256")
	base := strings.TrimSuffix(name, ".sha256")
	if !agentBinaries[base] {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(s.agentFS, base)
	if err != nil || len(data) == 0 {
		http.Error(w, "This build of the hub does not include agent binaries. Build it with the provided Dockerfile or Makefile.", http.StatusNotFound)
		return
	}
	if wantChecksum {
		sum := sha256.Sum256(data)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), base)
		}
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}
