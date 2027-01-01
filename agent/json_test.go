package main

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEncodeEnrollMatchesStdlib(t *testing.T) {
	meta := enrollRequest{
		Name:         `web "01" <prod> & café`,
		Hostname:     "web-01.example.com",
		OS:           "Ubuntu 26.04 LTS\n\\ /",
		Kernel:       "7.0.0-56-generic",
		Arch:         "amd64",
		AgentVersion: "0.1.0",
	}
	got, err := encodeEnroll(meta)
	if err != nil {
		t.Fatal(err)
	}
	var decoded enrollRequest
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("encoded JSON is invalid: %v\n%s", err, got)
	}
	if decoded != meta {
		t.Fatalf("roundtrip mismatch: got %+v want %+v", decoded, meta)
	}
}

func TestEncodeReportMatchesStdlib(t *testing.T) {
	payload := reportPayload{
		CPU:              12.5,
		Mem:              47.25,
		Disk:             63.1,
		MemUsed:          123456789,
		MemTotal:         987654321,
		DiskUsed:         1111111111,
		DiskTotal:        2222222222,
		Load1:            1.23,
		Uptime:           86400,
		Cores:            8,
		TopCPU:           []Process{{Name: "systemd", PID: 1, CPU: 0.5, Mem: 4096}, {Name: `p"q\z`, PID: 42, CPU: 99.99, Mem: 1024}},
		TopMem:           []Process{{Name: "postgres", PID: 700, CPU: 2.25, Mem: 999999}},
		ReportedInterval: 30,
		AgentVersion:     "0.1.0",
	}
	got, err := encodeReport(payload)
	if err != nil {
		t.Fatal(err)
	}
	var decoded reportPayload
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("encoded JSON is invalid: %v\n%s", err, got)
	}
	if len(decoded.TopCPU) != 2 || decoded.TopCPU[1].Name != `p"q\z` || decoded.TopCPU[1].CPU != 99.99 {
		t.Fatalf("unexpected decoded process list: %+v", decoded.TopCPU)
	}
	if decoded.CPU != payload.CPU || decoded.MemTotal != payload.MemTotal || decoded.ReportedInterval != 30 {
		t.Fatalf("decoded payload mismatch: %+v", decoded)
	}

	// nil slices must still encode as null like encoding/json, while
	// payloadFromMetrics fills them with empty arrays for the hub.
	payload.TopCPU = nil
	payload.TopMem = nil
	got, err = encodeReport(payload)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"top_cpu":null`) || !strings.Contains(string(got), `"top_mem":null`) {
		t.Fatalf("nil slices should encode as null: %s", got)
	}

	topCPU := payloadFromMetrics(Metrics{CPU: 1.5}, 15)
	if topCPU.TopCPU == nil || topCPU.TopMem == nil || topCPU.ReportedInterval != 15 || topCPU.AgentVersion != version {
		t.Fatalf("payloadFromMetrics did not normalize payload: %+v", topCPU)
	}
}

func TestAppendJSONStringInvalidUTF8(t *testing.T) {
	// Process names from /proc can contain arbitrary bytes; the encoder must
	// still produce valid UTF-8 JSON, matching encoding/json's replacement.
	raw := "ok\xff\xfeend\xc3"
	got := appendJSONString(nil, raw)
	if !utf8.Valid(got) {
		t.Fatalf("encoded string is not valid UTF-8: %q", got)
	}
	var decoded string
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("encoded string is not valid JSON (%q): %v", got, err)
	}
	std, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var want string
	if err := json.Unmarshal(std, &want); err != nil {
		t.Fatal(err)
	}
	if decoded != want {
		t.Fatalf("decoded %q, want %q", decoded, want)
	}
	// Note: encoding/json has used both a literal U+FFFD and a \ufffd escape
	// across Go releases; only the decoded value is part of the contract.

	payload := reportPayload{TopCPU: []Process{{Name: raw, PID: 1, CPU: 1}}, TopMem: []Process{}}
	out, err := encodeReport(payload)
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.Valid(out) {
		t.Fatalf("report with invalid UTF-8 name is not valid UTF-8: %q", out)
	}
	var back reportPayload
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatalf("report JSON invalid: %v", err)
	}
	if len(back.TopCPU) != 1 || back.TopCPU[0].Name != want {
		t.Fatalf("process name decoded as %q, want %q", back.TopCPU[0].Name, want)
	}
}

func TestEncodeFloatNonFinite(t *testing.T) {
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := encodeReport(reportPayload{CPU: v}); err == nil {
			t.Fatalf("expected error for %v", v)
		}
	}
	// A range of finite floats must produce valid JSON with the same value.
	for _, v := range []float64{0, -0.0, 1, -1, 0.1, 1e-7, 1e21, 1e-300, 123456789.125} {
		b, err := appendJSONFloat(nil, v)
		if err != nil {
			t.Fatal(err)
		}
		var got float64
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatalf("invalid JSON float %v -> %q: %v", v, b, err)
		}
		if got != v && !(v == 0 && got == 0) {
			t.Fatalf("float roundtrip %v -> %q -> %v", v, b, got)
		}
	}
}

func TestDecodeAgentConfig(t *testing.T) {
	body := []byte(`{
		"ok": true,
		"device_id": "dev-123",
		"device_token": "tok-\u0041\u00e9\ud83d\ude00",
		"name": "web \"01\"\n",
		"interval_seconds": 30,
		"offline_after_seconds": 180,
		"config_version": 7,
		"server_time": 1767225600,
		"unknown": {"nested": [1, 2.5, -3e4, true, false, null, "x"]},
		"extra_array": []
	}`)
	want := agentConfig{
		OK:                  true,
		DeviceID:            "dev-123",
		DeviceToken:         "tok-Aé😀",
		Name:                "web \"01\"\n",
		IntervalSeconds:     30,
		OfflineAfterSeconds: 180,
		ConfigVersion:       7,
		ServerTime:          1767225600,
	}
	got, err := decodeAgentConfig(body)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}

	// Same payload decoded by encoding/json must agree.
	var std agentConfig
	if err := json.Unmarshal(body, &std); err != nil {
		t.Fatal(err)
	}
	if std != got {
		t.Fatalf("stdlib disagree: std=%+v custom=%+v", std, got)
	}
}

func TestDecodeAgentConfigNullsAndErrors(t *testing.T) {
	got, err := decodeAgentConfig([]byte(`{"ok":null,"device_id":null,"interval_seconds":null,"config_version":3}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.OK || got.DeviceID != "" || got.IntervalSeconds != 0 || got.ConfigVersion != 3 {
		t.Fatalf("unexpected null handling: %+v", got)
	}

	bad := []string{
		``,
		`[]`,
		`{`,
		`{"device_id": 123}`,
		`{"ok": "yes"}`,
		`{"interval_seconds": 1.5}`,
		`{"interval_seconds": 1e3}`,
		`{"interval_seconds": "30"}`,
		`{"device_id": "x"} trailing`,
		`{"device_id": "unterminated}`,
		`{"name": "\q"}`,
		`{"name": "bad ` + "\x01" + ` control"}`,
		`{"unknown": [1, 2}`,
		`{"unknown": tru}`,
		strings.Repeat(`{"x":`, 100) + `1` + strings.Repeat(`}`, 100),
	}
	for _, body := range bad {
		if _, err := decodeAgentConfig([]byte(body)); err == nil {
			t.Fatalf("expected error for %q", body)
		}
	}
}

func TestDecodeErrorField(t *testing.T) {
	cases := []struct {
		body string
		want string
	}{
		{`{"error":"Invalid device token"}`, "Invalid device token"},
		{`{"error":"line\nbreak \"quoted\" \u00e9"}`, "line\nbreak \"quoted\" é"},
		{`{"other":"x","error":"nested"}`, "nested"},
		{`{"error":123}`, ""},
		{`not json`, ""},
		{`{"error":"x"} extra`, ""},
		{`[]`, ""},
	}
	for _, tc := range cases {
		if got := decodeErrorField([]byte(tc.body)); got != tc.want {
			t.Fatalf("decodeErrorField(%q) = %q, want %q", tc.body, got, tc.want)
		}
	}
}

func TestDecodeStateCompatibility(t *testing.T) {
	// A state file written by the previous encoding/json.MarshalIndent
	// implementation (including escaped unicode and unknown fields).
	data := []byte("{\n  \"hub_url\": \"https://mon.example.com\",\n  \"device_id\": \"abc\\u003c123\",\n  \"device_token\": \"secret\\\"token\",\n  \"name\": \"vm\\u00e9\",\n  \"legacy\": true\n}\n")
	got, err := decodeState(data)
	if err != nil {
		t.Fatal(err)
	}
	want := State{HubURL: "https://mon.example.com", DeviceID: "abc<123", Token: "secret\"token", Name: "vmé"}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
	if _, err := decodeState([]byte(`{"device_id": 5}`)); err == nil {
		t.Fatal("wrong state field type should error")
	}
	if _, err := decodeState([]byte(`{broken`)); err == nil {
		t.Fatal("broken state should error")
	}

	// encodeState output must be valid JSON with the same fields and
	// reparse via both our decoder and encoding/json.
	st := State{HubURL: "https://mon.example.com", DeviceID: "a\"b", Token: "tok\n", Name: "café"}
	encoded := encodeState(st)
	var std map[string]string
	if err := json.Unmarshal(encoded, &std); err != nil {
		t.Fatalf("encodeState produced invalid JSON: %v\n%s", err, encoded)
	}
	if std["hub_url"] != st.HubURL || std["device_id"] != st.DeviceID || std["device_token"] != st.Token || std["name"] != st.Name {
		t.Fatalf("unexpected encoded state: %s", encoded)
	}
	back, err := decodeState(encoded)
	if err != nil || back != st {
		t.Fatalf("roundtrip state: %+v err=%v", back, err)
	}
}

func BenchmarkEncodeReport(b *testing.B) {
	payload := reportPayload{
		CPU: 12.5, Mem: 47.25, Disk: 63.1, MemUsed: 123456789, MemTotal: 987654321,
		DiskUsed: 1111111111, DiskTotal: 2222222222, Load1: 1.23, Uptime: 86400, Cores: 8,
		TopCPU:           []Process{{Name: "systemd", PID: 1, CPU: 0.5, Mem: 4096}, {Name: "postgres", PID: 42, CPU: 2.5, Mem: 8192}},
		TopMem:           []Process{{Name: "postgres", PID: 42, CPU: 2.5, Mem: 8192}, {Name: "systemd", PID: 1, CPU: 0.5, Mem: 4096}},
		ReportedInterval: 30, AgentVersion: "0.1.0",
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := encodeReport(payload); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeAgentConfig(b *testing.B) {
	data := []byte(`{"ok":true,"device_id":"dev-1","device_token":"tok-1","name":"web-1","interval_seconds":30,"offline_after_seconds":180,"config_version":4,"server_time":123}`)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := decodeAgentConfig(data); err != nil {
			b.Fatal(err)
		}
	}
}
