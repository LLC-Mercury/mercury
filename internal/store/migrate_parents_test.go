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

// TestPassageParentsMigrationKeepsRows applies the migrations before 0018,
// fills a library, then migrates: documents and passages must survive (the
// migration must not rebuild documents, which would cascade to passages).
func TestPassageParentsMigrationKeepsRows(t *testing.T) {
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
		if v >= 18 {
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
		`INSERT INTO documents(id, library_id, orbit_id, name, size, sha256, status, created_by, created_at, updated_at)
			VALUES ('d', 'l', 'o', 'a.txt', 1, 'x', 'ready', 'u', 0, 0), ('e', 'l', 'o', 'b.txt', 1, 'y', 'chunking', 'u', 0, 0)`,
		`INSERT INTO passages(document_id, library_id, position, content, tokens, hash) VALUES ('d', 'l', 0, 'one', 1, 'h1'), ('d', 'l', 1, 'two', 1, 'h2')`,
	} {
		if _, err := db.W.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if n, err := db.Migrate(ctx); err != nil || n == 0 {
		t.Fatalf("migrate: %d %v", n, err)
	}
	var docs, passages, orphans int
	var phase, kind string
	db.R.QueryRow(`SELECT COUNT(*) FROM documents`).Scan(&docs)
	db.R.QueryRow(`SELECT COUNT(*) FROM passages WHERE parent_id IS NULL`).Scan(&passages)
	db.R.QueryRow(`SELECT phase, kind FROM documents WHERE id = 'e'`).Scan(&phase, &kind)
	if docs != 2 || passages != 2 || phase != "" || kind != "" {
		t.Fatalf("after migration: %d documents, %d passages, phase %q kind %q", docs, passages, phase, kind)
	}
	// Parents cascade with their document like passages do.
	if _, err := db.W.Exec(`INSERT INTO passage_parents(document_id, library_id, position, content, tokens) VALUES ('d', 'l', 0, 'parent', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.W.Exec(`UPDATE passages SET parent_id = 1 WHERE document_id = 'd'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.W.Exec(`DELETE FROM documents WHERE id = 'd'`); err != nil {
		t.Fatal(err)
	}
	db.R.QueryRow(`SELECT (SELECT COUNT(*) FROM passage_parents) + (SELECT COUNT(*) FROM passages)`).Scan(&orphans)
	if orphans != 0 {
		t.Fatalf("%d rows left after deleting the document", orphans)
	}
}
