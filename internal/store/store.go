// Package store opens the database and applies migrations.
//
// Two databases are supported. SQLite (the default) allows one writer at a
// time, so Mercury keeps two pools: W has a single connection for writes and
// transactions, R serves reads in parallel. PostgreSQL (MERCURY_DB=postgres://…)
// has one pool that W and R share. All SQL in Mercury is written once with ?
// placeholders in the common subset of both; see Rebind for what is translated
// and Pick for the few queries that differ.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite" // pure-Go SQLite driver, no CGO
)

//go:embed migrations/sqlite/*.sql
var sqliteMigrations embed.FS

//go:embed migrations/postgres/*.sql
var postgresMigrations embed.FS

// DB bundles the writer and reader pools. On PostgreSQL both are the same pool.
type DB struct {
	W       *sql.DB
	R       *sql.DB
	Dialect Dialect
	// Path is the SQLite file; Schema the PostgreSQL schema pinned by Options.Schema.
	Path, Schema string

	// TxRetries counts Tx runs repeated after a serialization failure or a
	// deadlock (PostgreSQL); TxGaveUp counts those that ran out of attempts.
	TxRetries, TxGaveUp atomic.Int64

	pg        *pgx.ConnConfig // PostgreSQL only: used for LISTEN
	isolation sql.IsolationLevel
}

// Options tune a PostgreSQL pool; SQLite ignores them.
type Options struct {
	MaxConns        int           // open connections (default 20)
	MaxIdle         int           // idle connections kept (default 10)
	ConnMaxLifetime time.Duration // a connection is replaced after this (default 30 min)
	// Isolation is the level of Tx: "serializable" (default; transactions behave
	// as they do on SQLite's single writer, retried on conflict), "repeatable"
	// or "committed".
	Isolation string
	// Schema pins search_path to a schema (tests give every test its own).
	Schema string
}

const pragmas = "_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"

// Open opens the database named by dsn: "postgres://…" or a SQLite file
// ("sqlite://path" or a bare path, created if missing).
func Open(ctx context.Context, dsn string) (*DB, error) { return OpenWith(ctx, dsn, Options{}) }

// OpenWith is Open with pool options.
func OpenWith(ctx context.Context, dsn string, o Options) (*DB, error) {
	d, target := ParseDSN(dsn)
	if d == Postgres {
		return openPostgres(ctx, target, o)
	}
	return openSQLite(ctx, target)
}

func openPostgres(ctx context.Context, dsn string, o Options) (*DB, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres address: %w", errors.New(redact(err.Error(), dsn)))
	}
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	if o.Schema != "" {
		cfg.RuntimeParams["search_path"] = o.Schema + ", public"
	}
	if cfg.RuntimeParams["application_name"] == "" {
		cfg.RuntimeParams["application_name"] = "mercury"
	}
	if o.MaxConns <= 0 {
		o.MaxConns = 20
	}
	if o.MaxIdle <= 0 {
		o.MaxIdle = min(10, o.MaxConns)
	}
	if o.ConnMaxLifetime <= 0 {
		o.ConnMaxLifetime = 30 * time.Minute
	}
	pool := sql.OpenDB(rebindConnector{stdlib.GetConnector(*cfg)})
	pool.SetMaxOpenConns(o.MaxConns)
	pool.SetMaxIdleConns(o.MaxIdle)
	pool.SetConnMaxLifetime(o.ConnMaxLifetime)
	pool.SetConnMaxIdleTime(5 * time.Minute)
	db := &DB{W: pool, R: pool, Dialect: Postgres, pg: cfg, Schema: o.Schema}
	switch strings.ToLower(o.Isolation) {
	case "", "serializable":
		db.isolation = sql.LevelSerializable
	case "repeatable", "repeatable read":
		db.isolation = sql.LevelRepeatableRead
	case "committed", "read committed":
		db.isolation = sql.LevelReadCommitted
	default:
		_ = pool.Close()
		return nil, fmt.Errorf("unknown transaction isolation %q", o.Isolation)
	}
	if err := pool.PingContext(ctx); err != nil {
		_ = pool.Close()
		return nil, fmt.Errorf("open database: %w", errors.New(redact(err.Error(), dsn)))
	}
	return db, nil
}

// redact keeps the password of a DSN out of an error message.
func redact(msg, dsn string) string {
	if cfg, err := pgx.ParseConfig(dsn); err == nil && cfg.Password != "" {
		msg = strings.ReplaceAll(msg, cfg.Password, "xxxxx")
	}
	return msg
}

func openSQLite(ctx context.Context, path string) (*DB, error) {
	path = filepath.ToSlash(path)
	w, err := sql.Open("sqlite", path+"?"+pragmas+"&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	w.SetConnMaxIdleTime(0)

	r, err := sql.Open("sqlite", path+"?"+pragmas+"&_pragma=query_only(1)")
	if err != nil {
		_ = w.Close()
		return nil, err
	}
	r.SetMaxOpenConns(4)
	r.SetMaxIdleConns(1)
	r.SetConnMaxIdleTime(5 * time.Minute)

	db := &DB{W: w, R: r, Dialect: SQLite, Path: path}
	if err := w.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open database: %w", err)
	}
	return db, nil
}

// Close closes both pools.
func (db *DB) Close() error {
	if db.R == db.W {
		return db.W.Close()
	}
	return errors.Join(db.R.Close(), db.W.Close())
}

// Tx runs fn inside a write transaction. On SQLite it is BEGIN IMMEDIATE on
// the single writer connection. On PostgreSQL it is a SERIALIZABLE transaction
// (unless Options.Isolation says otherwise) that is run again from the start
// when the database reports a serialization failure or a deadlock.
//
// fn MUST be safe to run more than once: it may touch the database through tx
// and nothing else that outlives the attempt. Do not append to or fill a slice
// or map declared outside fn, bump an outer counter, send on a channel,
// publish an event, write or delete a file or blob, update a cache, or call
// the network or a model inside fn. Reset such state at the top of fn or build
// it locally and assign it after Tx returns; do effects that must happen once
// after Tx returns nil; make effects that must stay inside idempotent.
// SetRetryDrill (tests) runs every fn twice to catch violations on SQLite.
func (db *DB) Tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	return db.runTx(ctx, db.isolation, fn)
}

// TxCommitted is Tx at READ COMMITTED on PostgreSQL, whatever the pool's
// isolation is; on SQLite it is exactly Tx. Retries, metrics and the retry
// drill are the same, and fn must be retry-safe in the same way.
//
// Use it only for a transaction made of plain inserts, updates by primary key
// and atomic increments or upserts (x = x + 1, INSERT … ON CONFLICT DO
// UPDATE), with no read-then-decide logic: no check of a value that a later
// write depends on, no uniqueness or limit enforced by reading first. Those
// writes are correct at any level, and under SERIALIZABLE concurrent
// increments of one hot row fail with 40001 until attempts run out, while at
// READ COMMITTED they just queue on the row lock.
func (db *DB) TxCommitted(ctx context.Context, fn func(tx *sql.Tx) error) error {
	return db.runTx(ctx, sql.LevelReadCommitted, fn)
}

func (db *DB) runTx(ctx context.Context, level sql.IsolationLevel, fn func(tx *sql.Tx) error) error {
	if retryDrill.Load() {
		// The first attempt behaves as if it hit SQLSTATE 40001: it runs, then
		// is rolled back. The real attempt below is the retry. A real
		// serialization failure in the drill run goes on to the real attempts
		// too, as it would without the drill.
		if err := db.txDrill(ctx, level, fn); err != nil && !retryable(err) {
			return err
		}
	}
	if db.Dialect != Postgres {
		return db.txOnce(ctx, nil, fn)
	}
	var err error
	for attempt := 0; ; attempt++ {
		err = db.txOnce(ctx, &sql.TxOptions{Isolation: level}, fn)
		if err == nil || !retryable(err) || attempt >= 9 || ctx.Err() != nil {
			if err != nil && retryable(err) && attempt >= 9 {
				db.TxGaveUp.Add(1)
			}
			return err
		}
		db.TxRetries.Add(1)
		wait := time.Duration(1<<min(attempt, 6)) * time.Millisecond
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait + time.Duration(rand.Int64N(int64(wait)+1))): //nolint:gosec // retry jitter, not security-sensitive
		}
	}
}

// retryDrill is the test-only switch behind SetRetryDrill. It is off unless a
// test binary starts with MERCURY_TX_RETRY_DRILL=1 or calls SetRetryDrill.
var retryDrill atomic.Bool

func init() {
	// testing.Testing() keeps the environment variable inert in real binaries.
	if testing.Testing() && os.Getenv("MERCURY_TX_RETRY_DRILL") == "1" {
		retryDrill.Store(true)
	}
}

// SetRetryDrill turns the retry drill on or off and returns the previous
// setting. While on, every Tx runs fn once and rolls that attempt back as a
// serialization failure would, then runs it again and commits, on any
// dialect. A closure that is not retry-safe then fails deterministically. For
// tests only; the cost when off is one atomic load.
func SetRetryDrill(on bool) (was bool) { return retryDrill.Swap(on) }

// txDrill runs fn in a transaction and always rolls it back. An error from fn
// is returned as it would be on a real attempt.
func (db *DB) txDrill(ctx context.Context, level sql.IsolationLevel, fn func(tx *sql.Tx) error) error {
	var opts *sql.TxOptions
	if db.Dialect == Postgres {
		opts = &sql.TxOptions{Isolation: level}
	}
	tx, err := db.W.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	err = fn(tx)
	_ = tx.Rollback()
	return err
}

func (db *DB) txOnce(ctx context.Context, opts *sql.TxOptions, fn func(tx *sql.Tx) error) error {
	tx, err := db.W.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// retryable: SQLSTATE 40001 (serialization failure) and 40P01 (deadlock).
func retryable(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == "40001" || pe.Code == "40P01")
}

// migrationLock is the PostgreSQL advisory lock that makes processes started
// together migrate one at a time.
const migrationLock = 7264329101

// Migrate applies pending migrations in version order, each in its own transaction.
// The SQLite and PostgreSQL sets have the same versions and the same tables.
func (db *DB) Migrate(ctx context.Context) (applied int, err error) {
	set, dir, raw := sqliteMigrations, "migrations/sqlite", ""
	if db.PG() {
		set, dir, raw = postgresMigrations, "migrations/postgres", rawMarker
		// One process migrates at a time; the others wait, then find nothing to do.
		lock, err := db.W.Conn(ctx)
		if err != nil {
			return 0, err
		}
		defer func() { _ = lock.Close() }()
		if _, err := lock.ExecContext(ctx, `SELECT pg_advisory_lock(?)`, migrationLock); err != nil {
			return 0, err
		}
		defer func() {
			_, _ = lock.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(?)`, migrationLock)
		}()
	}
	if _, err := db.W.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version BIGINT PRIMARY KEY,
		name TEXT NOT NULL,
		applied_at BIGINT NOT NULL)`); err != nil {
		return 0, err
	}
	done := map[int]bool{}
	rows, err := db.W.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return 0, err
		}
		done[v] = true
	}
	_ = rows.Close()

	files, err := fs.Glob(set, dir+"/*.sql")
	if err != nil {
		return 0, err
	}
	sort.Strings(files)
	for _, f := range files {
		name := filepath.Base(f)
		version, err := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		if err != nil {
			return applied, fmt.Errorf("migration %s: name must start with a number", name)
		}
		if done[version] {
			continue
		}
		body, err := set.ReadFile(f)
		if err != nil {
			return applied, err
		}
		err = db.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, raw+string(body)); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, name, applied_at) VALUES (?, ?, ?)`,
				version, name, time.Now().UnixMilli())
			return err
		})
		if err != nil {
			return applied, fmt.Errorf("migration %s: %w", name, err)
		}
		applied++
	}
	return applied, nil
}

// IsUniqueViolation reports whether err is a unique-constraint failure.
func IsUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code == "23505"
	}
	return strings.Contains(err.Error(), "UNIQUE constraint failed")
}
