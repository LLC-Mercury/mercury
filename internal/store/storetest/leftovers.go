package storetest

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"mercury/internal/store"
)

// Deletion rule (documented where deletions happen, too): when an app, an
// orbit, a library or a connector is deleted, no row anywhere may keep pointing
// at it. A table that can name the parent gets a foreign key with ON DELETE
// CASCADE; a column that may hold one of several parent kinds (app_id is an
// assistant, a flow or a plugin endpoint) has no foreign key and is cleared by
// a delete trigger in the migrations. Leftovers is the test that holds the
// whole schema to that rule, so a table added later is caught.

// Allowed lists the columns that keep pointing at a deleted parent on purpose.
// The value is the reason.
var Allowed = map[string]string{
	"orbit_usage.assistant_id":       "spend history: the money was spent even if the assistant is deleted",
	"user_templates.source_app_id":   "a published template outlives the app it was made from",
	"passages.library_id":            "removed with its document (document_id cascades); library_id is a copy",
	"passage_parents.library_id":     "removed with its document (document_id cascades); library_id is a copy",
	"documents.orbit_id":             "removed with its library (library_id cascades); the store cascade test checks the chain",
	"flow_runs.orbit_id":             "removed with its flow (flow_id cascades); the store cascade test checks the chain",
	"flow_waits.orbit_id":            "removed with its flow (flow_id cascades); the store cascade test checks the chain",
	"plugin_endpoint_calls.orbit_id": "removed with its endpoint (endpoint_id cascades); the store cascade test checks the chain",
	"audit_log.orbit_id":             "orbit deletion clears the audit trail by hand (identity.orbitOwnedTables)",
	"embedding_cache.orbit_id":       "orbit deletion clears it by hand (identity.orbitOwnedTables)",
	"qa_cache.orbit_id":              "orbit deletion clears it by hand (identity.orbitOwnedTables)",
}

// seedOverrides give values a table's constraints need that neither the dummy
// value ("seed", 0) nor the first value of a CHECK (col IN (...)) satisfies.
var seedOverrides = map[string]any{}

var checkIn = regexp.MustCompile(`(?i)(\w+)\s+IN\s*\(\s*(?:'([^']*)'|(-?\d+))`)

type colInfo struct {
	name, typ string
	check     any // the first value a CHECK (name IN (...)) allows
	notNull   bool
	dflt      *string
	pk        int
}

func tableColumns(ctx context.Context, t testing.TB, db *store.DB) map[string][]colInfo {
	t.Helper()
	checks := map[string]map[string]any{}
	if crows, err := db.R.QueryContext(ctx, `SELECT name, sql FROM sqlite_master WHERE type = 'table'`); err == nil {
		for crows.Next() {
			var name, ddl string
			if crows.Scan(&name, &ddl) != nil {
				continue
			}
			for _, m := range checkIn.FindAllStringSubmatch(ddl, -1) {
				if checks[name] == nil {
					checks[name] = map[string]any{}
				}
				if _, seen := checks[name][m[1]]; seen {
					continue
				}
				if m[3] != "" {
					n, _ := strconv.Atoi(m[3])
					checks[name][m[1]] = n
				} else {
					checks[name][m[1]] = m[2]
				}
			}
		}
		_ = crows.Close()
	}
	rows, err := db.R.QueryContext(ctx, `SELECT m.name, p.name, p.type, p."notnull", p.dflt_value, p.pk
		FROM sqlite_master m, pragma_table_info(m.name) p
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' AND m.name NOT LIKE 'passages_fts%' ORDER BY m.name, p.cid`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]colInfo{}
	for rows.Next() {
		var table string
		var c colInfo
		var nn int
		if err := rows.Scan(&table, &c.name, &c.typ, &nn, &c.dflt, &c.pk); err != nil {
			t.Fatal(err)
		}
		c.notNull = nn != 0
		c.check = checks[table][c.name]
		out[table] = append(out[table], c)
	}
	return out
}

// SeedRefs inserts one row into every table that has a column named in refs,
// with that column set to its value, so that a test needs no knowledge of the
// schema to plant rows a deletion must remove. Other required columns get
// dummy values. Foreign keys are off while it runs (the dummy rows have no
// real parents; a row that already exists for the same key is kept); the rows that name the parents in refs are the point. It
// returns the "table.column" pairs it planted. SQLite only: on PostgreSQL the
// test is skipped.
func SeedRefs(ctx context.Context, t testing.TB, db *store.DB, refs map[string]string) []string {
	t.Helper()
	if db.PG() {
		t.Skip("generic seeding needs SQLite (foreign keys are switched off while seeding)")
	}
	conn, err := db.W.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`) }()
	var planted []string
	cols := tableColumns(ctx, t, db)
	tables := make([]string, 0, len(cols))
	for n := range cols {
		tables = append(tables, n)
	}
	sort.Strings(tables)
	for _, table := range tables {
		var names []string
		var args []any
		hit := false
		for _, c := range cols[table] {
			var v any
			if rv, isRef := refs[c.name]; isRef {
				hit = true
				planted = append(planted, table+"."+c.name)
				v = rv
			} else if ov, ok := seedOverrides[table+"."+c.name]; ok {
				v = ov
			} else if c.notNull && c.dflt == nil {
				v = dummy(c)
				if c.check != nil {
					v = c.check
				}
			} else {
				continue
			}
			names = append(names, `"`+c.name+`"`)
			args = append(args, v)
		}
		if !hit {
			continue
		}
		q := `INSERT OR IGNORE INTO "` + table + `"(` + strings.Join(names, ", ") + `) VALUES (` + strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ") + `)` //nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
		if _, err := conn.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("storetest.SeedRefs: cannot plant a row in %s (add its CHECK values to seedOverrides): %v", table, err)
		}
	}
	return planted
}

func dummy(c colInfo) any {
	typ := strings.ToUpper(c.typ)
	switch {
	case strings.Contains(typ, "INT"), strings.Contains(typ, "REAL"), strings.Contains(typ, "NUM"):
		return 0
	case strings.Contains(typ, "BLOB"):
		return []byte{0}
	}
	return "seed"
}

// Leftovers returns the "table.column (n rows)" entries of every table where a
// column named in refs still holds the value given for it, except the columns
// in Allowed. An empty result means the deletion was complete.
func Leftovers(ctx context.Context, t testing.TB, db *store.DB, refs map[string]string) []string {
	t.Helper()
	var out []string
	cols := tableColumns(ctx, t, db)
	tables := make([]string, 0, len(cols))
	for n := range cols {
		tables = append(tables, n)
	}
	sort.Strings(tables)
	for _, table := range tables {
		for _, c := range cols[table] {
			v, ok := refs[c.name]
			if !ok || Allowed[table+"."+c.name] != "" {
				continue
			}
			var n int
			if err := db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM "`+table+`" WHERE "`+c.name+`" = ?`, v).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n > 0 {
				out = append(out, fmt.Sprintf("%s.%s (%d rows)", table, c.name, n))
			}
		}
	}
	return out
}
