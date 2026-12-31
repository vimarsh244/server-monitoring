package main

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestInstallScriptRejectsInsecureURLs makes sure the plain-HTTP loopback
// exemption cannot be abused with host suffixes, userinfo, queries/fragments
// or malformed IPv6 literals. These URLs must be rejected before any download.
func TestInstallScriptRejectsInsecureURLs(t *testing.T) {
	cases := []struct {
		name string
		url  string
		want string
	}{
		{"loopback prefix with remote suffix", "http://127.evil.example", "refusing to install over plain HTTP"},
		{"loopback prefix dot remote suffix", "http://127.0.0.1.evil.example", "refusing to install over plain HTTP"},
		{"localhost suffix", "http://localhost.evil.example", "refusing to install over plain HTTP"},
		{"fragment hides at-sign", "http://evil.example#@127.0.0.1", "must not contain a query or fragment"},
		{"query hides at-sign", "http://evil.example?x=@127.0.0.1", "must not contain a query or fragment"},
		{"userinfo", "http://evil.example@127.0.0.1", "must not include credentials"},
		{"mapped ipv6 not loopback", "http://[::ffff:127.0.0.1]", "refusing to install over plain HTTP"},
		{"unbracketed ipv6 with port", "http://2001:db8::1", "wrapped in brackets"},
		{"malformed ipv6", "http://[::1", "invalid IPv6 host"},
		{"junk after ipv6", "http://[::1]evil.example", "invalid host in hub URL"},
		{"empty port", "http://127.0.0.1:", "invalid port"},
		{"non-numeric port", "http://127.0.0.1:abc", "invalid port"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", "web/install.sh", tc.url)
			cmd.Env = append(os.Environ(),
				"VITALS_KEY=vtl_dummy",
				"VITALS_ALLOW_INSECURE=0",
			)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("installer accepted %q; output:\n%s", tc.url, out)
			}
			if ctx.Err() != nil {
				t.Fatalf("installer hung on %q (timeout); output:\n%s", tc.url, out)
			}
			if strings.Contains(string(out), "Downloading ") {
				t.Fatalf("installer started downloading for %q; output:\n%s", tc.url, out)
			}
			if !strings.Contains(string(out), tc.want) {
				t.Fatalf("installer output for %q = %q, want substring %q", tc.url, out, tc.want)
			}
		})
	}
}
