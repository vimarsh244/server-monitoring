package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Summary struct {
	Total   int `json:"total"`
	Online  int `json:"online"`
	Offline int `json:"offline"`
	Pending int `json:"pending"`
}

type DeviceView struct {
	ID                  string  `json:"id"`
	Name                string  `json:"name"`
	Status              string  `json:"status"`
	CreatedAt           int64   `json:"created_at"`
	LastSeen            *int64  `json:"last_seen"`
	LastIP              string  `json:"last_ip"`
	Hostname            string  `json:"hostname"`
	OS                  string  `json:"os"`
	Kernel              string  `json:"kernel"`
	Arch                string  `json:"arch"`
	AgentVersion        string  `json:"agent_version"`
	IntervalSeconds     int     `json:"interval_seconds"`
	IntervalOverride    *int    `json:"interval_override"`
	OfflineAfterSeconds int64   `json:"offline_after_seconds"`
	RetentionDays       int     `json:"retention_days"`
	RetentionOverride   *int    `json:"retention_override"`
	Latest              *Report `json:"latest"`
	Spark               *Spark  `json:"spark,omitempty"`
}

type overviewResponse struct {
	ServerTime int64        `json:"server_time"`
	Version    string       `json:"version"`
	Settings   Settings     `json:"settings"`
	Summary    Summary      `json:"summary"`
	Devices    []DeviceView `json:"devices"`
}

type deviceResponse struct {
	ServerTime int64         `json:"server_time"`
	Version    string        `json:"version"`
	Settings   Settings      `json:"settings"`
	Device     DeviceView    `json:"device"`
	Series     Series        `json:"series"`
	Ranges     []RangeOption `json:"ranges"`
}

type agentConfigResponse struct {
	OK                  bool   `json:"ok"`
	DeviceID            string `json:"device_id,omitempty"`
	DeviceToken         string `json:"device_token,omitempty"`
	Name                string `json:"name,omitempty"`
	IntervalSeconds     int    `json:"interval_seconds"`
	OfflineAfterSeconds int64  `json:"offline_after_seconds"`
	ConfigVersion       int    `json:"config_version"`
	ServerTime          int64  `json:"server_time"`
}

func (s *Server) viewForDevice(r *http.Request, dev Device, settings Settings, now int64) (DeviceView, error) {
	latest, err := s.store.GetLatestReport(r.Context(), dev.ID)
	if err != nil {
		return DeviceView{}, err
	}
	status := deviceStatus(dev, settings, now)
	if status == "pending" {
		// A re-keyed machine keeps its history, but no metrics are presented
		// until its new agent checks in and produces a fresh report.
		latest = nil
	}
	eff := effectiveInterval(dev, settings)
	view := DeviceView{
		ID:                  dev.ID,
		Name:                dev.Name,
		Status:              status,
		CreatedAt:           dev.CreatedAt,
		LastSeen:            dev.LastSeen,
		LastIP:              dev.LastIP,
		Hostname:            dev.Hostname,
		OS:                  dev.OS,
		Kernel:              dev.Kernel,
		Arch:                dev.Arch,
		AgentVersion:        dev.AgentVersion,
		IntervalSeconds:     eff,
		IntervalOverride:    dev.IntervalOverride,
		OfflineAfterSeconds: int64(eff) * int64(settings.OfflineAfterMisses),
		RetentionDays:       effectiveRetentionDays(dev, settings),
		RetentionOverride:   dev.RetentionOverride,
		Latest:              latest,
	}
	return view, nil
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	now := s.now().Unix()
	ctx := r.Context()
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		s.logger.Error("overview: settings", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load settings.")
		return
	}
	devices, err := s.store.ListDevices(ctx)
	if err != nil {
		s.logger.Error("overview: devices", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load machines.")
		return
	}
	resp := overviewResponse{
		ServerTime: now,
		Version:    s.cfg.Version,
		Settings:   settings,
		Devices:    make([]DeviceView, 0, len(devices)),
	}
	step := chooseStep(3600, 30)
	for _, dev := range devices {
		view, err := s.viewForDevice(r, dev, settings, now)
		if err != nil {
			s.logger.Error("overview: latest report", "device", dev.ID, "err", err)
			writeError(w, http.StatusInternalServerError, "Could not load reports.")
			return
		}
		spark, err := s.store.QuerySpark(ctx, dev.ID, now-3600, now, step)
		if err != nil {
			s.logger.Error("overview: spark", "device", dev.ID, "err", err)
			writeError(w, http.StatusInternalServerError, "Could not load reports.")
			return
		}
		view.Spark = spark
		resp.Devices = append(resp.Devices, view)
		switch view.Status {
		case "online":
			resp.Summary.Online++
		case "offline":
			resp.Summary.Offline++
		default:
			resp.Summary.Pending++
		}
	}
	resp.Summary.Total = len(resp.Devices)
	writeJSON(w, http.StatusOK, resp)
}

const enrollmentKeyPrefix = "vtl_"

// newEnrollmentKey returns a random 256-bit key for one machine. It is shown
// once in the Add machine dialog; only its SHA-256 hash is stored by the hub.
func newEnrollmentKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return enrollmentKeyPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// handleDeviceCreate adds a pending machine with its own enrollment key.
// Creating machines requires an authenticated admin session.
func (s *Server) handleDeviceCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := readJSON(w, r, &req, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	name, err := validateDeviceName(req.Name)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	key, err := newEnrollmentKey()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Could not create an enrollment key.")
		return
	}
	ctx := r.Context()
	now := s.now().Unix()
	dev, err := s.store.CreateDevice(ctx, name, hashToken(key), now)
	if errors.Is(err, ErrNameTaken) {
		writeError(w, http.StatusConflict, "A machine with that name already exists.")
		return
	}
	if err != nil {
		s.logger.Error("device: create", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not create machine.")
		return
	}
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		s.logger.Error("device: settings", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load settings.")
		return
	}
	view, err := s.viewForDevice(r, *dev, settings, now)
	if err != nil {
		s.logger.Error("device: latest report", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load machine.")
		return
	}
	s.logger.Info("machine created", "name", dev.Name, "id", dev.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"device": view, "install_key": key, "settings": settings})
}

// handleDeviceInstallKey rotates one machine's enrollment key and revokes its
// current device token. The new key is returned once and can only be used to
// enroll that same machine.
func (s *Server) handleDeviceInstallKey(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if err := readJSON(w, r, &req, 1<<10); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	key, err := newEnrollmentKey()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Could not create an enrollment key.")
		return
	}
	ctx := r.Context()
	dev, err := s.store.RotateEnrollKey(ctx, r.PathValue("id"), hashToken(key))
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "Machine not found.")
		return
	}
	if err != nil {
		s.logger.Error("device: rotate install key", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not create an install key.")
		return
	}
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		s.logger.Error("device: settings", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load settings.")
		return
	}
	now := s.now().Unix()
	view, err := s.viewForDevice(r, *dev, settings, now)
	if err != nil {
		s.logger.Error("device: latest report", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load machine.")
		return
	}
	s.logger.Info("install key rotated", "name", dev.Name, "id", dev.ID)
	writeJSON(w, http.StatusOK, map[string]any{"device": view, "install_key": key, "settings": settings})
}

func (s *Server) handleDeviceGet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dev, err := s.store.GetDevice(ctx, r.PathValue("id"))
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "Machine not found.")
		return
	}
	if err != nil {
		s.logger.Error("device: load", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load machine.")
		return
	}
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		s.logger.Error("device: settings", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load settings.")
		return
	}
	now := s.now().Unix()
	effectiveRetention := effectiveRetentionDays(*dev, settings)
	q := r.URL.Query()
	var rangeLabel string
	var since, until int64

	// A zoomed window uses ?from=<unix>&to=<unix>. Otherwise ?range=<key>
	// selects a preset; presets longer than the machine's effective retention
	// window are clamped.
	if q.Has("from") || q.Has("to") {
		fromRaw, toRaw := q.Get("from"), q.Get("to")
		if fromRaw == "" || toRaw == "" {
			writeError(w, http.StatusBadRequest, "from and to must be provided together.")
			return
		}
		from, errFrom := strconv.ParseInt(fromRaw, 10, 64)
		to, errTo := strconv.ParseInt(toRaw, 10, 64)
		if errFrom != nil || errTo != nil {
			writeError(w, http.StatusBadRequest, "from and to must be Unix timestamps in seconds.")
			return
		}
		var ok bool
		since, until, ok = resolveCustomRange(from, to, effectiveRetention, now)
		if !ok {
			writeError(w, http.StatusBadRequest, "Selected window is outside the retention period.")
			return
		}
		rangeLabel = "custom"
	} else {
		rangeKey := q.Get("range")
		if rangeKey == "" {
			rangeKey = "1h"
		}
		label, start, end, ok := resolveRange(rangeKey, effectiveRetention, now)
		if !ok {
			writeError(w, http.StatusBadRequest, "range must be 15m, 1h, 6h, 24h or 1d through 365d.")
			return
		}
		rangeLabel, since, until = label, start, end
	}

	view, err := s.viewForDevice(r, *dev, settings, now)
	if err != nil {
		s.logger.Error("device: latest report", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load reports.")
		return
	}
	series, err := s.store.GetSeries(ctx, dev.ID, rangeLabel, since, until)
	if err != nil {
		s.logger.Error("device: series", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load history.")
		return
	}
	writeJSON(w, http.StatusOK, deviceResponse{
		ServerTime: now,
		Version:    s.cfg.Version,
		Settings:   settings,
		Device:     view,
		Series:     series,
		Ranges:     availableRanges(effectiveRetention),
	})
}

func validateDeviceName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("Machine name cannot be empty.")
	}
	if utf8.RuneCountInString(name) > 48 {
		return "", errors.New("Machine name must be 48 characters or fewer.")
	}
	if !utf8.ValidString(name) {
		return "", errors.New("Machine name contains invalid characters.")
	}
	for _, r := range name {
		// Restrict names to printable letters, numbers and a few separators.
		// This rejects control characters, bidi overrides, zero-width joiners
		// and other format characters that could spoof the dashboard.
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || r == '-' || r == '_' || r == '.' {
			continue
		}
		return "", errors.New("Machine name can only contain letters, numbers, spaces, dots, dashes and underscores.")
	}
	return name, nil
}

func (s *Server) handleDevicePatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name              *string         `json:"name"`
		IntervalOverride  json.RawMessage `json:"interval_override"`
		RetentionOverride json.RawMessage `json:"retention_override"`
	}
	if err := readJSON(w, r, &req, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	var name *string
	if req.Name != nil {
		clean, err := validateDeviceName(*req.Name)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		name = &clean
	}
	intervalSet := len(req.IntervalOverride) > 0
	var override *int
	if intervalSet && string(req.IntervalOverride) != "null" {
		var v int
		if err := json.Unmarshal(req.IntervalOverride, &v); err != nil {
			writeError(w, http.StatusBadRequest, "interval_override must be a whole number of seconds or null.")
			return
		}
		if v < 5 || v > 3600 {
			writeError(w, http.StatusBadRequest, "Custom interval must be between 5 and 3600 seconds.")
			return
		}
		override = &v
	}
	retentionSet := len(req.RetentionOverride) > 0
	var retentionOverride *int
	if retentionSet && strings.TrimSpace(string(req.RetentionOverride)) != "null" {
		var v int
		if err := json.Unmarshal(req.RetentionOverride, &v); err != nil {
			writeError(w, http.StatusBadRequest, "retention_override must be a whole number of days (0 for forever) or null.")
			return
		}
		if !validRetentionDays(v) {
			writeError(w, http.StatusBadRequest, "retention_override must be 0 (forever), 1 to 365 days, or null to use the global default.")
			return
		}
		retentionOverride = &v
	}
	if name == nil && !intervalSet && !retentionSet {
		writeError(w, http.StatusBadRequest, "Nothing to update.")
		return
	}
	ctx := r.Context()
	dev, err := s.store.UpdateDevice(ctx, r.PathValue("id"), name, intervalSet, override, retentionSet, retentionOverride)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "Machine not found.")
		return
	}
	if errors.Is(err, ErrNameTaken) {
		writeError(w, http.StatusConflict, "A machine with that name already exists.")
		return
	}
	if err != nil {
		s.logger.Error("device: update", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not update machine.")
		return
	}
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		s.logger.Error("device: settings", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load settings.")
		return
	}
	view, err := s.viewForDevice(r, *dev, settings, s.now().Unix())
	if err != nil {
		s.logger.Error("device: latest report", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load machine.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"device": view, "settings": settings})
}

func (s *Server) handleDeviceDelete(w http.ResponseWriter, r *http.Request) {
	deleted, err := s.store.DeleteDevice(r.Context(), r.PathValue("id"))
	if err != nil {
		s.logger.Error("device: delete", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not remove machine.")
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "Machine not found.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSettingsGet(w http.ResponseWriter, r *http.Request) {
	settings, err := s.store.GetSettings(r.Context())
	if err != nil {
		s.logger.Error("settings: load", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load settings.")
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (s *Server) handleSettingsPatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IntervalSeconds    *int `json:"interval_seconds"`
		OfflineAfterMisses *int `json:"offline_after_misses"`
		RetentionDays      *int `json:"retention_days"`
	}
	if err := readJSON(w, r, &req, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	if req.IntervalSeconds == nil && req.OfflineAfterMisses == nil && req.RetentionDays == nil {
		writeError(w, http.StatusBadRequest, "No settings provided.")
		return
	}
	ctx := r.Context()
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		s.logger.Error("settings: load", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load settings.")
		return
	}
	if req.IntervalSeconds != nil {
		if *req.IntervalSeconds < 5 || *req.IntervalSeconds > 3600 {
			writeError(w, http.StatusBadRequest, "Check-in interval must be between 5 and 3600 seconds.")
			return
		}
		settings.IntervalSeconds = *req.IntervalSeconds
	}
	if req.OfflineAfterMisses != nil {
		if *req.OfflineAfterMisses < 2 || *req.OfflineAfterMisses > 20 {
			writeError(w, http.StatusBadRequest, "Offline threshold must be between 2 and 20 missed check-ins.")
			return
		}
		settings.OfflineAfterMisses = *req.OfflineAfterMisses
	}
	if req.RetentionDays != nil {
		if !validRetentionDays(*req.RetentionDays) {
			writeError(w, http.StatusBadRequest, "History retention must be 1 to 365 days, or 0 for forever.")
			return
		}
		settings.RetentionDays = *req.RetentionDays
	}
	updated, err := s.store.UpdateSettings(ctx, settings)
	if err != nil {
		s.logger.Error("settings: update", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not save settings.")
		return
	}
	s.logger.Info("settings updated", "interval_seconds", updated.IntervalSeconds, "offline_after_misses", updated.OfflineAfterMisses, "retention_days", updated.RetentionDays, "config_version", updated.ConfigVersion)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !sameOriginRequest(r, s.auth.TrustsProxy(r)) {
		writeError(w, http.StatusForbidden, "Cross-origin request rejected.")
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := readJSON(w, r, &req, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	now := s.now()
	ip := s.requestIP(r)
	key := limiterKey(ip)
	// Reserve the attempt before checking the password so concurrent requests
	// cannot all slip past the failure limit before any failure is counted.
	if ok, wait := s.auth.limiter.attempt(key, now); !ok {
		secs := int(math.Ceil(wait.Seconds()))
		if secs < 1 {
			secs = 1
		}
		s.logger.Warn("login rate limited", "ip", ip, "retry_after_seconds", secs)
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeError(w, http.StatusTooManyRequests, "Too many attempts. Try again in "+humanWait(wait)+".")
		return
	}
	if !s.auth.CheckPassword(req.Password) {
		s.logger.Warn("failed login", "ip", ip)
		writeError(w, http.StatusUnauthorized, "Incorrect password.")
		return
	}
	s.auth.limiter.reset(key)

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		writeError(w, http.StatusInternalServerError, "Could not create a session.")
		return
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	expires := now.Add(sessionTTL)
	if err := s.store.CreateSession(r.Context(), hashToken(token), s.auth.PasswordFingerprint(), now.Unix(), expires.Unix()); err != nil {
		s.logger.Error("login: create session", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not create a session.")
		return
	}
	s.auth.setSessionCookie(w, r, token, expires, int(sessionTTL.Seconds()))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func humanWait(d time.Duration) string {
	m := int(math.Ceil(d.Minutes()))
	if m <= 1 {
		return "a minute"
	}
	return fmt.Sprintf("%d minutes", m)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !sameOriginRequest(r, s.auth.TrustsProxy(r)) {
		writeError(w, http.StatusForbidden, "Cross-origin request rejected.")
		return
	}
	var req struct{}
	if err := readJSON(w, r, &req, 1<<10); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		if err := s.store.DeleteSession(r.Context(), hashToken(c.Value)); err != nil {
			s.logger.Error("logout: delete session", "err", err)
			writeError(w, http.StatusInternalServerError, "Could not sign out.")
			return
		}
	}
	s.auth.ClearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func bearerToken(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if h == "" {
		return ""
	}
	parts := strings.SplitN(h, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

// cleanText normalizes free-form text supplied by an agent (hostnames, OS and
// kernel strings, agent versions, process names) before it is stored and
// rendered by the dashboard. Invalid UTF-8 is replaced, control characters and
// Unicode format characters (bidi overrides, zero-width joiners, line and
// paragraph separators) are dropped, whitespace runs collapse to single
// spaces, and the result is truncated to max runes. Machine names are
// validated separately by validateDeviceName; this keeps the other
// agent-controlled metadata from spoofing or distorting the UI.
func cleanText(raw string, max int) string {
	if !utf8.ValidString(raw) {
		raw = strings.ToValidUTF8(raw, "\uFFFD")
	}
	var b strings.Builder
	if len(raw) < 256 {
		b.Grow(len(raw))
	}
	pendingSpace := false
	for _, r := range raw {
		switch {
		case unicode.IsSpace(r):
			// Newlines, tabs and other (including Unicode line/paragraph)
			// separators collapse to a single word boundary.
			pendingSpace = true
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			// Drop other control and format characters (NUL, ESC, bidi
			// overrides, zero-width joiners, ...) entirely.
		default:
			if pendingSpace && b.Len() > 0 {
				b.WriteByte(' ')
			}
			pendingSpace = false
			b.WriteRune(r)
		}
	}
	out := b.String()
	if max > 0 {
		if runes := []rune(out); len(runes) > max {
			out = strings.TrimSpace(string(runes[:max]))
		}
	}
	return out
}

func (s *Server) handleEnroll(w http.ResponseWriter, r *http.Request) {
	key := bearerToken(r)
	if key == "" {
		writeError(w, http.StatusUnauthorized, "Missing enrollment key.")
		return
	}
	ctx := r.Context()
	keyHash := hashToken(key)
	// The key identifies exactly one machine. A key issued for machine A can
	// never enroll machine B or create a new machine.
	dev, err := s.store.GetDeviceByEnrollKeyHash(ctx, keyHash)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusUnauthorized, "Invalid enrollment key.")
		return
	}
	if err != nil {
		s.logger.Error("enroll: lookup", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not authenticate enrollment key.")
		return
	}
	var req struct {
		Hostname     string `json:"hostname"`
		OS           string `json:"os"`
		Kernel       string `json:"kernel"`
		Arch         string `json:"arch"`
		AgentVersion string `json:"agent_version"`
	}
	if err := readJSON(w, r, &req, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		writeError(w, http.StatusInternalServerError, "Could not create a device token.")
		return
	}
	token := base64.RawURLEncoding.EncodeToString(tokenBytes)
	bound, err := s.store.BindDevice(ctx, dev.ID, keyHash, EnrollMeta{
		TokenHash:    hashToken(token),
		Hostname:     cleanText(req.Hostname, 128),
		OS:           cleanText(req.OS, 128),
		Kernel:       cleanText(req.Kernel, 128),
		Arch:         cleanText(req.Arch, 32),
		AgentVersion: cleanText(req.AgentVersion, 32),
		LastIP:       s.requestIP(r),
	})
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusUnauthorized, "Invalid enrollment key.")
		return
	}
	if err != nil {
		s.logger.Error("enroll: bind", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not enroll machine.")
		return
	}
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		s.logger.Error("enroll: settings", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load settings.")
		return
	}
	now := s.now().Unix()
	dev = bound
	eff := effectiveInterval(*dev, settings)
	s.logger.Info("agent enrolled", "name", dev.Name, "id", dev.ID, "ip", s.requestIP(r))
	writeJSON(w, http.StatusOK, agentConfigResponse{
		OK:                  true,
		DeviceID:            dev.ID,
		DeviceToken:         token,
		Name:                dev.Name,
		IntervalSeconds:     eff,
		OfflineAfterSeconds: int64(eff) * int64(settings.OfflineAfterMisses),
		ConfigVersion:       settings.ConfigVersion,
		ServerTime:          now,
	})
}

func sanitizeProcesses(in []Process) []Process {
	out := make([]Process, 0, min(len(in), 8))
	for _, p := range in {
		if len(out) >= 8 {
			break
		}
		name := cleanText(p.Name, 64)
		if name == "" || p.PID <= 0 || p.PID > 1<<30 {
			continue
		}
		if p.CPU < 0 || math.IsNaN(p.CPU) || math.IsInf(p.CPU, 0) || p.CPU > 1e6 {
			p.CPU = 0
		}
		if p.Mem < 0 {
			p.Mem = 0
		}
		p.Name = name
		p.CPU = round2(p.CPU)
		out = append(out, p)
	}
	return out
}

func clampPct(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func sanitizeReport(in *ReportInput) error {
	if in.MemUsed < 0 || in.MemTotal < 0 || in.DiskUsed < 0 || in.DiskTotal < 0 {
		return errors.New("sizes cannot be negative")
	}
	if in.MemTotal > 1<<60 || in.DiskTotal > 1<<60 || in.Uptime < 0 {
		return errors.New("value out of range")
	}
	if in.Load1 < 0 || math.IsNaN(in.Load1) || math.IsInf(in.Load1, 0) || in.Load1 > 1e9 {
		in.Load1 = 0
	}
	if in.Cores < 0 || in.Cores > 4096 {
		in.Cores = 0
	}
	if in.ReportedInterval < 0 || in.ReportedInterval > 86400 {
		in.ReportedInterval = 0
	}
	if in.CPU < 0 || in.Mem < 0 || in.Disk < 0 {
		return errors.New("percentages cannot be negative")
	}
	in.CPU = round2(clampPct(in.CPU))
	in.Mem = round2(clampPct(in.Mem))
	in.Disk = round2(clampPct(in.Disk))
	in.TopCPU = sanitizeProcesses(in.TopCPU)
	in.TopMem = sanitizeProcesses(in.TopMem)
	in.Load1 = round2(in.Load1)
	return nil
}

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	token := bearerToken(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "Missing device token.")
		return
	}
	ctx := r.Context()
	tokenHash := hashToken(token)
	dev, err := s.store.GetDeviceByTokenHash(ctx, tokenHash)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusUnauthorized, "Invalid device token.")
		return
	}
	if err != nil {
		s.logger.Error("report: auth", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not authenticate machine.")
		return
	}
	var in ReportInput
	if err := readJSON(w, r, &in, 64<<10); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid report payload.")
		return
	}
	if err := sanitizeReport(&in); err != nil {
		writeError(w, http.StatusBadRequest, "Report values are out of range.")
		return
	}
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		s.logger.Error("report: settings", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load settings.")
		return
	}
	now := s.now().Unix()
	eff := effectiveInterval(*dev, settings)
	if allowed, retry := s.reportLimiter.allow(dev.ID, now, eff); !allowed {
		w.Header().Set("Retry-After", strconv.FormatInt(retry, 10))
		writeError(w, http.StatusTooManyRequests, "Too many reports; slow down.")
		return
	}
	if err := s.store.SaveReport(ctx, dev.ID, tokenHash, s.requestIP(r), cleanText(in.AgentVersion, 32), in, now); err != nil {
		if errors.Is(err, ErrNotFound) {
			// The token was rotated or the machine was removed while this
			// request was in flight; do not persist anything for it.
			writeError(w, http.StatusUnauthorized, "Invalid device token.")
			return
		}
		s.logger.Error("report: save", "device", dev.ID, "err", err)
		writeError(w, http.StatusInternalServerError, "Could not save report.")
		return
	}
	writeJSON(w, http.StatusOK, agentConfigResponse{
		OK:                  true,
		IntervalSeconds:     eff,
		OfflineAfterSeconds: int64(eff) * int64(settings.OfflineAfterMisses),
		ConfigVersion:       settings.ConfigVersion,
		ServerTime:          now,
	})
}
