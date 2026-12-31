package main

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
)

const (
	statusBadRequest   = 400
	statusUnauthorized = 401
	statusForbidden    = 403
	statusNotFound     = 404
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
	endpoint *hubEndpoint
	key      string
	version  string
	rootCAs  *x509.CertPool // nil uses the system root pool; tests inject a pool
}

func newAPIClient(baseURL, key, agentVersion string) (*apiClient, error) {
	ep, _, err := parseEndpoint(baseURL, false)
	if err != nil {
		return nil, fmt.Errorf("invalid hub URL %q: %w", baseURL, err)
	}
	return &apiClient{
		endpoint: ep,
		key:      key,
		version:  agentVersion,
	}, nil
}

func (c *apiClient) enroll(ctx context.Context, meta enrollRequest) (agentConfig, error) {
	payload, err := encodeEnroll(meta)
	if err != nil {
		return agentConfig{}, err
	}
	data, err := c.do(ctx, "POST", "/api/agent/enroll", c.key, payload)
	if err != nil {
		return agentConfig{}, err
	}
	out, err := decodeAgentConfig(data)
	if err != nil {
		return agentConfig{}, fmt.Errorf("decode hub response: %w", err)
	}
	return out, nil
}

func (c *apiClient) report(ctx context.Context, token string, payload reportPayload) (agentConfig, error) {
	body, err := encodeReport(payload)
	if err != nil {
		return agentConfig{}, err
	}
	data, err := c.do(ctx, "POST", "/api/agent/report", token, body)
	if err != nil {
		return agentConfig{}, err
	}
	out, err := decodeAgentConfig(data)
	if err != nil {
		return agentConfig{}, fmt.Errorf("decode hub response: %w", err)
	}
	return out, nil
}

func (c *apiClient) do(ctx context.Context, method, path, bearer string, payload []byte) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, clientTimeout)
	defer cancel()
	status, data, err := c.roundTrip(reqCtx, method, path, bearer, payload)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		msg := decodeErrorField(data)
		if msg == "" {
			msg = strings.TrimSpace(string(data))
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, &apiError{Status: status, Message: msg}
	}
	return data, nil
}

func isAuthRefusal(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && (ae.Status == statusUnauthorized || ae.Status == statusForbidden)
}
