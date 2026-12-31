package main

import (
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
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

type Server struct {
	cfg     Config
	store   *Store
	auth    *Auth
	logger  *slog.Logger
	now     func() time.Time
	webFS   fs.FS
	agentFS fs.FS
	mux     *http.ServeMux
}

func newServer(cfg Config, store *Store, logger *slog.Logger) *Server {
	webFS, err := fs.Sub(webEmbed, "web")
	if err != nil {
		panic(err)
	}
	agentFS, err := fs.Sub(agentBinEmbed, "agentbin")
	if err != nil {
		panic(err)
	}
	s := &Server{
		cfg:     cfg,
		store:   store,
		auth:    newAuth(cfg.AdminPassword, cfg.SessionSecret, cfg.CookieSecure),
		logger:  logger,
		now:     time.Now,
		webFS:   webFS,
		agentFS: agentFS,
	}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return securityHeaders(recoverJSON(s.logger, s.mux))
}

func (s *Server) routes() {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealth)

	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/auth/me", s.authed(s.handleMe))

	mux.HandleFunc("GET /api/overview", s.authed(s.handleOverview))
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

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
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

func (s *Server) authed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.auth.Authenticated(r, s.now()) {
			writeError(w, http.StatusUnauthorized, "Not signed in.")
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	ct := r.Header.Get("Content-Type")
	if ct != "" && !strings.HasPrefix(strings.ToLower(ct), "application/json") {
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
	data, err := fs.ReadFile(s.webFS, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(path.Ext(name))
	ctype := mime.TypeByExtension(ext)
	switch ext {
	case ".html":
		ctype = "text/html; charset=utf-8"
		w.Header().Set("Cache-Control", "no-cache")
	case ".js":
		ctype = "text/javascript; charset=utf-8"
		w.Header().Set("Cache-Control", "no-cache")
	case ".css":
		ctype = "text/css; charset=utf-8"
		w.Header().Set("Cache-Control", "no-cache")
	case ".svg":
		ctype = "image/svg+xml"
		w.Header().Set("Cache-Control", "no-cache")
	case ".woff2":
		ctype = "font/woff2"
		w.Header().Set("Cache-Control", "public, max-age=86400")
	}
	if ctype != "" {
		w.Header().Set("Content-Type", ctype)
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (s *Server) handleInstallScript(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(s.webFS, "install.sh")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (s *Server) handleAgentDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !agentBinaries[name] {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(s.agentFS, name)
	if err != nil || len(data) == 0 {
		http.Error(w, "This build of the hub does not include agent binaries. Build it with the provided Dockerfile or Makefile.", http.StatusNotFound)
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
