package main

import (
	"io"
	"os"
	"strconv"
	"time"
)

// agentLogger is a tiny structured stderr logger. The agent logs a handful of
// lines per hour, so log/slog (~60 KB with fmt/reflect helpers) is overkill.
type agentLogger struct {
	w io.Writer
}

func newAgentLogger(w io.Writer) *agentLogger {
	if w == nil {
		w = os.Stderr
	}
	return &agentLogger{w: w}
}

func (l *agentLogger) Info(msg string, args ...any)  { l.log("INFO", msg, args) }
func (l *agentLogger) Warn(msg string, args ...any)  { l.log("WARN", msg, args) }
func (l *agentLogger) Error(msg string, args ...any) { l.log("ERROR", msg, args) }

func (l *agentLogger) log(level, msg string, args []any) {
	line := make([]byte, 0, 128)
	line = append(line, "time="...)
	line = append(line, time.Now().Format(time.RFC3339)...)
	line = append(line, " level="...)
	line = append(line, level...)
	line = append(line, " msg="...)
	line = appendLogString(line, msg)
	for i := 0; i+1 < len(args); i += 2 {
		key, ok := args[i].(string)
		if !ok {
			key = "key"
		}
		line = append(line, ' ')
		line = appendLogKey(line, key)
		line = append(line, '=')
		line = appendLogValue(line, args[i+1])
	}
	line = append(line, '\n')
	_, _ = l.w.Write(line)
}

func logNeedsQuote(s string) bool {
	if s == "" {
		return true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c == '=' || c == '"' || c >= 0x7f {
			return true
		}
	}
	return false
}

func appendLogString(dst []byte, s string) []byte {
	if logNeedsQuote(s) {
		return append(dst, strconv.Quote(s)...)
	}
	return append(dst, s...)
}

func appendLogKey(dst []byte, key string) []byte {
	if logNeedsQuote(key) || key == "time" || key == "level" || key == "msg" {
		return append(dst, strconv.Quote(key)...)
	}
	return append(dst, key...)
}

func appendLogValue(dst []byte, v any) []byte {
	switch x := v.(type) {
	case nil:
		return append(dst, "<nil>"...)
	case string:
		return appendLogString(dst, x)
	case error:
		return appendLogString(dst, x.Error())
	case time.Duration:
		return append(dst, x.String()...)
	case int:
		return strconv.AppendInt(dst, int64(x), 10)
	case int64:
		return strconv.AppendInt(dst, x, 10)
	case bool:
		return strconv.AppendBool(dst, x)
	case float64:
		return strconv.AppendFloat(dst, x, 'g', -1, 64)
	default:
		return appendLogString(dst, "<unsupported>")
	}
}
