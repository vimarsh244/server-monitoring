package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"
)

var version = "0.1.0"

func main() {
	cfg, err := loadConfig(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		fmt.Fprintf(os.Stderr, "vitals-agent: %v\n", err)
		os.Exit(2)
	}
	if cfg.ShowVer {
		fmt.Printf("vitals-agent %s\n", version)
		return
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, cfg, logger); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("agent stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg Config, logger *slog.Logger) error {
	client := newAPIClient(cfg.HubURL, cfg.Key, version)

	st, err := loadState(cfg.StatePath)
	if err != nil {
		return err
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
			var ae *apiError
			if errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
				return fmt.Errorf("hub rejected this machine's token (%s). If the machine was removed or the hub database was reset, delete %s and restart the agent to enroll again", ae.Message, cfg.StatePath)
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
				logger.Info("connected", "device", st.Name, "id", st.DeviceID, "interval", fmt.Sprintf("%ds", newInterval), "config_version", resp.ConfigVersion)
			} else {
				logger.Info("config updated from hub", "interval", fmt.Sprintf("%ds", newInterval), "config_version", resp.ConfigVersion)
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

func enrollWithRetry(ctx context.Context, client *apiClient, cfg Config, logger *slog.Logger) (State, error) {
	meta := enrollRequest{
		Name:         cfg.Name,
		OS:           osName(),
		Kernel:       kernelRelease(),
		Arch:         runtime.GOARCH,
		AgentVersion: version,
	}
	meta.Hostname, _ = os.Hostname()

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
		if errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden || ae.Status == http.StatusBadRequest) {
			return State{}, fmt.Errorf("enrollment was refused by the hub: %s (check VITALS_KEY and VITALS_NAME)", ae.Message)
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
