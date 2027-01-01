package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

var version = "0.1.0"

// operatorError marks failures that need a human to act (a revoked token, a
// used or invalid enrollment key, or a wrong hub URL). main exits with code 3
// for these, and the systemd unit does not restart on that code.
type operatorError struct{ msg string }

func (e *operatorError) Error() string { return e.msg }

func main() {
	cfg, err := loadConfig(os.Args[1:])
	if err != nil {
		if errors.Is(err, errHelp) {
			os.Exit(0)
		}
		fmt.Fprintf(os.Stderr, "vitals-agent: %v\n", err)
		os.Exit(2)
	}
	if cfg.ShowVer {
		fmt.Printf("vitals-agent %s\n", version)
		return
	}
	logger := newAgentLogger(os.Stderr)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, cfg, logger); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("agent stopped", "err", err)
		var oe *operatorError
		if errors.As(err, &oe) {
			os.Exit(3)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg Config, logger *agentLogger) error {
	client, err := newAPIClient(cfg.HubURL, cfg.Key, version)
	if err != nil {
		return err
	}

	st, err := loadState(cfg.StatePath)
	if err != nil {
		// A state file with unsafe permissions, a symlink, or corrupt contents
		// cannot be fixed by restarting the service: require an operator (exit 3)
		// instead of spinning in a systemd restart loop.
		return &operatorError{err.Error()}
	}
	if st != nil && st.HubURL != cfg.HubURL {
		logger.Info("hub URL changed; enrolling again", "old", st.HubURL, "new", cfg.HubURL)
		st = nil
	}
	if st == nil {
		logger.Info("enrolling agent", "hub", cfg.HubURL, "name", cfg.Name)
		enrolled, err := enrollWithRetry(ctx, client, cfg, logger)
		if err != nil {
			return err
		}
		if err := saveState(cfg.StatePath, enrolled); err != nil {
			return fmt.Errorf("save state: %w", err)
		}
		st = &enrolled
		logger.Info("enrolled", "name", st.Name, "id", st.DeviceID, "state", cfg.StatePath)
	}

	collector, err := newCollector()
	if err != nil {
		return err
	}

	interval := 0
	lastConfigVersion := -1
	retryBackoff := 5 * time.Second

	for {
		if ctx.Err() != nil {
			return nil
		}
		metrics, err := collector.Collect()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			logger.Warn("collect failed; retrying", "err", err)
			if !sleepCtx(ctx, 5*time.Second) {
				return nil
			}
			continue
		}

		resp, err := client.report(ctx, st.Token, payloadFromMetrics(metrics, interval))
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if isAuthRefusal(err) {
				return &operatorError{fmt.Sprintf("hub rejected this machine's credentials (%s). If the machine was removed, re-keyed, or the hub database was reset, generate a new install command in the dashboard and rerun the installer with the new enrollment key (manual installs: remove %s first)", err.Error(), cfg.StatePath)}
			}
			logger.Warn("report failed; will retry", "err", err, "retry_in", retryBackoff.String())
			if !sleepCtx(ctx, retryBackoff) {
				return nil
			}
			retryBackoff *= 2
			if retryBackoff > 30*time.Second {
				retryBackoff = 30 * time.Second
			}
			continue
		}
		retryBackoff = 5 * time.Second

		newInterval := resp.IntervalSeconds
		if newInterval < 1 {
			newInterval = 60
		}
		if newInterval > 86400 {
			newInterval = 86400
		}
		if resp.ConfigVersion != lastConfigVersion {
			if lastConfigVersion == -1 {
				logger.Info("connected", "device", st.Name, "id", st.DeviceID, "interval", strconv.Itoa(newInterval)+"s", "config_version", resp.ConfigVersion)
			} else {
				logger.Info("config updated from hub", "interval", strconv.Itoa(newInterval)+"s", "config_version", resp.ConfigVersion)
			}
			lastConfigVersion = resp.ConfigVersion
		}
		interval = newInterval
		if cfg.Once {
			return nil
		}
		if !sleepCtx(ctx, time.Duration(interval)*time.Second) {
			return nil
		}
	}
}

// enrollMeta builds the enrollment payload. Fields are truncated to the limits
// the hub stores so an unusually long value (for example a huge PRETTY_NAME in
// /etc/os-release) can never push the request past the hub's body limit, which
// would reject enrollment with a 400 error.
func enrollMeta(cfg Config) enrollRequest {
	host, _ := os.Hostname()
	return enrollRequest{
		Name:         cfg.Name,
		Hostname:     truncateRunes(strings.TrimSpace(host), 128),
		OS:           truncateRunes(strings.TrimSpace(osName()), 128),
		Kernel:       truncateRunes(strings.TrimSpace(kernelRelease()), 128),
		Arch:         truncateRunes(runtime.GOARCH, 32),
		AgentVersion: truncateRunes(version, 32),
	}
}

// truncateRunes shortens s to at most max runes without splitting a UTF-8
// sequence.
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

func enrollWithRetry(ctx context.Context, client *apiClient, cfg Config, logger *agentLogger) (State, error) {
	meta := enrollMeta(cfg)

	backoff := 5 * time.Second
	for {
		resp, err := client.enroll(ctx, meta)
		if err == nil {
			if resp.DeviceID == "" || resp.DeviceToken == "" {
				return State{}, errors.New("hub returned an incomplete enrollment response")
			}
			name := resp.Name
			if name == "" {
				name = cfg.Name
			}
			return State{HubURL: cfg.HubURL, DeviceID: resp.DeviceID, Token: resp.DeviceToken, Name: name}, nil
		}
		if ctx.Err() != nil {
			return State{}, ctx.Err()
		}
		var ae *apiError
		if errors.As(err, &ae) && (ae.Status == statusUnauthorized || ae.Status == statusForbidden || ae.Status == statusBadRequest || ae.Status == statusNotFound) {
			return State{}, &operatorError{fmt.Sprintf("enrollment was refused by the hub: %s. Enrollment keys are single-use, so generate a new install command in the dashboard and paste the new key (or check VITALS_URL)", ae.Message)}
		}
		logger.Warn("enrollment failed; retrying", "err", err, "retry_in", backoff.String())
		if !sleepCtx(ctx, backoff) {
			return State{}, ctx.Err()
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		d = time.Second
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func osName() string {
	name := osReleaseName()
	termux := os.Getenv("TERMUX_VERSION") != "" || strings.Contains(os.Getenv("PREFIX"), "com.termux")
	if termux && (name == "" || strings.Contains(strings.ToLower(name), "android")) {
		return "Android (Termux)"
	}
	if name == "" {
		return "Linux"
	}
	return name
}
