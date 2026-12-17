// Package storetest opens a fresh, migrated database for a test: a SQLite
// file in a temp directory, or, when MERCURY_TEST_PG is set to a PostgreSQL
// address, a private schema in that server (dropped when the test ends).
package storetest

import (
	"context"
	"path/filepath"
	"testing"

	"mercury/internal/store"
	"mercury/internal/store/pgschema"
)

// PG is the PostgreSQL address tests run against, or "" for SQLite.
func PG() string { return pgschema.DSN() }

// Open returns a database that is NOT migrated; name is the SQLite file name.
// The DB is closed, and the PostgreSQL schema dropped, with the test. It has the
// shape of store.Open so a test changes one call.
func Open(ctx context.Context, t testing.TB, name string) (*store.DB, error) {
	t.Helper()
	if PG() == "" {
		db, err := store.Open(ctx, filepath.Join(t.TempDir(), name))
		if err == nil {
			t.Cleanup(func() { _ = db.Close() })
		}
		return db, err
	}
	// Create the test's temp directory first, as the SQLite branch does, so it
	// is removed last (LIFO) and after cleanups that stop processes using it.
	_ = t.TempDir()
	db, err := store.OpenWith(ctx, PG(), store.Options{Schema: pgschema.New(t), MaxConns: 8})
	if err == nil {
		t.Cleanup(func() { _ = db.Close() })
	}
	return db, err
}

// Second opens another connection pool on the database of db, standing for a
// second process on the same database.
func Second(ctx context.Context, t testing.TB, db *store.DB) *store.DB {
	t.Helper()
	dsn := PG()
	if !db.PG() {
		dsn = db.Path
	}
	db2, err := store.OpenWith(ctx, dsn, store.Options{Schema: db.Schema, MaxConns: 8})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	return db2
}

// Migrated is Open followed by Migrate.
func Migrated(ctx context.Context, t testing.TB, name string) *store.DB {
	t.Helper()
	db, err := Open(ctx, t, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return db
}
