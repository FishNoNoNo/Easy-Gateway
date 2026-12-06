// Package logx configures structured logging and redacts secrets. Logs are JSON
// lines carrying a trace id when present.
package logx

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
)

type ctxKey struct{}

var levelVar = new(slog.LevelVar)

// TraceIDKey is the context key used to carry the trace id.
func TraceIDKey() any { return ctxKey{} }

// WithTraceID returns a context carrying the trace id.
func WithTraceID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// TraceID extracts the trace id from the context, or "".
func TraceID(ctx context.Context) string {
	if v, ok := ctx.Value(ctxKey{}).(string); ok {
		return v
	}
	return ""
}

// Setup installs a JSON slog handler at the given level.
func Setup(level string) *slog.Logger {
	lv, err := parseLevel(level)
	if err != nil {
		lv = slog.LevelInfo
	}
	levelVar.Set(lv)
	h := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level:       levelVar,
		ReplaceAttr: redact,
	})
	logger := slog.New(h)
	slog.SetDefault(logger)
	return logger
}

func parseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, nil
	}
}

// redact drops or masks attribute values whose keys look like secrets.
func redact(_ []string, a slog.Attr) slog.Attr {
	k := strings.ToLower(a.Key)
	switch {
	case strings.Contains(k, "authorization"), strings.Contains(k, "api_key"),
		strings.Contains(k, "apikey"), strings.Contains(k, "secret"),
		strings.Contains(k, "password"), strings.Contains(k, "token"):
		if a.Value.Kind() == slog.KindString && len(a.Value.String()) > 8 {
			return slog.String(a.Key, Mask(a.Value.String()))
		}
		return slog.String(a.Key, "[redacted]")
	}
	return a
}

// Mask renders prefix…suffix (first 6, last 4) for any secret-like string.
func Mask(s string) string {
	if len(s) <= 10 {
		return "***"
	}
	return s[:6] + "…" + s[len(s)-4:]
}

var samplesDropped atomic.Int64

// LogDropped counts dropped writes, for backpressure reporting.
func LogDropped() { samplesDropped.Add(1) }
