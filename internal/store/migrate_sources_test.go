package store

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestSourcesKindMigrationKeepsDocuments applies the migrations before 0025,
// makes a source with a document and its passages, then migrates: rebuilding
// library_sources must not cascade to the documents, and 'gdrive' must be a
// valid kind afterwards.
func TestSourcesKindMigrationKeepsDocuments(t *testing.T) {
	sqliteOnly(t)
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.W.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	files, _ := fs.Glob(sqliteMigrations, "migrations/sqlite/*.sql")
	sort.Strings(files)
	for _, f := range files {
		name := filepath.Base(f)
		v, _ := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		if v >= 25 {
			continue
		}
		body, _ := sqliteMigrations.ReadFile(f)
		if err := db.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.Exec(string(body)); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO schema_migrations VALUES (?, ?, ?)`, v, name, time.Now().UnixMilli())
			return err
		}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for _, q := range []string{
		`INSERT INTO orbits(id, name, created_at) VALUES ('o', 'O', 0)`,
		`INSERT INTO libraries(id, orbit_id, name, created_by, created_at, updated_at) VALUES ('l', 'o', 'L', 'u', 0, 0)`,
		`INSERT INTO library_sources(id, orbit_id, library_id, kind, name, created_by, created_at, updated_at) VALUES ('s', 'o', 'l', 'notion', 'N', 'u', 0, 0)`,
		`INSERT INTO documents(id, library_id, orbit_id, name, size, sha256, status, created_by, created_at, updated_at, source_id, source_ref)
			VALUES ('d', 'l', 'o', 'a.md', 1, 'x', 'ready', 'u', 0, 0, 's', 'ref'), ('e', 'l', 'o', 'b.md', 1, 'y', 'ready', 'u', 0, 0, NULL, NULL)`,
		`INSERT INTO passages(document_id, library_id, position, content, tokens, hash) VALUES ('d', 'l', 0, 'one', 1, 'h1')`,
	} {
		if _, err := db.W.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if n, err := db.Migrate(ctx); err != nil || n == 0 {
		t.Fatalf("migrate: %d %v", n, err)
	}
	var docs, passages int
	var src sql.NullString
	db.R.QueryRow(`SELECT COUNT(*) FROM documents`).Scan(&docs)
	db.R.QueryRow(`SELECT COUNT(*) FROM passages`).Scan(&passages)
	db.R.QueryRow(`SELECT source_id FROM documents WHERE id = 'd'`).Scan(&src)
	if docs != 2 || passages != 1 || src.String != "s" {
		t.Fatalf("after migration: %d documents, %d passages, source %q", docs, passages, src.String)
	}
	if _, err := db.W.Exec(`INSERT INTO library_sources(id, orbit_id, library_id, kind, name, created_by, created_at, updated_at) VALUES ('g', 'o', 'l', 'gdrive', 'G', 'u', 0, 0)`); err != nil {
		t.Fatalf("gdrive kind: %v", err)
	}
	// The foreign key from documents still cascades from the rebuilt table.
	if _, err := db.W.Exec(`DELETE FROM library_sources WHERE id = 's'`); err != nil {
		t.Fatal(err)
	}
	db.R.QueryRow(`SELECT COUNT(*) FROM documents`).Scan(&docs)
	if docs != 1 {
		t.Fatalf("deleting the source left %d documents", docs)
	}
}
