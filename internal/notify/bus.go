// Package notify fans change hints out to local subscribers and, when a
// transport is configured, to other instances.
//
// The local fan-out always runs, so a single instance is always consistent
// without any external service. A Transport adds cross-instance delivery and
// is optional: Redis when available, PostgreSQL LISTEN/NOTIFY as the next
// choice, a plain timer otherwise.
package notify

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"
)

// Topics. These strings are the wire contract between instances; changing one
// requires changing every producer and consumer together.
const (
	// TopicKeyState announces that one provider key's state changed
	// (cooldown, disabled, recovered, created, deleted).
	TopicKeyState = "eg_key_state"
	// TopicConfig announces that routing configuration changed: provider rows,
	// model rows or aliases.
	TopicConfig = "eg_config"
)

// DefaultPollInterval is the refresh period used when the only available
// transport is the timer.
const DefaultPollInterval = 30 * time.Second

// Handler receives a payload. An empty payload means "nothing specific
// changed; reload everything". Handlers run synchronously in the publishing
// goroutine (or the transport's read loop), so they must not publish
// themselves or block for long.
type Handler func(payload string)

// Transport carries messages between instances.
type Transport interface {
	// Name identifies the transport in logs ("redis", "postgres", "poll").
	Name() string
	// Publish broadcasts one message. An error never fails the caller's
	// request; the Bus logs it.
	Publish(ctx context.Context, topic, payload string) error
	// Run blocks, passing every inbound message to deliver until ctx ends.
	// A transport may echo its own published messages back; the Bus filters
	// those by envelope origin.
	Run(ctx context.Context, topics []string, deliver func(topic, payload string)) error
}

// envelope wraps a payload so a receiver can recognize its own message. Both
// Redis Pub/Sub and PostgreSQL NOTIFY deliver to the publisher as well.
type envelope struct {
	Origin  string `json:"o"`
	Payload string `json:"p"`
}

// Bus is the process-local notification hub.
type Bus struct {
	instance string
	log      *slog.Logger

	mu        sync.RWMutex
	subs      map[string][]Handler
	transport Transport

	// send bounds concurrent broadcasts. A full semaphore drops the hint
	// instead of queueing without limit; the poll fallback covers the loss.
	send chan struct{}
}

// New creates a bus. instance must be unique per process so self-echoes can be
// filtered.
func New(instance string, log *slog.Logger) *Bus {
	if log == nil {
		log = slog.Default()
	}
	return &Bus{
		instance: instance,
		log:      log,
		subs:     map[string][]Handler{},
		send:     make(chan struct{}, 16),
	}
}

// Subscribe registers fn for topic.
func (b *Bus) Subscribe(topic string, fn Handler) {
	if fn == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs[topic] = append(b.subs[topic], fn)
}

// SetTransport installs the cross-instance transport. Call before Run.
func (b *Bus) SetTransport(t Transport) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.transport = t
}

// Publish delivers to local subscribers and broadcasts to other instances.
//
// Use it when the caller has not already applied the change. A producer that
// updated its own state first wants Broadcast instead, so local handlers (which
// may reload from the database) do not run redundantly in the caller's
// goroutine.
func (b *Bus) Publish(ctx context.Context, topic, payload string) {
	b.deliver(topic, payload)
	b.Broadcast(ctx, topic, payload)
}

// Broadcast sends to other instances only. Local subscribers are not called.
func (b *Bus) Broadcast(ctx context.Context, topic, payload string) {
	b.mu.RLock()
	t := b.transport
	b.mu.RUnlock()
	if t == nil {
		return
	}
	data := payload
	if enc, err := json.Marshal(envelope{Origin: b.instance, Payload: payload}); err == nil {
		data = string(enc)
	}
	select {
	case b.send <- struct{}{}:
	default:
		b.log.Warn("notify broadcast dropped: too many in flight", "topic", topic)
		return
	}
	// The request context is usually cancelled as soon as the handler returns;
	// the broadcast must not inherit that cancellation.
	base := context.WithoutCancel(ctx)
	go func() {
		defer func() { <-b.send }()
		c, cancel := context.WithTimeout(base, 3*time.Second)
		defer cancel()
		if err := t.Publish(c, topic, data); err != nil {
			b.log.Warn("notify publish", "topic", topic, "transport", t.Name(), "err", err)
		}
	}()
}

// Run starts the transport and blocks until ctx ends. Without a transport it
// simply waits: local subscribers already work.
func (b *Bus) Run(ctx context.Context) {
	b.mu.RLock()
	t := b.transport
	topics := make([]string, 0, len(b.subs))
	for topic := range b.subs {
		topics = append(topics, topic)
	}
	b.mu.RUnlock()

	if t == nil {
		<-ctx.Done()
		return
	}
	b.log.Info("notify transport started", "transport", t.Name(), "topics", topics)
	if err := t.Run(ctx, topics, b.receive); err != nil && ctx.Err() == nil {
		b.log.Warn("notify transport stopped", "transport", t.Name(), "err", err)
	}
}

// receive is the transport callback: unwrap, drop self-echoes, fan out.
func (b *Bus) receive(topic, payload string) {
	var env envelope
	if err := json.Unmarshal([]byte(payload), &env); err == nil && env.Origin != "" {
		if env.Origin == b.instance {
			return
		}
		payload = env.Payload
	}
	b.deliver(topic, payload)
}

func (b *Bus) deliver(topic, payload string) {
	b.mu.RLock()
	handlers := append([]Handler(nil), b.subs[topic]...)
	b.mu.RUnlock()
	for _, fn := range handlers {
		fn(payload)
	}
}
