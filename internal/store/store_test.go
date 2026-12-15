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

// 0013 rebuilds the connectors table to allow the kind 'flow'; running it
// again over stored rows must keep every column and the index.
func TestFlowToolsMigrationKeepsConnectors(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	if _, err := db.W.Exec(`INSERT INTO orbits(id, name, created_at) VALUES ('o1', 'Orbit', 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.W.Exec(`INSERT INTO connectors(id, orbit_id, kind, name, description, config_json, spec, enc_auth, auth_hint,
		tools_json, off_json, checked_at, error, created_by, created_at, updated_at)
		VALUES ('c1', 'o1', 'mcp', 'Files', 'd', '{"url":"https://x"}', 's', x'0102', 'abcd', '[{"name":"t"}]', '["t"]', 5, 'e', 'a1', 6, 7)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.W.Exec(`DELETE FROM schema_migrations WHERE version = 13`); err != nil {
		t.Fatal(err)
	}
	if n, err := db.Migrate(ctx); err != nil || n != 1 {
		t.Fatalf("rerun: %d %v", n, err)
	}
	var name, cfg, tools, off, by string
	var enc []byte
	var checked, created, updated int64
	err := db.R.QueryRow(`SELECT name, config_json, enc_auth, tools_json, off_json, checked_at, created_by, created_at, updated_at
		FROM connectors WHERE id = 'c1'`).Scan(&name, &cfg, &enc, &tools, &off, &checked, &by, &created, &updated)
	if err != nil || name != "Files" || cfg != `{"url":"https://x"}` || len(enc) != 2 || tools != `[{"name":"t"}]` || off != `["t"]` ||
		checked != 5 || by != "a1" || created != 6 || updated != 7 {
		t.Fatalf("row after rebuild: %v %s %s %v %s %s", err, name, cfg, enc, tools, off)
	}
	if _, err := db.W.Exec(`INSERT INTO connectors(id, orbit_id, kind, name, created_by, created_at, updated_at)
		VALUES ('c2', 'o1', 'flow', 'Flow', 'a1', 0, 0)`); err != nil {
		t.Fatalf("flow kind: %v", err)
	}
	if _, err := db.W.Exec(`INSERT INTO connectors(id, orbit_id, kind, name, created_by, created_at, updated_at)
		VALUES ('c3', 'o1', 'nope', 'X', 'a1', 0, 0)`); err == nil {
		t.Fatal("unknown kinds must still be refused")
	}
	var idx int
	db.R.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'connectors_orbit'`).Scan(&idx)
	if idx != 1 {
		t.Fatal("index connectors_orbit is missing")
	}
	// The orbit still owns its connectors.
	if _, err := db.W.Exec(`DELETE FROM orbits WHERE id = 'o1'`); err != nil {
		t.Fatal(err)
	}
	var left int
	db.R.QueryRow(`SELECT COUNT(*) FROM connectors`).Scan(&left)
	if left != 0 {
		t.Fatalf("connectors left after the orbit was deleted: %d", left)
	}
}
