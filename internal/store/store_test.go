package store

import (
	"context"
	"path/filepath"
	"strings"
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

// 0014 rebuilds flow_runs and node_runs to allow the status 'waiting'.
// Running it again over stored rows must keep the rows, the indexes and the
// cascade from runs to node runs.
func TestFlowWaitsMigrationKeepsRuns(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO orbits(id, name, created_at) VALUES ('o1', 'Orbit', 0)`,
		`INSERT INTO flows(id, orbit_id, kind, name, graph_json, created_by, created_at, updated_by, updated_at) VALUES ('f1', 'o1', 'flow', 'F', '{}', 'a', 0, 'a', 0)`,
		`INSERT INTO flow_runs(id, flow_id, orbit_id, version_id, source, account_id, end_user, status, query, inputs_json, outputs_json, answer,
			error, error_node, tokens_in, tokens_out, cost_micros, steps, elapsed_ms, created_at, finished_at)
			VALUES ('r1', 'f1', 'o1', 'v1', 'api', 'a1', 'u', 'succeeded', 'q', '{"a":1}', '{"b":2}', 'ans', 'e', 'n', 3, 4, 5, 6, 7, 8, 9)`,
		`INSERT INTO node_runs(id, run_id, node_id, node_type, title, parent_id, iteration, status, attempt, inputs_json, outputs_json, logs,
			error, handle, tokens_in, tokens_out, seq, started_at, elapsed_ms)
			VALUES ('n1', 'r1', 'llm', 'llm', 'Model', '', 2, 'failed', 3, '{"i":1}', '{"o":1}', 'log', 'err', 'h', 10, 11, 12, 13, 14)`,
		`DROP TABLE flow_waits`,
		`DROP TABLE flow_run_state`,
		`DELETE FROM schema_migrations WHERE version = 14`,
	} {
		if _, err := db.W.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if n, err := db.Migrate(ctx); err != nil || n != 1 {
		t.Fatalf("rerun: %d %v", n, err)
	}
	var status, inputs, outputs, answer, version string
	var cost, finished, elapsed int64
	err := db.R.QueryRow(`SELECT status, inputs_json, outputs_json, answer, version_id, cost_micros, finished_at, elapsed_ms FROM flow_runs WHERE id = 'r1'`).
		Scan(&status, &inputs, &outputs, &answer, &version, &cost, &finished, &elapsed)
	if err != nil || status != "succeeded" || inputs != `{"a":1}` || outputs != `{"b":2}` || answer != "ans" || version != "v1" || cost != 5 || finished != 9 || elapsed != 7 {
		t.Fatalf("run after rebuild: %v %s %s %s", err, status, inputs, outputs)
	}
	var logs, handle string
	var iter, seq, ms int64
	err = db.R.QueryRow(`SELECT logs, handle, iteration, seq, elapsed_ms FROM node_runs WHERE id = 'n1' AND run_id = 'r1'`).Scan(&logs, &handle, &iter, &seq, &ms)
	if err != nil || logs != "log" || handle != "h" || iter != 2 || seq != 12 || ms != 14 {
		t.Fatalf("node run after rebuild: %v", err)
	}
	if _, err := db.W.Exec(`UPDATE flow_runs SET status = 'waiting' WHERE id = 'r1'`); err != nil {
		t.Fatalf("waiting run: %v", err)
	}
	if _, err := db.W.Exec(`UPDATE node_runs SET status = 'waiting' WHERE id = 'n1'`); err != nil {
		t.Fatalf("waiting node run: %v", err)
	}
	if _, err := db.W.Exec(`UPDATE flow_runs SET status = 'nope' WHERE id = 'r1'`); err == nil {
		t.Fatal("unknown statuses must still be refused")
	}
	for _, idx := range []string{"flow_runs_flow", "flow_runs_conversation", "flow_runs_running", "flow_runs_orbit", "node_runs_run",
		"flow_waits_due", "flow_waits_unfed"} {
		var n int
		db.R.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, idx).Scan(&n)
		if n != 1 {
			t.Fatalf("index %s is missing", idx)
		}
	}
	var sql string
	db.R.QueryRow(`SELECT sql FROM sqlite_master WHERE name = 'node_runs'`).Scan(&sql)
	if !strings.Contains(sql, "REFERENCES flow_runs(id)") && !strings.Contains(sql, `REFERENCES "flow_runs"(id)`) {
		t.Fatalf("node_runs points elsewhere: %s", sql)
	}
	// Runs still cascade to node runs, and flows to runs.
	if _, err := db.W.Exec(`DELETE FROM flows WHERE id = 'f1'`); err != nil {
		t.Fatal(err)
	}
	var left int
	db.R.QueryRow(`SELECT (SELECT COUNT(*) FROM flow_runs) + (SELECT COUNT(*) FROM node_runs)`).Scan(&left)
	if left != 0 {
		t.Fatalf("rows left after the flow was deleted: %d", left)
	}
}
