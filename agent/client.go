package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Process struct {
	Name string  `json:"name"`
	PID  int     `json:"pid"`
	CPU  float64 `json:"cpu"`
	Mem  int64   `json:"mem"`
}

type Metrics struct {
	CPU       float64
	Mem       float64
	Disk      float64
	MemUsed   int64
	MemTotal  int64
	DiskUsed  int64
	DiskTotal int64
	Load1     float64
	Uptime    int64
	Cores     int
	TopCPU    []Process
	TopMem    []Process
}

type enrollRequest struct {
	Name         string `json:"name"`
	Hostname     string `json:"hostname"`
	OS           string `json:"os"`
	Kernel       string `json:"kernel"`
	Arch         string `json:"arch"`
	AgentVersion string `json:"agent_version"`
}

type reportPayload struct {
	CPU              float64   `json:"cpu"`
	Mem              float64   `json:"mem"`
	Disk             float64   `json:"disk"`
	MemUsed          int64     `json:"mem_used"`
	MemTotal         int64     `json:"mem_total"`
	DiskUsed         int64     `json:"disk_used"`
	DiskTotal        int64     `json:"disk_total"`
	Load1            float64   `json:"load1"`
	Uptime           int64     `json:"uptime"`
	Cores            int       `json:"cores"`
	TopCPU           []Process `json:"top_cpu"`
	TopMem           []Process `json:"top_mem"`
	ReportedInterval int       `json:"reported_interval"`
	AgentVersion     string    `json:"agent_version"`
}

func payloadFromMetrics(m Metrics, currentInterval int) reportPayload {
	topCPU := m.TopCPU
	if topCPU == nil {
		topCPU = []Process{}
	}
	topMem := m.TopMem
	if topMem == nil {
		topMem = []Process{}
	}
	return reportPayload{
		CPU:              m.CPU,
		Mem:              m.Mem,
		Disk:             m.Disk,
		MemUsed:          m.MemUsed,
		MemTotal:         m.MemTotal,
		DiskUsed:         m.DiskUsed,
		DiskTotal:        m.DiskTotal,
		Load1:            m.Load1,
		Uptime:           m.Uptime,
		Cores:            m.Cores,
		TopCPU:           topCPU,
		TopMem:           topMem,
		ReportedInterval: currentInterval,
		AgentVersion:     version,
	}
}

type agentConfig struct {
	OK                  bool   `json:"ok"`
	DeviceID            string `json:"device_id"`
	DeviceToken         string `json:"device_token"`
	Name                string `json:"name"`
	IntervalSeconds     int    `json:"interval_seconds"`
	OfflineAfterSeconds int64  `json:"offline_after_seconds"`
	ConfigVersion       int    `json:"config_version"`
	ServerTime          int64  `json:"server_time"`
}

type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("hub returned HTTP %d", e.Status)
}

type apiClient struct {
	baseURL string
	key     string
	version string
	http    *http.Client
}

func newAPIClient(baseURL, key, agentVersion string) *apiClient {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 2
	transport.MaxIdleConnsPerHost = 2
	transport.IdleConnTimeout = 90 * time.Second
	return &apiClient{
		baseURL: baseURL,
		key:     key,
		version: agentVersion,
		http: &http.Client{
			Timeout:   15 * time.Second,
			Transport: transport,
		},
	}
}

func (c *apiClient) enroll(ctx context.Context, meta enrollRequest) (agentConfig, error) {
	var out agentConfig
	err := c.do(ctx, http.MethodPost, "/api/agent/enroll", c.key, meta, &out)
	return out, err
}

func (c *apiClient) report(ctx context.Context, token string, payload reportPayload) (agentConfig, error) {
	var out agentConfig
	err := c.do(ctx, http.MethodPost, "/api/agent/report", token, payload, &out)
	return out, err
}

func (c *apiClient) do(ctx context.Context, method, path, bearer string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "vitals-agent/"+c.version)

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
	if err != nil {
		return fmt.Errorf("read hub response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := ""
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil {
			msg = e.Error
		}
		if msg == "" {
			msg = strings.TrimSpace(string(data))
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return &apiError{Status: resp.StatusCode, Message: msg}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode hub response: %w", err)
		}
	}
	return nil
}

func isAuthRefusal(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden)
}
