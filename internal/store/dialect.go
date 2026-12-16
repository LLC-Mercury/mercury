package store

import "strings"

// Dialect names the SQL database behind a DB.
type Dialect string

const (
	SQLite   Dialect = "sqlite"
	Postgres Dialect = "postgres"
)

// ParseDSN tells which database a MERCURY_DB value selects and returns the
// part the driver needs: "postgres://…" and "postgresql://…" are PostgreSQL
// (the DSN is kept whole), "sqlite://path" and a bare path are SQLite.
func ParseDSN(dsn string) (Dialect, string) {
	low := strings.ToLower(dsn)
	switch {
	case strings.HasPrefix(low, "postgres://"), strings.HasPrefix(low, "postgresql://"):
		return Postgres, dsn
	case strings.HasPrefix(low, "sqlite://"):
		return SQLite, dsn[len("sqlite://"):]
	}
	return SQLite, dsn
}

// PG reports whether the database is PostgreSQL.
func (db *DB) PG() bool { return db.Dialect == Postgres }

// Pick returns sqlite on SQLite and pg on PostgreSQL: for the few queries
// whose text really differs between the two.
func Pick[T any](db *DB, sqlite, pg T) T {
	if db.Dialect == Postgres {
		return pg
	}
	return sqlite
}

// SkipLocked is appended to a SELECT that picks a row to claim: on PostgreSQL
// concurrent workers skip rows another worker is taking instead of waiting
// for them. SQLite has one writer, so it needs nothing.
func (db *DB) SkipLocked() string {
	if db.PG() {
		return " FOR UPDATE SKIP LOCKED"
	}
	return ""
}
