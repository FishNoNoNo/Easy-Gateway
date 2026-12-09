package notify

import (
	"context"
	"time"
)

// PollTransport is the fallback when no message broker is available: it cannot
// broadcast (Publish is a no-op) and instead asks local subscribers to reload
// on a timer. Correctness comes from reloading everything, not from knowing
// what changed.
type PollTransport struct {
	Interval time.Duration
}

// Name implements Transport.
func (p *PollTransport) Name() string { return "poll" }

// Publish does nothing: there is no channel to other instances.
func (p *PollTransport) Publish(context.Context, string, string) error { return nil }

// Run ticks until ctx ends, delivering an empty payload (reload all) for every
// subscribed topic.
func (p *PollTransport) Run(ctx context.Context, topics []string, deliver func(topic, payload string)) error {
	interval := p.Interval
	if interval <= 0 {
		interval = DefaultPollInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			for _, topic := range topics {
				deliver(topic, "")
			}
		}
	}
}
