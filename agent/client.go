package main

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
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

// Report values are bounded to the same ranges the hub accepts, so a single
// bad reading (for example a non-finite float from a broken /proc source) can
// never make encodeReport fail or the hub reject every report.
const (
	maxReportBytes = int64(1) << 60
	maxReportCores = 4096
	maxReportLoad  = 1e9
)

func finiteOrZero(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func clampPercent(v float64) float64 {
	v = finiteOrZero(v)
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func clampBytes(v int64) int64 {
	if v < 0 {
		return 0
	}
	if v > maxReportBytes {
		return maxReportBytes
	}
	return v
}

// finiteProcesses returns list with non-finite or negative CPU values zeroed.
// It returns list unchanged (no allocation) in the normal case.
func finiteProcesses(list []Process) []Process {
	if list == nil {
		return []Process{}
	}
	dirty := false
	for _, p := range list {
		if math.IsNaN(p.CPU) || math.IsInf(p.CPU, 0) || p.CPU < 0 {
			dirty = true
			break
		}
	}
	if !dirty {
		return list
	}
	out := make([]Process, len(list))
	for i, p := range list {
		if p.CPU < 0 || math.IsNaN(p.CPU) || math.IsInf(p.CPU, 0) {
			p.CPU = 0
		}
		out[i] = p
	}
	return out
}

func payloadFromMetrics(m Metrics, currentInterval int) reportPayload {
	topCPU := finiteProcesses(m.TopCPU)
	topMem := finiteProcesses(m.TopMem)
	load1 := finiteOrZero(m.Load1)
	if load1 < 0 {
		load1 = 0
	}
	if load1 > maxReportLoad {
		load1 = maxReportLoad
	}
	uptime := m.Uptime
	if uptime < 0 {
		uptime = 0
	}
	if uptime > maxReportBytes {
		uptime = maxReportBytes
	}
	cores := m.Cores
	if cores < 0 {
		cores = 0
	}
	if cores > maxReportCores {
		cores = maxReportCores
	}
	return reportPayload{
		CPU:              clampPercent(m.CPU),
		Mem:              clampPercent(m.Mem),
		Disk:             clampPercent(m.Disk),
		MemUsed:          clampBytes(m.MemUsed),
		MemTotal:         clampBytes(m.MemTotal),
		DiskUsed:         clampBytes(m.DiskUsed),
		DiskTotal:        clampBytes(m.DiskTotal),
		Load1:            load1,
		Uptime:           uptime,
		Cores:            cores,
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

	proxyOnce sync.Once
	proxies   *proxyEnv
	proxyErr  error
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

// proxyEnv returns the process proxy configuration, parsed once per client.
// Environment variables are fixed for the lifetime of the agent process and
// re-parsing NO_PROXY on every report is wasted work.
func (c *apiClient) proxyEnv() (*proxyEnv, error) {
	c.proxyOnce.Do(func() {
		c.proxies, c.proxyErr = loadProxyEnv()
	})
	return c.proxies, c.proxyErr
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
