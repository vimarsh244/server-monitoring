package main

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"unicode/utf8"
)

// Minimal JSON encoding/decoding for the handful of fixed shapes the agent
// exchanges with the hub and stores in its state file. Pulling in
// encoding/json (and its reflection machinery) costs ~380 KB in the binary
// for code we only use on four fixed structs.

func appendJSONString(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c >= 0x80 {
			// JSON strings must be valid UTF-8. Process names read from /proc
			// can contain arbitrary bytes, so replace invalid sequences with
			// U+FFFD like encoding/json does instead of emitting broken JSON.
			r, size := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && size == 1 {
				dst = append(dst, s[start:i]...)
				dst = append(dst, 0xef, 0xbf, 0xbd) // U+FFFD replacement character
				i++
				start = i
				continue
			}
			i += size
			continue
		}
		if c >= 0x20 && c != '"' && c != '\\' {
			i++
			continue
		}
		dst = append(dst, s[start:i]...)
		switch c {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		default:
			dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
		}
		i++
		start = i
	}
	dst = append(dst, s[start:]...)
	return append(dst, '"')
}

func appendJSONFloat(dst []byte, v float64) ([]byte, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil, fmt.Errorf("cannot encode non-finite number %v", v)
	}
	abs := math.Abs(v)
	format := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	return strconv.AppendFloat(dst, v, format, -1, 64), nil
}

func appendProcess(dst []byte, p Process) ([]byte, error) {
	dst = append(dst, `{"name":`...)
	dst = appendJSONString(dst, p.Name)
	dst = append(dst, `,"pid":`...)
	dst = strconv.AppendInt(dst, int64(p.PID), 10)
	dst = append(dst, `,"cpu":`...)
	var err error
	dst, err = appendJSONFloat(dst, p.CPU)
	if err != nil {
		return nil, err
	}
	dst = append(dst, `,"mem":`...)
	dst = strconv.AppendInt(dst, p.Mem, 10)
	dst = append(dst, '}')
	return dst, nil
}

func encodeEnroll(meta enrollRequest) ([]byte, error) {
	dst := make([]byte, 0, 256)
	dst = append(dst, `{"name":`...)
	dst = appendJSONString(dst, meta.Name)
	dst = append(dst, `,"hostname":`...)
	dst = appendJSONString(dst, meta.Hostname)
	dst = append(dst, `,"os":`...)
	dst = appendJSONString(dst, meta.OS)
	dst = append(dst, `,"kernel":`...)
	dst = appendJSONString(dst, meta.Kernel)
	dst = append(dst, `,"arch":`...)
	dst = appendJSONString(dst, meta.Arch)
	dst = append(dst, `,"agent_version":`...)
	dst = appendJSONString(dst, meta.AgentVersion)
	dst = append(dst, '}')
	return dst, nil
}

func encodeReport(p reportPayload) ([]byte, error) {
	dst := make([]byte, 0, 1024)
	var err error
	appendFloatField := func(name string, v float64) {
		if err != nil {
			return
		}
		dst = append(dst, '"')
		dst = append(dst, name...)
		dst = append(dst, '"', ':')
		dst, err = appendJSONFloat(dst, v)
	}
	appendIntField := func(name string, v int64) {
		dst = append(dst, '"')
		dst = append(dst, name...)
		dst = append(dst, '"', ':')
		dst = strconv.AppendInt(dst, v, 10)
	}
	appendStringField := func(name, v string) {
		dst = append(dst, '"')
		dst = append(dst, name...)
		dst = append(dst, '"', ':')
		dst = appendJSONString(dst, v)
	}
	appendProcList := func(name string, list []Process) {
		if err != nil {
			return
		}
		dst = append(dst, '"')
		dst = append(dst, name...)
		dst = append(dst, '"', ':')
		if list == nil {
			dst = append(dst, "null"...)
			return
		}
		dst = append(dst, '[')
		for i, proc := range list {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst, err = appendProcess(dst, proc)
			if err != nil {
				return
			}
		}
		dst = append(dst, ']')
	}

	dst = append(dst, '{')
	appendFloatField("cpu", p.CPU)
	dst = append(dst, ',')
	appendFloatField("mem", p.Mem)
	dst = append(dst, ',')
	appendFloatField("disk", p.Disk)
	dst = append(dst, ',')
	appendIntField("mem_used", p.MemUsed)
	dst = append(dst, ',')
	appendIntField("mem_total", p.MemTotal)
	dst = append(dst, ',')
	appendIntField("disk_used", p.DiskUsed)
	dst = append(dst, ',')
	appendIntField("disk_total", p.DiskTotal)
	dst = append(dst, ',')
	appendFloatField("load1", p.Load1)
	dst = append(dst, ',')
	appendIntField("uptime", p.Uptime)
	dst = append(dst, ',')
	appendIntField("cores", int64(p.Cores))
	dst = append(dst, ',')
	appendProcList("top_cpu", p.TopCPU)
	dst = append(dst, ',')
	appendProcList("top_mem", p.TopMem)
	dst = append(dst, ',')
	appendIntField("reported_interval", int64(p.ReportedInterval))
	dst = append(dst, ',')
	appendStringField("agent_version", p.AgentVersion)
	dst = append(dst, '}')
	if err != nil {
		return nil, err
	}
	return dst, nil
}

func encodeState(st State) []byte {
	dst := make([]byte, 0, 256)
	dst = append(dst, "{\n  \"hub_url\": "...)
	dst = appendJSONString(dst, st.HubURL)
	dst = append(dst, ",\n  \"device_id\": "...)
	dst = appendJSONString(dst, st.DeviceID)
	dst = append(dst, ",\n  \"device_token\": "...)
	dst = appendJSONString(dst, st.Token)
	dst = append(dst, ",\n  \"name\": "...)
	dst = appendJSONString(dst, st.Name)
	dst = append(dst, "\n}"...)
	return dst
}

// --- decoder ---

const maxJSONDepth = 64

type jsonParser struct {
	data []byte
	pos  int
}

func (p *jsonParser) skipWS() {
	for p.pos < len(p.data) {
		switch p.data[p.pos] {
		case ' ', '\t', '\r', '\n':
			p.pos++
		default:
			return
		}
	}
}

func (p *jsonParser) parseString() (string, error) {
	if p.pos >= len(p.data) || p.data[p.pos] != '"' {
		return "", errors.New("expected JSON string")
	}
	p.pos++
	start := p.pos
	// Fast path for strings without escapes.
	for p.pos < len(p.data) {
		c := p.data[p.pos]
		if c == '"' {
			s := string(p.data[start:p.pos])
			p.pos++
			return s, nil
		}
		if c == '\\' {
			break
		}
		if c < 0x20 {
			return "", errors.New("control character in JSON string")
		}
		p.pos++
	}
	if p.pos >= len(p.data) {
		return "", errors.New("unterminated JSON string")
	}
	out := make([]byte, 0, p.pos-start+16)
	out = append(out, p.data[start:p.pos]...)
	for p.pos < len(p.data) {
		c := p.data[p.pos]
		p.pos++
		switch {
		case c == '"':
			return string(out), nil
		case c == '\\':
			if p.pos >= len(p.data) {
				return "", errors.New("unterminated JSON escape")
			}
			esc := p.data[p.pos]
			p.pos++
			switch esc {
			case '"', '\\', '/':
				out = append(out, esc)
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'u':
				r, err := p.parseHex4()
				if err != nil {
					return "", err
				}
				if r >= 0xd800 && r <= 0xdbff {
					// High surrogate: expect a following low surrogate.
					if p.pos+2 <= len(p.data) && p.data[p.pos] == '\\' && p.data[p.pos+1] == 'u' {
						p.pos += 2
						lo, err := p.parseHex4()
						if err != nil {
							return "", err
						}
						if lo >= 0xdc00 && lo <= 0xdfff {
							r = 0x10000 + (r-0xd800)<<10 + (lo - 0xdc00)
						} else {
							out = append(out, 0xef, 0xbf, 0xbd)
							r = lo
							if r >= 0xd800 && r <= 0xdfff {
								out = append(out, 0xef, 0xbf, 0xbd)
								continue
							}
						}
					} else {
						r = 0xfffd
					}
				} else if r >= 0xdc00 && r <= 0xdfff {
					r = 0xfffd
				}
				out = appendRune(out, rune(r))
			default:
				return "", errors.New("invalid JSON escape")
			}
		case c < 0x20:
			return "", errors.New("control character in JSON string")
		default:
			out = append(out, c)
		}
	}
	return "", errors.New("unterminated JSON string")
}

func (p *jsonParser) parseHex4() (uint32, error) {
	if p.pos+4 > len(p.data) {
		return 0, errors.New("truncated \\u escape")
	}
	var v uint32
	for i := 0; i < 4; i++ {
		c := p.data[p.pos+i]
		var d uint32
		switch {
		case c >= '0' && c <= '9':
			d = uint32(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint32(c - 'a' + 10)
		case c >= 'A' && c <= 'F':
			d = uint32(c - 'A' + 10)
		default:
			return 0, errors.New("invalid \\u escape")
		}
		v = v<<4 | d
	}
	p.pos += 4
	return v, nil
}

func appendRune(dst []byte, r rune) []byte {
	switch {
	case r < 0x80:
		return append(dst, byte(r))
	case r < 0x800:
		return append(dst, byte(0xc0|(r>>6)), byte(0x80|(r&0x3f)))
	case r < 0x10000:
		return append(dst, byte(0xe0|(r>>12)), byte(0x80|((r>>6)&0x3f)), byte(0x80|(r&0x3f)))
	default:
		return append(dst, byte(0xf0|(r>>18)), byte(0x80|((r>>12)&0x3f)), byte(0x80|((r>>6)&0x3f)), byte(0x80|(r&0x3f)))
	}
}

func (p *jsonParser) parseBool() (bool, error) {
	if p.pos+4 <= len(p.data) && string(p.data[p.pos:p.pos+4]) == "true" {
		p.pos += 4
		return true, nil
	}
	if p.pos+5 <= len(p.data) && string(p.data[p.pos:p.pos+5]) == "false" {
		p.pos += 5
		return false, nil
	}
	return false, errors.New("expected JSON boolean")
}

func (p *jsonParser) parseInt64() (int64, error) {
	start := p.pos
	if p.pos < len(p.data) && p.data[p.pos] == '-' {
		p.pos++
	}
	digits := 0
	for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
		p.pos++
		digits++
	}
	if digits == 0 {
		return 0, errors.New("expected JSON integer")
	}
	if p.pos < len(p.data) {
		switch p.data[p.pos] {
		case '.', 'e', 'E':
			return 0, errors.New("expected JSON integer, got fractional number")
		}
	}
	v, err := strconv.ParseInt(string(p.data[start:p.pos]), 10, 64)
	if err != nil {
		return 0, errors.New("JSON integer out of range")
	}
	return v, nil
}

func (p *jsonParser) parseNull() bool {
	if p.pos+4 <= len(p.data) && string(p.data[p.pos:p.pos+4]) == "null" {
		p.pos += 4
		return true
	}
	return false
}

func (p *jsonParser) skipValue(depth int) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting too deep")
	}
	p.skipWS()
	if p.pos >= len(p.data) {
		return errors.New("unexpected end of JSON")
	}
	switch p.data[p.pos] {
	case '"':
		_, err := p.parseString()
		return err
	case '{':
		p.pos++
		p.skipWS()
		if p.pos < len(p.data) && p.data[p.pos] == '}' {
			p.pos++
			return nil
		}
		for {
			p.skipWS()
			if _, err := p.parseString(); err != nil {
				return err
			}
			p.skipWS()
			if p.pos >= len(p.data) || p.data[p.pos] != ':' {
				return errors.New("expected ':' in JSON object")
			}
			p.pos++
			if err := p.skipValue(depth + 1); err != nil {
				return err
			}
			p.skipWS()
			if p.pos >= len(p.data) {
				return errors.New("unterminated JSON object")
			}
			switch p.data[p.pos] {
			case ',':
				p.pos++
			case '}':
				p.pos++
				return nil
			default:
				return errors.New("expected ',' or '}' in JSON object")
			}
		}
	case '[':
		p.pos++
		p.skipWS()
		if p.pos < len(p.data) && p.data[p.pos] == ']' {
			p.pos++
			return nil
		}
		for {
			if err := p.skipValue(depth + 1); err != nil {
				return err
			}
			p.skipWS()
			if p.pos >= len(p.data) {
				return errors.New("unterminated JSON array")
			}
			switch p.data[p.pos] {
			case ',':
				p.pos++
			case ']':
				p.pos++
				return nil
			default:
				return errors.New("expected ',' or ']' in JSON array")
			}
		}
	case 't', 'f':
		_, err := p.parseBool()
		return err
	case 'n':
		if p.parseNull() {
			return nil
		}
		return errors.New("invalid JSON literal")
	default:
		// Validate a JSON number.
		start := p.pos
		if p.data[p.pos] == '-' {
			p.pos++
		}
		if p.pos >= len(p.data) || p.data[p.pos] < '0' || p.data[p.pos] > '9' {
			return errors.New("invalid JSON value")
		}
		if p.data[p.pos] == '0' {
			p.pos++
		} else {
			for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
				p.pos++
			}
		}
		if p.pos < len(p.data) && p.data[p.pos] == '.' {
			p.pos++
			d := 0
			for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
				p.pos++
				d++
			}
			if d == 0 {
				return errors.New("invalid JSON number")
			}
		}
		if p.pos < len(p.data) && (p.data[p.pos] == 'e' || p.data[p.pos] == 'E') {
			p.pos++
			if p.pos < len(p.data) && (p.data[p.pos] == '+' || p.data[p.pos] == '-') {
				p.pos++
			}
			d := 0
			for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
				p.pos++
				d++
			}
			if d == 0 {
				return errors.New("invalid JSON number")
			}
		}
		if p.pos == start {
			return errors.New("invalid JSON value")
		}
		return nil
	}
}

// parseObject iterates the members of a top-level JSON object and calls fn
// with the raw value position for each key. fn must consume the value.
func (p *jsonParser) parseObject(fn func(key string, depth int) error) error {
	p.skipWS()
	if p.pos >= len(p.data) || p.data[p.pos] != '{' {
		return errors.New("expected JSON object")
	}
	p.pos++
	p.skipWS()
	if p.pos < len(p.data) && p.data[p.pos] == '}' {
		p.pos++
		return p.finish()
	}
	for {
		p.skipWS()
		key, err := p.parseString()
		if err != nil {
			return err
		}
		p.skipWS()
		if p.pos >= len(p.data) || p.data[p.pos] != ':' {
			return errors.New("expected ':' in JSON object")
		}
		p.pos++
		p.skipWS()
		if err := fn(key, 1); err != nil {
			return err
		}
		p.skipWS()
		if p.pos >= len(p.data) {
			return errors.New("unterminated JSON object")
		}
		switch p.data[p.pos] {
		case ',':
			p.pos++
		case '}':
			p.pos++
			return p.finish()
		default:
			return errors.New("expected ',' or '}' in JSON object")
		}
	}
}

func (p *jsonParser) finish() error {
	p.skipWS()
	if p.pos != len(p.data) {
		return errors.New("unexpected trailing data after JSON value")
	}
	return nil
}

func (p *jsonParser) stringOrNull(out *string) error {
	if p.parseNull() {
		return nil
	}
	if p.pos >= len(p.data) || p.data[p.pos] != '"' {
		return errors.New("expected JSON string")
	}
	s, err := p.parseString()
	if err != nil {
		return err
	}
	*out = s
	return nil
}

func (p *jsonParser) nullThenBool(out *bool) error {
	if p.parseNull() {
		return nil
	}
	v, err := p.parseBool()
	if err != nil {
		return fmt.Errorf("expected boolean for field: %w", err)
	}
	*out = v
	return nil
}

func (p *jsonParser) int64OrNull() (int64, error) {
	if p.parseNull() {
		return 0, nil
	}
	v, err := p.parseInt64()
	if err != nil {
		return 0, err
	}
	return v, nil
}

func decodeAgentConfig(data []byte) (agentConfig, error) {
	var out agentConfig
	p := &jsonParser{data: data}
	err := p.parseObject(func(key string, depth int) error {
		var err error
		switch key {
		case "ok":
			err = p.nullThenBool(&out.OK)
		case "device_id":
			err = p.stringOrNull(&out.DeviceID)
		case "device_token":
			err = p.stringOrNull(&out.DeviceToken)
		case "name":
			err = p.stringOrNull(&out.Name)
		case "interval_seconds":
			var v int64
			v, err = p.int64OrNull()
			out.IntervalSeconds = int(v)
		case "offline_after_seconds":
			out.OfflineAfterSeconds, err = p.int64OrNull()
		case "config_version":
			var v int64
			v, err = p.int64OrNull()
			out.ConfigVersion = int(v)
		case "server_time":
			out.ServerTime, err = p.int64OrNull()
		default:
			err = p.skipValue(depth)
		}
		return err
	})
	if err != nil {
		return agentConfig{}, err
	}
	return out, nil
}

func decodeErrorField(data []byte) string {
	var msg string
	p := &jsonParser{data: data}
	err := p.parseObject(func(key string, depth int) error {
		if key == "error" {
			return p.stringOrNull(&msg)
		}
		return p.skipValue(depth)
	})
	if err != nil {
		return ""
	}
	return msg
}

func decodeState(data []byte) (State, error) {
	var st State
	p := &jsonParser{data: data}
	err := p.parseObject(func(key string, depth int) error {
		switch key {
		case "hub_url":
			return p.stringOrNull(&st.HubURL)
		case "device_id":
			return p.stringOrNull(&st.DeviceID)
		case "device_token":
			return p.stringOrNull(&st.Token)
		case "name":
			return p.stringOrNull(&st.Name)
		default:
			return p.skipValue(depth)
		}
	})
	if err != nil {
		return State{}, err
	}
	return st, nil
}
