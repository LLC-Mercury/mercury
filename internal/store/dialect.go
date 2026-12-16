package store

import (
	"context"
	"database/sql"
	"strings"
)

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

// Execer is what *sql.DB, *sql.Tx and *sql.Conn have in common.
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// WithReturningID appends RETURNING id to an INSERT on PostgreSQL, which has
// no LastInsertId. Use it with InsertID or StmtInsertID.
func (db *DB) WithReturningID(q string) string {
	if db.PG() {
		return q + " RETURNING id"
	}
	return q
}

// InsertID runs an INSERT (as given to WithReturningID) and returns the new row's id.
func (db *DB) InsertID(ctx context.Context, x Execer, q string, args ...any) (int64, error) {
	if db.PG() {
		var id int64
		err := x.QueryRowContext(ctx, db.WithReturningID(q), args...).Scan(&id)
		return id, err
	}
	res, err := x.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// StmtInsertID is InsertID for a statement prepared from WithReturningID(q).
func (db *DB) StmtInsertID(ctx context.Context, st *sql.Stmt, args ...any) (int64, error) {
	if db.PG() {
		var id int64
		err := st.QueryRowContext(ctx, args...).Scan(&id)
		return id, err
	}
	res, err := st.ExecContext(ctx, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}
