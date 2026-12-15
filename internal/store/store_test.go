package store

import (
	"context"
	"path/filepath"
	"testing"
)

// OpenTest opens a fresh migrated database in a temp dir.
func openTest(t *testing.T) *DB {
	t.Helper()
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestMigrateIsIdempotent(t *testing.T) {
	db := openTest(t)
	n, err := db.Migrate(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("second run applied %d, err %v", n, err)
	}
}

func TestPragmasApplied(t *testing.T) {
	db := openTest(t)
	var mode string
	var fk int
	if err := db.W.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if err := db.R.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" || fk != 1 {
		t.Fatalf("journal_mode=%s foreign_keys=%d", mode, fk)
	}
}

func TestReaderIsReadOnly(t *testing.T) {
	db := openTest(t)
	if _, err := db.R.Exec(`INSERT INTO orbits(id, name, created_at) VALUES ('x', 'x', 0)`); err == nil {
		t.Fatal("reader pool must reject writes")
	}
}

func TestUniqueViolation(t *testing.T) {
	db := openTest(t)
	q := `INSERT INTO accounts(id, email, password_hash, name, created_at) VALUES (?, 'a@b.c', 'h', 'n', 0)`
	if _, err := db.W.Exec(q, "1"); err != nil {
		t.Fatal(err)
	}
	_, err := db.W.Exec(q, "2")
	if !IsUniqueViolation(err) {
		t.Fatalf("want unique violation, got %v", err)
	}
}
