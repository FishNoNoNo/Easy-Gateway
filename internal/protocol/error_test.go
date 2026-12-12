package protocol

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRecordBodyKeepsTextVerbatim(t *testing.T) {
	const page = "<html><body>502 Bad Gateway</body></html>"
	if got := RecordBody([]byte(page)); got != page {
		t.Fatalf("body altered: %q", got)
	}
	if got := RecordBody(nil); got != "" {
		t.Fatalf("empty body = %q", got)
	}
}

func TestRecordBodyCapsLongBodies(t *testing.T) {
	long := strings.Repeat("a", MaxRecordedBody+100)
	if got := RecordBody([]byte(long)); len(got) != MaxRecordedBody {
		t.Fatalf("capped to %d, want %d", len(got), MaxRecordedBody)
	}
}

// TestRecordBodyIsAlwaysStorable: a binary body would be rejected by a text
// column, so the record keeps a valid-UTF-8 rendering rather than failing the
// write that stores the failure.
func TestRecordBodyIsAlwaysStorable(t *testing.T) {
	binary := []byte{0x1f, 0x8b, 0x08, 0x00, 0xff, 0xfe, 0xfd}
	got := RecordBody(binary)
	if !utf8.ValidString(got) {
		t.Fatalf("result is not valid UTF-8: %q", got)
	}
	if got == "" {
		t.Fatal("a binary body must still leave a trace")
	}

	// A cut that lands mid-rune must not produce invalid UTF-8 either.
	cut := []byte(strings.Repeat("a", MaxRecordedBody-1) + "中")
	if got := RecordBody(cut); !utf8.ValidString(got) {
		t.Fatalf("run-aligned cut is not valid UTF-8")
	}
}
