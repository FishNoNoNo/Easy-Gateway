package logx

import (
	"context"
	"testing"
)

func TestMask(t *testing.T) {
	if got := Mask("sk-1234567890abcdef"); got != "sk-123…cdef" {
		t.Fatalf("got %q", got)
	}
	if got := Mask("short"); got != "***" {
		t.Fatalf("got %q", got)
	}
}

func TestTraceIDRoundTrip(t *testing.T) {
	ctx := WithTraceID(context.Background(), "abc")
	if got := TraceID(ctx); got != "abc" {
		t.Fatalf("got %q", got)
	}
	if got := TraceID(context.Background()); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
}
