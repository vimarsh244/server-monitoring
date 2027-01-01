package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode"
)

// Config holds the hub's runtime configuration. Everything is set through
// environment variables so the container needs no config file.
type Config struct {
	Addr          string
	DBPath        string
	AdminPassword string
	CookieSecure  string // "auto", "true" or "false"
	TrustProxy    string // "auto", "true" or "false"
	Version       string
}

const minAdminPasswordLength = 12

func loadConfig() (Config, error) {
	admin := os.Getenv("ADMIN_PASSWORD")
	if admin == "" {
		return Config{}, errors.New("ADMIN_PASSWORD is required (set it to a password of at least 12 characters)")
	}
	if len(admin) < minAdminPasswordLength {
		return Config{}, fmt.Errorf("ADMIN_PASSWORD must be at least %d characters", minAdminPasswordLength)
	}
	if isPlaceholderSecret(admin) {
		return Config{}, errors.New("ADMIN_PASSWORD still looks like an example value; generate a real password (for example: openssl rand -base64 24)")
	}

	port := envOr("PORT", "8080")
	if _, err := strconv.Atoi(port); err != nil {
		return Config{}, fmt.Errorf("PORT must be a number, got %q", port)
	}
	addr := envOr("LISTEN_ADDR", ":"+port)

	secure := strings.ToLower(envOr("COOKIE_SECURE", "auto"))
	if !validToggle(secure) {
		return Config{}, fmt.Errorf("COOKIE_SECURE must be auto, true or false, got %q", secure)
	}
	trustProxy := strings.ToLower(envOr("TRUST_PROXY", "auto"))
	if !validToggle(trustProxy) {
		return Config{}, fmt.Errorf("TRUST_PROXY must be auto, true or false, got %q", trustProxy)
	}

	return Config{
		Addr:          addr,
		DBPath:        envOr("VITALS_DB", "./data/vitals.db"),
		AdminPassword: admin,
		CookieSecure:  secure,
		TrustProxy:    trustProxy,
		Version:       version,
	}, nil
}

func validToggle(v string) bool {
	switch v {
	case "auto", "true", "false", "1", "0", "yes", "no":
		return true
	}
	return false
}

// isPlaceholderSecret rejects the obvious example values people copy from
// documentation so a copy-without-edit deployment cannot go live with a
// publicly known password.
func isPlaceholderSecret(s string) bool {
	v := strings.ToLower(strings.TrimSpace(s))
	for _, marker := range []string{"change-me", "changeme", "replace-me", "your-password", "your_password", "example-password"} {
		if strings.Contains(v, marker) {
			return true
		}
	}
	switch v {
	case "password", "admin", "admin123", "password123", "secret", "letmein":
		return true
	}
	// Reject obvious weak stems with only digits or punctuation appended
	// (password1234, admin-2026, ...), while allowing real passphrases that
	// contain more words after the stem.
	for _, stem := range []string{"password", "passw0rd", "admin", "administrator", "letmein", "welcome", "qwerty", "secret", "vitals"} {
		if !strings.HasPrefix(v, stem) {
			continue
		}
		weak := true
		for _, r := range v[len(stem):] {
			if unicode.IsLetter(r) {
				weak = false
				break
			}
		}
		if weak {
			return true
		}
	}
	return false
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
