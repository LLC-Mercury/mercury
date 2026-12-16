package store

import (
	"strings"
	"testing"
)

// Deleting an orbit relies on ON DELETE CASCADE alone. Every table that holds
// an orbit_id must be removed with its orbit: through a foreign key to orbits,
// or through a cascading chain of foreign keys to a table that has one.
func TestEveryOrbitTableCascadesFromOrbits(t *testing.T) {
	db := openTest(t)
	type fk struct{ parent, onDelete string }
	tables := map[string][]fk{}
	hasOrbitCol := map[string]bool{}
	rows, err := db.R.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		names = append(names, n)
	}
	rows.Close()
	for _, n := range names {
		cols, err := db.R.Query(`SELECT name FROM pragma_table_info('` + n + `')`)
		if err != nil {
			t.Fatal(err)
		}
		for cols.Next() {
			var c string
			cols.Scan(&c)
			if c == "orbit_id" {
				hasOrbitCol[n] = true
			}
		}
		cols.Close()
		fks, err := db.R.Query(`SELECT "table", on_delete FROM pragma_foreign_key_list('` + n + `')`)
		if err != nil {
			t.Fatal(err)
		}
		for fks.Next() {
			var f fk
			fks.Scan(&f.parent, &f.onDelete)
			tables[n] = append(tables[n], f)
		}
		fks.Close()
	}
	// DeleteOrbit clears these by hand (identity.orbitOwnedTables).
	clearedByHand := map[string]bool{"audit_log": true, "embedding_cache": true, "qa_cache": true}
	// reaches reports whether a delete of an orbit removes rows of table.
	var reaches func(table string, seen map[string]bool) bool
	reaches = func(table string, seen map[string]bool) bool {
		if seen[table] {
			return false
		}
		seen[table] = true
		for _, f := range tables[table] {
			if !strings.EqualFold(f.onDelete, "CASCADE") {
				continue
			}
			if f.parent == "orbits" || reaches(f.parent, seen) {
				return true
			}
		}
		return false
	}
	for _, n := range names {
		if hasOrbitCol[n] && !clearedByHand[n] && !reaches(n, map[string]bool{}) {
			t.Errorf("table %s holds orbit_id but is not removed when its orbit is deleted", n)
		}
		for _, f := range tables[n] {
			if f.parent == "orbits" && !strings.EqualFold(f.onDelete, "CASCADE") {
				t.Errorf("table %s references orbits with ON DELETE %s", n, f.onDelete)
			}
		}
	}
}
