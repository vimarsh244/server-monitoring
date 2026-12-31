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
	ServerTime int64      `json:"server_time"`
	Version    string     `json:"version"`
	Settings   Settings   `json:"settings"`
	Device     DeviceView `json:"device"`
	Series     Series     `json:"series"`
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
	eff := effectiveInterval(dev, settings)
	view := DeviceView{
		ID:                  dev.ID,
		Name:                dev.Name,
		Status:              deviceStatus(dev, settings, now),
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
		points, err := s.store.QuerySeries(ctx, dev.ID, now-3600, now, step)
		if err != nil {
			s.logger.Error("overview: spark", "device", dev.ID, "err", err)
			writeError(w, http.StatusInternalServerError, "Could not load reports.")
			return
		}
		view.Spark = sparkFromSeries(points)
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

func (s *Server) handleDeviceGet(w http.ResponseWriter, r *http.Request) {
	rangeKey := r.URL.Query().Get("range")
	if rangeKey == "" {
		rangeKey = "1h"
	}
	span, ok := seriesRanges[rangeKey]
	if !ok {
		writeError(w, http.StatusBadRequest, "range must be one of 15m, 1h, 6h, 24h, 7d, 30d")
		return
	}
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
	view, err := s.viewForDevice(r, *dev, settings, now)
	if err != nil {
		s.logger.Error("device: latest report", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load reports.")
		return
	}
	series, err := s.store.GetSeries(ctx, dev.ID, rangeKey, now-span, now)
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
		if unicode.IsControl(r) {
			return "", errors.New("Machine name cannot contain control characters.")
		}
	}
	return name, nil
}

func (s *Server) handleDevicePatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name             *string         `json:"name"`
		IntervalOverride json.RawMessage `json:"interval_override"`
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
	if name == nil && !intervalSet {
		writeError(w, http.StatusBadRequest, "Nothing to update.")
		return
	}
	ctx := r.Context()
	dev, err := s.store.UpdateDevice(ctx, r.PathValue("id"), name, intervalSet, override)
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
		if *req.RetentionDays < 1 || *req.RetentionDays > 365 {
			writeError(w, http.StatusBadRequest, "History retention must be between 1 and 365 days.")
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
	var req struct {
		Password string `json:"password"`
	}
	if err := readJSON(w, r, &req, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	now := s.now()
	key := remoteHost(r)
	if ok, wait := s.auth.limiter.allow(key, now); !ok {
		secs := int(math.Ceil(wait.Seconds()))
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeError(w, http.StatusTooManyRequests, "Too many attempts. Try again in "+humanWait(wait)+".")
		return
	}
	if !s.auth.CheckPassword(req.Password) {
		s.auth.limiter.fail(key, now)
		writeError(w, http.StatusUnauthorized, "Incorrect password.")
		return
	}
	s.auth.limiter.reset(key)
	token := s.auth.NewSession(now)
	s.auth.setSessionCookie(w, r, token, now.Add(sessionTTL), int(sessionTTL.Seconds()))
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

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max])
}

func (s *Server) handleEnroll(w http.ResponseWriter, r *http.Request) {
	key := bearerToken(r)
	if key == "" || !constantTimeEqual(key, s.cfg.AgentKey) {
		writeError(w, http.StatusUnauthorized, "Invalid enrollment key.")
		return
	}
	var req struct {
		Name         string `json:"name"`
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
	rawName := req.Name
	if strings.TrimSpace(rawName) == "" {
		rawName = req.Hostname
	}
	name, err := validateDeviceName(rawName)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		writeError(w, http.StatusInternalServerError, "Could not create a device token.")
		return
	}
	token := base64.RawURLEncoding.EncodeToString(tokenBytes)
	now := s.now().Unix()
	dev, err := s.store.EnrollDevice(r.Context(), EnrollMeta{
		Name:         name,
		TokenHash:    hashToken(token),
		Hostname:     truncateRunes(strings.TrimSpace(req.Hostname), 128),
		OS:           truncateRunes(strings.TrimSpace(req.OS), 128),
		Kernel:       truncateRunes(strings.TrimSpace(req.Kernel), 128),
		Arch:         truncateRunes(strings.TrimSpace(req.Arch), 32),
		AgentVersion: truncateRunes(strings.TrimSpace(req.AgentVersion), 32),
		LastIP:       requestIP(r),
		Now:          now,
	})
	if err != nil {
		s.logger.Error("enroll: store", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not enroll machine.")
		return
	}
	settings, err := s.store.GetSettings(r.Context())
	if err != nil {
		s.logger.Error("enroll: settings", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load settings.")
		return
	}
	eff := effectiveInterval(dev, settings)
	s.logger.Info("agent enrolled", "name", dev.Name, "id", dev.ID, "ip", requestIP(r))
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
		name := strings.TrimSpace(p.Name)
		if name == "" || p.PID <= 0 || p.PID > 1<<30 {
			continue
		}
		if p.CPU < 0 || math.IsNaN(p.CPU) || math.IsInf(p.CPU, 0) || p.CPU > 1e6 {
			p.CPU = 0
		}
		if p.Mem < 0 {
			p.Mem = 0
		}
		p.Name = truncateRunes(name, 64)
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
	dev, err := s.store.GetDeviceByTokenHash(ctx, hashToken(token))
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
	now := s.now().Unix()
	if err := s.store.SaveReport(ctx, dev.ID, requestIP(r), truncateRunes(strings.TrimSpace(in.AgentVersion), 32), in, now); err != nil {
		s.logger.Error("report: save", "device", dev.ID, "err", err)
		writeError(w, http.StatusInternalServerError, "Could not save report.")
		return
	}
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		s.logger.Error("report: settings", "err", err)
		writeError(w, http.StatusInternalServerError, "Could not load settings.")
		return
	}
	eff := effectiveInterval(*dev, settings)
	writeJSON(w, http.StatusOK, agentConfigResponse{
		OK:                  true,
		IntervalSeconds:     eff,
		OfflineAfterSeconds: int64(eff) * int64(settings.OfflineAfterMisses),
		ConfigVersion:       settings.ConfigVersion,
		ServerTime:          now,
	})
}
