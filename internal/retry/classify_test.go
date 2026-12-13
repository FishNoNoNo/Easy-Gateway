package retry

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
)

func TestClassifyStatus(t *testing.T) {
	cases := []struct {
		status int
		class  protocol.ErrorClass
		action Action
	}{
		{429, protocol.ClassRate, ActionNextEndpoint},
		{401, protocol.ClassAuth, ActionReturn},
		{403, protocol.ClassAuth, ActionReturn},
		{404, protocol.ClassModelNotFound, ActionNextTarget},
		{400, protocol.ClassInvalidRequest, ActionReturn},
		{422, protocol.ClassInvalidRequest, ActionReturn},
		{500, protocol.ClassOverload, ActionRetryOtherKey},
		{503, protocol.ClassOverload, ActionRetryOtherKey},
		{529, protocol.ClassOverload, ActionRetryOtherKey},
		{408, protocol.ClassNetwork, ActionNextEndpoint},
	}
	for _, c := range cases {
		d := Classify(c.status, http.Header{}, "", nil, nil, nil)
		if d.Err.Class != c.class {
			t.Errorf("status %d: class %s want %s", c.status, d.Err.Class, c.class)
		}
		if d.Action != c.action {
			t.Errorf("status %d: action %s want %s", c.status, d.Action, c.action)
		}
	}
}

func TestClassifyTransport(t *testing.T) {
	d := Classify(0, nil, nil, nil, context.DeadlineExceeded, nil)
	if d.Err.Class != protocol.ClassNetwork && d.Err.Class != protocol.ClassTimeout {
		t.Fatalf("unexpected class %s", d.Err.Class)
	}
	d = Classify(0, nil, nil, nil, context.Canceled, nil)
	if d.Err.Class != protocol.ClassClient {
		t.Fatalf("canceled should be client, got %s", d.Err.Class)
	}
}

func TestClassifyHookMappingWins(t *testing.T) {
	retriable := false
	d := Classify(500, http.Header{}, "", nil, nil, &HookMapping{
		Class: "content", Code: "content_policy", Retriable: &retriable, Scope: "client",
	})
	if d.Err.Class != protocol.ClassContent || d.Action != ActionReturn {
		t.Fatalf("hook mapping lost: %+v", d)
	}
}

// TestClassifyKeepsRawBody: the body a classifier could not read is still on
// the error, so a record can show exactly what the upstream returned.
func TestClassifyKeepsRawBody(t *testing.T) {
	raw := []byte(`<html><body>502 Bad Gateway</body></html>`)
	d := Classify(502, http.Header{}, "", raw, nil, nil)
	if string(d.Err.RawBody) != string(raw) {
		t.Fatalf("raw body lost: %q", d.Err.RawBody)
	}
	if d.Err.Message != "" {
		t.Fatalf("a non-JSON body must not yield a message: %q", d.Err.Message)
	}

	// The hook mapping path keeps it too.
	retriable := true
	d = Classify(400, http.Header{}, map[string]any{"x": 1}, raw, nil, &HookMapping{
		Class: "content", Code: "content_policy", Retriable: &retriable,
	})
	if string(d.Err.RawBody) != string(raw) {
		t.Fatalf("raw body lost on hook mapping: %q", d.Err.RawBody)
	}
}

func TestRetryAfterParsed(t *testing.T) {
	h := http.Header{}
	h.Set("Retry-After", "7")
	d := Classify(429, h, "", nil, nil, nil)
	if d.Delay != 7*time.Second {
		t.Fatalf("delay %v", d.Delay)
	}
	// The engine reads the value off the error, not the decision, so retry and
	// cooldown see the same number.
	if d.Err.RetryAfter != 7*time.Second {
		t.Fatalf("error retry-after %v", d.Err.RetryAfter)
	}
}

func TestBackoffMonotonicWithCap(t *testing.T) {
	base := 100 * time.Millisecond
	cap := time.Second
	var prev time.Duration
	for i := 1; i <= 8; i++ {
		d := Backoff(i, base, cap, 0) // no jitter
		if d > cap {
			t.Fatalf("attempt %d exceeded cap: %v", i, d)
		}
		if i > 1 && d < prev {
			t.Fatalf("attempt %d went backwards: %v < %v", i, d, prev)
		}
		prev = d
	}
}

func TestBudget(t *testing.T) {
	b := NewBudget(2, time.Time{})
	if !b.CanAttempt() {
		t.Fatal("fresh budget should allow")
	}
	b.Take()
	b.Take()
	if b.CanAttempt() {
		t.Fatal("budget should be exhausted")
	}
	b2 := NewBudget(3, time.Now().Add(-time.Second))
	if b2.CanAttempt() {
		t.Fatal("past deadline should block")
	}
}

func TestBreakerOpensAndHalfOpens(t *testing.T) {
	b := NewBreaker(DefaultBreakerConfig())
	now := time.Unix(1000, 0)
	b.now = func() time.Time { return now }

	for i := 0; i < 5; i++ {
		b.Record("p", "m", "e", false)
	}
	if b.Allow("p", "m", "e") {
		t.Fatal("circuit should be open")
	}
	now = now.Add(31 * time.Second)
	if !b.Allow("p", "m", "e") {
		t.Fatal("circuit should half-open after OpenDuration")
	}
	// Probe in flight: a second call must be rejected.
	if b.Allow("p", "m", "e") {
		t.Fatal("only one probe allowed")
	}
	b.Record("p", "m", "e", true)
	if !b.Allow("p", "m", "e") {
		t.Fatal("successful probe should close the circuit")
	}
}

func TestBreakerIsolatedPerEndpoint(t *testing.T) {
	b := NewBreaker(DefaultBreakerConfig())
	for i := 0; i < 5; i++ {
		b.Record("p", "m", "a", false)
	}
	if b.Allow("p", "m", "a") {
		t.Fatal("endpoint a should be open")
	}
	if !b.Allow("p", "m", "b") {
		t.Fatal("endpoint b must stay closed")
	}
}

func TestBreakerRecordsSuccessFromHalfOpen(t *testing.T) {
	// The engine used to record only failures, so a recovered endpoint stayed
	// half-open with its probe slot taken and refused every request.
	b := NewBreaker(DefaultBreakerConfig())
	now := time.Unix(1000, 0)
	b.now = func() time.Time { return now }

	for i := 0; i < 5; i++ {
		b.Record("p", "m", "e", false)
	}
	if b.Allow("p", "m", "e") {
		t.Fatal("circuit should be open")
	}
	now = now.Add(31 * time.Second)
	if !b.Allow("p", "m", "e") {
		t.Fatal("half-open should admit one probe")
	}
	b.Record("p", "m", "e", true)
	if !b.Allow("p", "m", "e") {
		t.Fatal("a recorded success must close the circuit for everyone")
	}
}

func TestBreakerStuckProbeExpires(t *testing.T) {
	// A probe that never reports back (a hung request, a caller that forgot to
	// record) must not wedge the circuit forever.
	b := NewBreaker(DefaultBreakerConfig())
	now := time.Unix(1000, 0)
	b.now = func() time.Time { return now }

	for i := 0; i < 5; i++ {
		b.Record("p", "m", "e", false)
	}
	now = now.Add(31 * time.Second)
	if !b.Allow("p", "m", "e") {
		t.Fatal("half-open should admit one probe")
	}
	if b.Allow("p", "m", "e") {
		t.Fatal("a second probe must wait while one is in flight")
	}
	now = now.Add(DefaultBreakerConfig().ProbeTimeout + time.Second)
	if !b.Allow("p", "m", "e") {
		t.Fatal("a probe past ProbeTimeout must be replaced")
	}
}

func TestResetMatchingClearsEveryEndpointOfAModel(t *testing.T) {
	b := NewBreaker(DefaultBreakerConfig())
	for _, ep := range []string{"openai:/a", "anthropic:/b", "responses:/c"} {
		for i := 0; i < 5; i++ {
			b.Record("p", "m", ep, false)
		}
	}
	for i := 0; i < 5; i++ {
		b.Record("other", "m", "openai:/a", false)
	}
	if n := b.ResetMatching("p", "m"); n != 3 {
		t.Fatalf("reset %d circuits, want 3", n)
	}
	if n := len(b.Snapshot()); n != 1 {
		t.Fatalf("%d circuits left, want only the other provider's", n)
	}
}

func TestTripsOnlyOnEndpointHealth(t *testing.T) {
	for _, class := range []protocol.ErrorClass{
		protocol.ClassNetwork, protocol.ClassTimeout, protocol.ClassRate,
		protocol.ClassOverload, protocol.ClassUpstream,
	} {
		if !Trips(protocol.NewError(class, "x", "")) {
			t.Fatalf("%s should trip", class)
		}
	}
	for _, class := range []protocol.ErrorClass{
		protocol.ClassClient, protocol.ClassAuth, protocol.ClassInvalidRequest,
		protocol.ClassCapability, protocol.ClassContent, protocol.ClassAdapter,
	} {
		if Trips(protocol.NewError(class, "x", "")) {
			t.Fatalf("%s must not trip an endpoint circuit", class)
		}
	}
	// The key pool running dry is not the endpoint's fault, and counting it
	// would keep the circuit open after the keys cool down.
	if Trips(protocol.NewError(protocol.ClassRate, "key_pool_exhausted", "")) {
		t.Fatal("key_pool_exhausted must not trip")
	}
	if Trips(nil) {
		t.Fatal("nil must not trip")
	}
}

func TestIsClientCanceled(t *testing.T) {
	if !IsClientCanceled(context.Canceled) {
		t.Fatal("context.Canceled should be a client cancel")
	}
	if IsClientCanceled(errors.New("boom")) {
		t.Fatal("generic error is not a cancel")
	}
}
