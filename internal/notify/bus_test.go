package notify

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// chartTransport records published messages and lets the test inject inbound
// ones.
type chartTransport struct {
	mu        sync.Mutex
	published []string
	inbound   chan string
	name      string
}

func newChartTransport(name string) *chartTransport {
	return &chartTransport{inbound: make(chan string, 8), name: name}
}

func (c *chartTransport) Name() string { return c.name }

func (c *chartTransport) Publish(_ context.Context, topic, payload string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.published = append(c.published, topic+"|"+payload)
	return nil
}

func (c *chartTransport) Run(ctx context.Context, _ []string, deliver func(topic, payload string)) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case msg := <-c.inbound:
			deliver(TopicConfig, msg)
		}
	}
}

func (c *chartTransport) sent() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.published...)
}

func TestPublishDeliversLocallyAndBroadcasts(t *testing.T) {
	bus := New("instance-a", discardLogger())
	tr := newChartTransport("test")
	bus.SetTransport(tr)

	var got []string
	bus.Subscribe(TopicConfig, func(payload string) { got = append(got, payload) })

	bus.Publish(context.Background(), TopicConfig, "hello")

	if len(got) != 1 || got[0] != "hello" {
		t.Fatalf("local delivery = %v, want [hello]", got)
	}
	// Broadcast runs in a goroutine; wait briefly for it.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && len(tr.sent()) == 0 {
		time.Sleep(time.Millisecond)
	}
	sent := tr.sent()
	if len(sent) != 1 {
		t.Fatalf("broadcast count = %d, want 1", len(sent))
	}
	// The wire form carries the origin so peers can filter echoes.
	var env envelope
	if err := json.Unmarshal([]byte(sent[0][len(TopicConfig)+1:]), &env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if env.Origin != "instance-a" || env.Payload != "hello" {
		t.Fatalf("envelope = %+v", env)
	}
}

func TestBroadcastSkipsLocalSubscribers(t *testing.T) {
	bus := New("instance-a", discardLogger())
	bus.SetTransport(newChartTransport("test"))

	called := false
	bus.Subscribe(TopicConfig, func(string) { called = true })

	bus.Broadcast(context.Background(), TopicConfig, "")
	if called {
		t.Fatal("Broadcast must not fan out locally")
	}
}

func TestReceiveDropsOwnMessages(t *testing.T) {
	bus := New("instance-a", discardLogger())
	var got []string
	bus.Subscribe(TopicConfig, func(payload string) { got = append(got, payload) })

	mine, _ := json.Marshal(envelope{Origin: "instance-a", Payload: "self"})
	bus.receive(TopicConfig, string(mine))
	if len(got) != 0 {
		t.Fatalf("self-echo was delivered: %v", got)
	}

	peer, _ := json.Marshal(envelope{Origin: "instance-b", Payload: "peer"})
	bus.receive(TopicConfig, string(peer))
	if len(got) != 1 || got[0] != "peer" {
		t.Fatalf("peer message = %v, want [peer]", got)
	}
}

func TestReceiveAcceptsRawPayload(t *testing.T) {
	bus := New("instance-a", discardLogger())
	var got []string
	bus.Subscribe(TopicKeyState, func(payload string) { got = append(got, payload) })

	// A producer that is not this codebase may publish bare JSON.
	bus.receive(TopicKeyState, `{"key_id":"k1"}`)
	if len(got) != 1 || got[0] != `{"key_id":"k1"}` {
		t.Fatalf("raw payload = %v", got)
	}
}

func TestPollTransportReloadsOnTick(t *testing.T) {
	bus := New("instance-a", discardLogger())
	bus.SetTransport(&PollTransport{Interval: 10 * time.Millisecond})

	var mu sync.Mutex
	var got []string
	bus.Subscribe(TopicConfig, func(payload string) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, payload)
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		bus.Run(ctx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(got) < 2 {
		t.Fatalf("poll ticks = %d, want >= 2", len(got))
	}
	for _, p := range got {
		if p != "" {
			t.Fatalf("poll payload should be empty, got %q", p)
		}
	}
}

func TestBusWithoutTransportStillDeliversLocally(t *testing.T) {
	bus := New("instance-a", discardLogger())
	var got []string
	bus.Subscribe(TopicKeyState, func(payload string) { got = append(got, payload) })

	bus.Publish(context.Background(), TopicKeyState, "x")
	if len(got) != 1 {
		t.Fatalf("local delivery without transport = %v", got)
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
