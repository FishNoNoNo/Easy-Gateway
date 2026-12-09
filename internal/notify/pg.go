package notify

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// PostgresTransport broadcasts over PostgreSQL LISTEN/NOTIFY.
//
// database/sql, and therefore GORM, cannot read asynchronous notifications:
// a connection has to be held in the notification loop. This transport opens
// its own pgx connection for that reason. NOTIFY is transactional and
// delivered only to committed changes, and messages published while this
// instance is disconnected are lost; the reconnect path reloads everything.
type PostgresTransport struct {
	dsn string
	log *slog.Logger

	// pubMu guards pubConn, a dedicated connection for NOTIFY. Key cooldowns
	// make publishing frequent enough that a connect per message is wasteful.
	pubMu   sync.Mutex
	pubConn *pgx.Conn
}

// NewPostgres builds a transport from a PostgreSQL DSN.
func NewPostgres(dsn string, log *slog.Logger) *PostgresTransport {
	if log == nil {
		log = slog.Default()
	}
	return &PostgresTransport{dsn: dsn, log: log}
}

// Name implements Transport.
func (p *PostgresTransport) Name() string { return "postgres" }

// Close releases the publish connection.
func (p *PostgresTransport) Close() error {
	p.pubMu.Lock()
	defer p.pubMu.Unlock()
	if p.pubConn == nil {
		return nil
	}
	conn := p.pubConn
	p.pubConn = nil
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return conn.Close(ctx)
}

// Publish implements Transport. One connection is reused because a *pgx.Conn
// cannot be used concurrently, so the mutex is held across Exec. Notifications
// are rare and the Bus already caps concurrency, so serialising here is
// cheaper than a pool.
func (p *PostgresTransport) Publish(ctx context.Context, topic, payload string) error {
	p.pubMu.Lock()
	defer p.pubMu.Unlock()

	conn, err := p.ensurePublishConn(ctx)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "SELECT pg_notify($1, $2)", topic, payload); err == nil {
		return nil
	} else {
		// The message is lost, but a connection that failed once is likely dead;
		// drop it so the next publish reconnects instead of failing again.
		p.dropPublishConnLocked(conn)
		return err
	}
}

// ensurePublishConn returns the cached connection, dialling if needed. The
// caller must hold pubMu.
func (p *PostgresTransport) ensurePublishConn(ctx context.Context) (*pgx.Conn, error) {
	if p.pubConn != nil && !p.pubConn.IsClosed() {
		return p.pubConn, nil
	}
	conn, err := pgx.Connect(ctx, p.dsn)
	if err != nil {
		return nil, err
	}
	p.pubConn = conn
	return conn, nil
}

// dropPublishConnLocked discards conn if it is still the cached one. The caller
// must hold pubMu.
func (p *PostgresTransport) dropPublishConnLocked(conn *pgx.Conn) {
	if p.pubConn != conn {
		return
	}
	p.pubConn = nil
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = conn.Close(closeCtx)
}

// Run implements Transport. It reconnects with backoff, reloading everything
// after each successful (re)connection to cover the gap.
func (p *PostgresTransport) Run(ctx context.Context, topics []string, deliver func(topic, payload string)) error {
	backoff := time.Second
	first := true
	for ctx.Err() == nil {
		conn, err := p.connectAndListen(ctx, topics)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			p.log.Warn("postgres notification listen", "err", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		if !first {
			// Messages sent while disconnected are gone; reload instead.
			for _, topic := range topics {
				deliver(topic, "")
			}
		}
		first = false
		if err := p.waitLoop(ctx, conn, deliver); err != nil {
			p.log.Warn("postgres notification loop", "err", err)
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = conn.Close(closeCtx)
		cancel()
	}
	return nil
}

func (p *PostgresTransport) connectAndListen(ctx context.Context, topics []string) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, p.dsn)
	if err != nil {
		return nil, err
	}
	for _, topic := range topics {
		if _, err := conn.Exec(ctx, "LISTEN "+quoteIdent(topic)); err != nil {
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = conn.Close(closeCtx)
			cancel()
			return nil, err
		}
	}
	return conn, nil
}

func (p *PostgresTransport) waitLoop(ctx context.Context, conn *pgx.Conn, deliver func(topic, payload string)) error {
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		deliver(n.Channel, n.Payload)
	}
}

// quoteIdent quotes a channel name for LISTEN.
func quoteIdent(v string) string {
	out := make([]byte, 0, len(v)+2)
	out = append(out, '"')
	for i := 0; i < len(v); i++ {
		if v[i] == '"' {
			out = append(out, '"')
		}
		out = append(out, v[i])
	}
	return string(append(out, '"'))
}
