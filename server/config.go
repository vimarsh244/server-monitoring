package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Config holds the hub's runtime configuration. Everything is set through
// environment variables so the container needs no config file.
type Config struct {
	Addr          string
	DBPath        string
	AdminPassword string
	AgentKey      string
	SessionSecret []byte // nil means "derive a key from the admin password"
	CookieSecure  string // "auto", "true" or "false"
	Version       string
}

func loadConfig() (Config, error) {
	admin := os.Getenv("ADMIN_PASSWORD")
	if admin == "" {
		return Config{}, errors.New("ADMIN_PASSWORD is required (set it to a password of at least 8 characters)")
	}
	if len(admin) < 8 {
		return Config{}, errors.New("ADMIN_PASSWORD must be at least 8 characters")
	}

	agentKey := os.Getenv("AGENT_KEY")
	if agentKey == "" {
		return Config{}, errors.New("AGENT_KEY is required (set it to a random secret of at least 16 characters)")
	}
	if len(agentKey) < 16 {
		return Config{}, errors.New("AGENT_KEY must be at least 16 characters")
	}

	port := envOr("PORT", "8080")
	if _, err := strconv.Atoi(port); err != nil {
		return Config{}, fmt.Errorf("PORT must be a number, got %q", port)
	}
	addr := envOr("LISTEN_ADDR", ":"+port)

	secure := strings.ToLower(envOr("COOKIE_SECURE", "auto"))
	switch secure {
	case "auto", "true", "false", "1", "0", "yes", "no":
	default:
		return Config{}, fmt.Errorf("COOKIE_SECURE must be auto, true or false, got %q", secure)
	}

	cfg := Config{
		Addr:          addr,
		DBPath:        envOr("VITALS_DB", "./data/vitals.db"),
		AdminPassword: admin,
		AgentKey:      agentKey,
		CookieSecure:  secure,
		Version:       version,
	}
	if s := os.Getenv("SESSION_SECRET"); s != "" {
		if len(s) < 16 {
			return Config{}, errors.New("SESSION_SECRET must be at least 16 characters when set")
		}
		cfg.SessionSecret = []byte(s)
	} else {
		// Derive a stable key from the admin password. Combined with the
		// password fingerprint in every signature, rotating ADMIN_PASSWORD
		// invalidates all existing sessions.
		h := sha256.Sum256([]byte("vitals-session-key\x00" + admin))
		cfg.SessionSecret = h[:]
	}
	return cfg, nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
