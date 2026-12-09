package notify

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisTransport broadcasts over Redis Pub/Sub.
//
// Pub/Sub messages are not persisted: anything published while a subscriber is
// disconnected is lost. The transport therefore watches its own connection and
// asks for a full reload after every reconnect, so a gap is repaired by
// reloading rather than by replaying.
type RedisTransport struct {
	client *redis.Client
	log    *slog.Logger

	// PingInterval is how often liveness is checked. Zero disables the check.
	PingInterval time.Duration
}

// NewRedis builds a transport from a redis:// URL.
func NewRedis(rawURL string, log *slog.Logger) (*RedisTransport, error) {
	opts, err := redis.ParseURL(rawURL)
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &RedisTransport{
		client:       redis.NewClient(opts),
		log:          log,
		PingInterval: 30 * time.Second,
	}, nil
}

// Name implements Transport.
func (r *RedisTransport) Name() string { return "redis" }

// Close releases the client.
func (r *RedisTransport) Close() error { return r.client.Close() }

// Publish implements Transport.
func (r *RedisTransport) Publish(ctx context.Context, topic, payload string) error {
	return r.client.Publish(ctx, topic, payload).Err()
}

// Run implements Transport.
func (r *RedisTransport) Run(ctx context.Context, topics []string, deliver func(topic, payload string)) error {
	ps := r.client.Subscribe(ctx, topics...)
	defer ps.Close()
	messages := ps.Channel()

	var wg sync.WaitGroup
	if r.PingInterval > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.watch(ctx, topics, deliver)
		}()
	}

	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return nil
		case msg, ok := <-messages:
			if !ok {
				wg.Wait()
				if ctx.Err() != nil {
					return nil
				}
				return errors.New("redis subscription closed")
			}
			deliver(msg.Channel, msg.Payload)
		}
	}
}

// watch pings the connection and asks for a full reload when it comes back
// after an outage, covering the messages Pub/Sub dropped while disconnected.
func (r *RedisTransport) watch(ctx context.Context, topics []string, deliver func(topic, payload string)) {
	t := time.NewTicker(r.PingInterval)
	defer t.Stop()
	healthy := true
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			err := r.client.Ping(ctx).Err()
			if err != nil {
				if healthy {
					r.log.Warn("redis notification link down", "err", err)
				}
				healthy = false
				continue
			}
			if !healthy {
				r.log.Info("redis notification link restored; reloading")
				for _, topic := range topics {
					deliver(topic, "")
				}
			}
			healthy = true
		}
	}
}
