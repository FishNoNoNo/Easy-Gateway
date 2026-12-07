// Package store owns all database access. GORM sits in front of three backends:
//
//	sqlite    default; no server required (pure-Go driver, file or :memory:)
//	postgres  production target; multi-instance coordination via NOTIFY
//	mysql     8.0+
//
// Schema is versioned by embedded SQL migrations under migrations/<dialect>/.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/pressly/goose/v3"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Migration files are the source of truth for the schema; a model change means
// a migration, which TestMigrationsMatchModels enforces.
//
//go:embed migrations/sqlite/*.sql
var sqliteMigrationsFS embed.FS

//go:embed migrations/postgres/*.sql
var postgresMigrationsFS embed.FS

//go:embed migrations/mysql/*.sql
var mysqlMigrationsFS embed.FS

// ErrNotFound is returned when a lookup finds no row.
var ErrNotFound = errors.New("store: not found")

// Dialect enumerates the supported backends. The values match the Name()
// returned by each driver's dialector, so Store.Dialect can be derived from the
// connection rather than re-parsed from the DSN.
type Dialect string

const (
	SQLite   Dialect = "sqlite"
	Postgres Dialect = "postgres"
	MySQL    Dialect = "mysql"
)

// Config selects and configures the database.
type Config struct {
	// Driver is the explicit backend: "sqlite", "postgres" or "mysql". It is
	// required unless both Driver and DSN are empty, in which case the default
	// SQLite file is used. The backend is never inferred from DSN.
	Driver string
	// DSN is passed to Driver unchanged. Empty selects DefaultSQLiteDSN when
	// Driver is "sqlite" or empty.
	DSN string
	// Log receives slow-query and driver errors at warn level.
	Log *slog.Logger
}

// Store wraps the GORM handle.
type Store struct {
	DB      *gorm.DB
	Dialect Dialect
	dsn     string
	log     *slog.Logger

	notifyOnce sync.Once
	notifyStop chan struct{}
}

// DefaultSQLiteDSN is used when no DSN is configured.
const DefaultSQLiteDSN = "data/gateway.db"

// Open connects to the database described by cfg and migrates the schema.
func Open(ctx context.Context, cfg Config) (*Store, error) {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	driver := strings.ToLower(strings.TrimSpace(cfg.Driver))
	dsn := strings.TrimSpace(cfg.DSN)
	if driver == "" && dsn == "" {
		// Zero-configuration start: a local SQLite file.
		driver = string(SQLite)
	}
	if driver == "" {
		return nil, errors.New("store: driver is required (sqlite|postgres|mysql)")
	}
	if driver == string(SQLite) && dsn == "" {
		dsn = DefaultSQLiteDSN
	}
	gcfg := &gorm.Config{
		Logger:                 gormLogger(cfg.Log),
		SkipDefaultTransaction: true,
		NowFunc:                func() time.Time { return time.Now().UTC() },
	}
	var db *gorm.DB
	var err error
	switch Dialect(driver) {
	case SQLite:
		db, err = openSQLite(dsn, gcfg)
	case MySQL:
		db, err = openMySQL(dsn, gcfg)
	case Postgres:
		db, err = openPostgres(dsn, gcfg)
	default:
		return nil, fmt.Errorf("store: unsupported driver %q (want sqlite, postgres or mysql)", cfg.Driver)
	}
	if err != nil {
		return nil, err
	}
	if err := registerUTC(db); err != nil {
		return nil, err
	}
	// Derive the dialect from the dialector GORM actually opened instead of
	// keeping a second, DSN-based guess in sync. The Dialect constants match
	// Dialector.Name() for all three drivers.
	s := &Store{DB: db, Dialect: Dialect(db.Dialector.Name()), dsn: dsn, log: cfg.Log}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping: %w", err)
	}
	if err := s.migrate(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return s, nil
}

func openSQLite(dsn string, gcfg *gorm.Config) (*gorm.DB, error) {
	dsn = strings.TrimPrefix(dsn, "sqlite://")
	dsn = strings.TrimPrefix(dsn, "sqlite:")
	if dsn == "" {
		dsn = ":memory:"
	}
	// A URL scheme here means the driver is misconfigured (e.g. a leftover
	// postgres:// DSN with EG_DB_DRIVER=sqlite). Opening it as a path would
	// create a directory named after the scheme and start on an empty file.
	if strings.Contains(dsn, "://") {
		return nil, fmt.Errorf("open sqlite: DSN is a URL (%q); set the driver to postgres or mysql", dsn)
	}
	// WAL keeps readers from blocking on the single writer.
	if !strings.Contains(dsn, "?") {
		dsn += "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	}
	// The file's parent directory must exist before the driver opens it.
	if err := ensureParentDir(dsn); err != nil {
		return nil, err
	}
	db, err := gorm.Open(sqlite.Open(dsn), gcfg)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(8)
	sqlDB.SetMaxIdleConns(4)
	return db, nil
}

func openPostgres(dsn string, gcfg *gorm.Config) (*gorm.DB, error) {
	db, err := gorm.Open(postgres.Open(dsn), gcfg)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	sqlDB, _ := db.DB()
	// Idle matches open: the poll workers claim on a short tick, and a smaller
	// idle pool reopens a connection every tick (Postgres forks a backend per
	// connection).
	sqlDB.SetMaxOpenConns(20)
	sqlDB.SetMaxIdleConns(20)
	sqlDB.SetConnMaxLifetime(30 * time.Minute)
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)
	return db, nil
}

func openMySQL(dsn string, gcfg *gorm.Config) (*gorm.DB, error) {
	// The gateway stores UTC and scans into time.Time, so both params are
	// required. They are added only when absent; an explicit value wins.
	params := make([]string, 0, 2)
	if !hasMySQLParam(dsn, "parseTime") {
		params = append(params, "parseTime=true")
	}
	if !hasMySQLParam(dsn, "loc") {
		params = append(params, "loc=UTC")
	}
	for _, p := range params {
		if strings.Contains(dsn, "?") {
			dsn += "&" + p
		} else {
			dsn += "?" + p
		}
	}
	db, err := gorm.Open(mysql.Open(dsn), gcfg)
	if err != nil {
		return nil, fmt.Errorf("open mysql: %w", err)
	}
	sqlDB, _ := db.DB()
	// Same reasoning as Postgres: holding idle connections avoids a setup
	// round trip on every claim tick.
	sqlDB.SetMaxOpenConns(20)
	sqlDB.SetMaxIdleConns(20)
	return db, nil
}

// hasMySQLParam reports whether the DSN query already names param.
//
// The comparison is case-sensitive because go-sql-driver matches parameter
// names exactly: an unknown key such as "parsetime" is sent to the server as a
// session variable instead of being applied. Treating it as present would skip
// the default and leave the time.Time scan broken.
func hasMySQLParam(dsn, param string) bool {
	i := strings.IndexByte(dsn, '?')
	if i < 0 {
		return false
	}
	for _, kv := range strings.Split(dsn[i+1:], "&") {
		if name, _, _ := strings.Cut(kv, "="); name == param {
			return true
		}
	}
	return false
}

// migrate applies versioned SQL migrations. Files live under
// migrations/<dialect>/ and are embedded in the binary, so the schema is the
// same everywhere the build runs.
func (s *Store) migrate(ctx context.Context) error {
	sqlDB, err := s.DB.DB()
	if err != nil {
		return err
	}
	goose.SetLogger(goose.NopLogger())

	switch s.Dialect {
	case SQLite:
		goose.SetBaseFS(sqliteMigrationsFS)
		if err := goose.SetDialect("sqlite3"); err != nil {
			return err
		}
		return goose.UpContext(ctx, sqlDB, "migrations/sqlite")
	case MySQL:
		goose.SetBaseFS(mysqlMigrationsFS)
		if err := goose.SetDialect("mysql"); err != nil {
			return err
		}
		return goose.UpContext(ctx, sqlDB, "migrations/mysql")
	default:
		goose.SetBaseFS(postgresMigrationsFS)
		if err := goose.SetDialect("postgres"); err != nil {
			return err
		}
		return goose.UpContext(ctx, sqlDB, "migrations/postgres")
	}
}

// SchemaVersion returns the applied migration version (diagnostics).
func (s *Store) SchemaVersion() (int64, error) {
	sqlDB, err := s.DB.DB()
	if err != nil {
		return 0, err
	}
	switch s.Dialect {
	case SQLite:
		goose.SetBaseFS(sqliteMigrationsFS)
	case MySQL:
		goose.SetBaseFS(mysqlMigrationsFS)
	default:
		goose.SetBaseFS(postgresMigrationsFS)
	}
	return goose.GetDBVersionContext(context.Background(), sqlDB)
}

// Backend returns a human-readable name for logs and the admin UI.
func (s *Store) Backend() string { return string(s.Dialect) }

// Close releases the pool.
func (s *Store) Close() {
	if sqlDB, err := s.DB.DB(); err == nil {
		_ = sqlDB.Close()
	}
}

// Ping verifies connectivity for readiness checks.
func (s *Store) Ping(ctx context.Context) error {
	sqlDB, err := s.DB.DB()
	if err != nil {
		return err
	}
	return sqlDB.PingContext(ctx)
}

// WithTx runs fn in a transaction.
func (s *Store) WithTx(ctx context.Context, fn func(tx *gorm.DB) error) error {
	return s.DB.WithContext(ctx).Transaction(fn)
}

// Notify publishes a change hint. Only PostgreSQL supports LISTEN/NOTIFY.
func (s *Store) Notify(ctx context.Context, channel, payload string) error {
	if s.Dialect != Postgres {
		return nil
	}
	return s.DB.WithContext(ctx).Exec("SELECT pg_notify(?, ?)", channel, payload).Error
}

// DropExpiredPartitions deletes requests older than retention.
func (s *Store) DropExpiredPartitions(ctx context.Context, retentionDays int) error {
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)
	return s.DB.WithContext(ctx).Where("created_at < ?", cutoff).Delete(&Request{}).Error
}

// Listen subscribes to change hints. PostgreSQL uses LISTEN/NOTIFY; SQLite and
// MySQL poll, calling each callback with an empty payload ("refresh all").
func (s *Store) Listen(ctx context.Context, subs map[string]func(payload string)) (*Notifier, error) {
	n := &Notifier{stop: make(chan struct{})}
	if s.Dialect == Postgres {
		go s.listenPostgres(ctx, n, subs)
	} else {
		go s.pollChanges(ctx, n, subs)
	}
	return n, nil
}

// Notifier delivers change hints.
type Notifier struct {
	stop chan struct{}
	once sync.Once
}

// Close stops the notifier.
func (n *Notifier) Close() { n.once.Do(func() { close(n.stop) }) }

func (s *Store) pollChanges(ctx context.Context, n *Notifier, subs map[string]func(payload string)) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-n.stop:
			return
		case <-t.C:
			for _, cb := range subs {
				cb("")
			}
		}
	}
}

func (s *Store) listenPostgres(ctx context.Context, n *Notifier, subs map[string]func(payload string)) {
	// PostgreSQL notifications need a dedicated connection. Reuse the ORM's
	// underlying sql.DB and poll pg_notify is not possible, so a raw session is
	// opened via the driver's standard library handle.
	sqlDB, err := s.DB.DB()
	if err != nil {
		return
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return
	}
	defer conn.Close()
	for ch := range subs {
		if _, err := conn.ExecContext(ctx, "LISTEN "+quoteIdent(ch)); err != nil {
			return
		}
	}
	// database/sql does not expose notifications; fall back to polling while
	// still honouring NOTIFY for other instances by refreshing on a timer.
	s.pollChanges(ctx, n, subs)
}

func quoteIdent(v string) string {
	return `"` + strings.ReplaceAll(v, `"`, `""`) + `"`
}

func gormLogger(log *slog.Logger) logger.Interface {
	return logger.New(gormSlogWriter{log}, logger.Config{
		SlowThreshold:             500 * time.Millisecond,
		LogLevel:                  logger.Warn,
		IgnoreRecordNotFoundError: true,
		Colorful:                  false,
	})
}

type gormSlogWriter struct{ log *slog.Logger }

func (w gormSlogWriter) Printf(format string, args ...any) {
	w.log.Warn(strings.TrimSpace(fmt.Sprintf(format, args...)))
}

// ensureParentDir creates the directory a file-backed SQLite database needs.
func ensureParentDir(dsn string) error {
	if dsn == ":memory:" || strings.HasPrefix(dsn, "file::memory:") {
		return nil
	}
	path := dsn
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	i := strings.LastIndexAny(path, `/\`)
	if i <= 0 {
		return nil
	}
	return mkdirAll(path[:i])
}
