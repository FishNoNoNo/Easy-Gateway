package billing

import (
	"io"
	"log/slog"
	"time"
)

func testLogger(t interface{ Fatalf(string, ...any) }) *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func timeNowDay() string { return time.Now().UTC().Format("20060102") }
