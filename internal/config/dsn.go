package config

import "strings"

// NormalizeDSN turns the connection strings other tools commonly use into the
// form the configured driver accepts. driver is the explicit EG_DB_DRIVER
// value; only PostgreSQL needs rewriting:
//
//	NormalizeDSN("postgres", "postgresql+asyncpg://postgres:123456@localhost:15432/easy_gateway")
//	→ "postgres://postgres:123456@localhost:15432/easy_gateway"
//
// SQLite paths, MySQL DSNs and PostgreSQL key/value DSNs are returned
// untouched. The database type is never inferred from the DSN itself.
func NormalizeDSN(driver, dsn string) string {
	d := strings.TrimSpace(dsn)
	if driver != "postgres" || d == "" {
		return d
	}
	i := strings.Index(d, "://")
	if i <= 0 {
		// PostgreSQL key/value form (host=... user=...); pgx accepts it as-is.
		return d
	}
	// SQLAlchemy drivers append "+<driver>" to the scheme. pgx understands
	// postgres:// and postgresql://, so strip the driver suffix.
	scheme, rest := d[:i], d[i:]
	if plus := strings.IndexByte(scheme, '+'); plus > 0 {
		scheme = scheme[:plus]
	}
	switch scheme {
	case "postgresql", "postgres", "cockroach", "cockroachdb", "cockroach-db":
		return "postgres" + rest
	}
	return d
}

// ValidDriver reports whether driver is a supported EG_DB_DRIVER value.
func ValidDriver(driver string) bool {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "sqlite", "postgres", "mysql":
		return true
	}
	return false
}

// foreignURLDSN reports whether dsn is a URL for a backend other than SQLite.
// A SQLite DSN is a file path (optionally "sqlite://"-prefixed); anything else
// with a scheme was meant for another driver, and opening it as a path would
// silently start on an empty database.
func foreignURLDSN(dsn string) bool {
	d := strings.ToLower(strings.TrimSpace(dsn))
	return strings.Contains(d, "://") && !strings.HasPrefix(d, "sqlite://")
}
