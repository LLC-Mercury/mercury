package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mercury/internal/connector"
	"mercury/internal/egress"
	"mercury/internal/flow"
	"mercury/internal/jobs"
	"mercury/internal/library"
	"mercury/internal/store/storetest"
)

// cleanupEnv has every service whose rows a deletion has to reach.
func cleanupEnv(t *testing.T) (*env, string, string) {
	t.Helper()
	dir := t.TempDir()
	e := newEnv(t, func(d *Deps) {
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		q := jobs.NewQueue(d.DB, log)
		d.Library = library.New(d.DB, d.Identity, d.Studio, q, library.Options{FilesDir: filepath.Join(dir, "files"), Log: log})
		d.Flows = flow.New(d.DB, d.Identity, nil, flow.Options{Log: log, Keys: testKeyring})
		d.Connectors = connector.New(d.DB, testKeyring, d.Identity, egress.NewClient(egress.Options{}), connector.Options{Log: log})
		t.Cleanup(d.Connectors.Close)
	})
	tok, orbit := e.signUp(t, "ann@example.com")
	return e, tok, orbit
}

func requireClean(t *testing.T, e *env, what string, refs map[string]string) {
	t.Helper()
	if left := storetest.Leftovers(context.Background(), t, e.db, refs); len(left) > 0 {
		t.Errorf("after deleting %s these tables still point at it (use a foreign key with ON DELETE CASCADE, or a delete trigger; storetest.Allowed lists the deliberate exceptions):\n  %s",
			what, strings.Join(left, "\n  "))
	}
}

// Every table that points at an app is cleared when the app is deleted, and a
// table added later is caught by the scan: SeedRefs plants a row in each.
func TestDeletingAnAppLeavesNoRows(t *testing.T) {
	e, tok, orbit := cleanupEnv(t)
	ctx := context.Background()
	_, a := e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "Support"})
	_, f := e.do(t, "POST", orbit+"/flows", tok, map[string]string{"name": "Flow", "kind": "flow"})
	asst, fl := a["id"].(string), f["id"].(string)

	planted := storetest.SeedRefs(ctx, t, e.db, map[string]string{"app_id": asst, "assistant_id": asst})
	for _, want := range []string{"app_moderation.app_id", "ip_policy_apps.app_id", "sites.app_id", "feedback.app_id", "annotations.app_id", "completion_batches.assistant_id"} {
		if !hasPlanted(planted, want) {
			t.Fatalf("the scan did not plant %s: %v", want, planted)
		}
	}
	if resp, body := e.do(t, "DELETE", orbit+"/assistants/"+asst, tok, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete assistant: %d %v", resp.StatusCode, body)
	}
	requireClean(t, e, "an assistant", map[string]string{"app_id": asst, "assistant_id": asst})

	storetest.SeedRefs(ctx, t, e.db, map[string]string{"app_id": fl, "flow_id": fl})
	if resp, body := e.do(t, "DELETE", orbit+"/flows/"+fl, tok, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete flow: %d %v", resp.StatusCode, body)
	}
	requireClean(t, e, "a flow", map[string]string{"app_id": fl, "flow_id": fl})
}

func TestDeletingALibraryLeavesNoRows(t *testing.T) {
	e, tok, orbit := cleanupEnv(t)
	_, lib := e.do(t, "POST", orbit+"/libraries", tok, map[string]any{"name": "Справка"})
	id := lib["id"].(string)
	refs := map[string]string{"library_id": id}
	storetest.SeedRefs(context.Background(), t, e.db, refs)
	if resp, body := e.do(t, "DELETE", orbit+"/libraries/"+id, tok, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete library: %d %v", resp.StatusCode, body)
	}
	requireClean(t, e, "a library", refs)
}

func TestDeletingAnOrbitLeavesNoRows(t *testing.T) {
	e, tok, orbit := cleanupEnv(t)
	orbitID := strings.TrimPrefix(orbit, "/api/v1/orbits/")
	e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "Support"})
	refs := map[string]string{"orbit_id": orbitID}
	storetest.SeedRefs(context.Background(), t, e.db, refs)
	if resp, body := e.do(t, "DELETE", orbit, tok, map[string]string{"confirm": "ann"}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete orbit: %d %v", resp.StatusCode, body)
	}
	// Allowed keeps the three tables the service clears by hand out of this
	// scan only because their own clearing is asserted here.
	for _, table := range []string{"audit_log", "embedding_cache", "qa_cache"} {
		var n int
		if err := e.db.R.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE orbit_id = ?`, orbitID).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s still has %d rows of the orbit (%v)", table, n, err)
		}
	}
	requireClean(t, e, "an orbit", refs)
}

func hasPlanted(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Removing a plugin removes its debug calls, its endpoints (with their calls
// and IP policy bindings) and any marketplace install record.
func TestDeletingAPluginLeavesNoRows(t *testing.T) {
	pe := newPluginEnv(t)
	cid := pe.install(t)
	ctx := context.Background()
	ep := pe.enableEndpoint(t, cid, "echo")
	epID, _ := ep["id"].(string)
	refs := map[string]string{"connector_id": cid}
	storetest.SeedRefs(ctx, t, pe.db, refs)
	orbitID := strings.TrimPrefix(pe.orbit, "/api/v1/orbits/")
	if epID == "" {
		if err := pe.db.R.QueryRow(`SELECT id FROM plugin_endpoints WHERE connector_id = ? AND name = 'echo'`, cid).Scan(&epID); err != nil {
			t.Fatalf("endpoint: %v (%v)", err, ep)
		}
	}
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := pe.db.W.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(`INSERT INTO ip_policies(id, orbit_id, name, entries_json, created_by, created_at, updated_at) VALUES ('pol1', ?, 'p', '[]', 'x', 1, 1)`, orbitID)
	mustExec(`INSERT INTO ip_policy_apps(policy_id, app_id, orbit_id, access_point, created_at) VALUES ('pol1', ?, ?, 'endpoint', 1)`, epID, orbitID)
	mustExec(`INSERT INTO marketplace_installs(orbit_id, entry_id, kind, version, ref_kind, ref_id, ref_name, installed_by, installed_at, updated_at)
		VALUES (?, 'e1', 'plugin', '1', 'connector', ?, 'n', 'x', 1, 1)`, orbitID, cid)
	if resp, body := pe.do(t, "DELETE", pe.orbit+"/connectors/"+cid, pe.ann, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete connector: %d %v", resp.StatusCode, body)
	}
	requireClean(t, pe.env, "a plugin connector", map[string]string{"connector_id": cid, "app_id": epID, "ref_id": cid})
}

// The logs say which days were archived, and the stats mark those days.
func TestInsightsSayWhatIsArchived(t *testing.T) {
	e, tok, orbit := cleanupEnv(t)
	orbitID := strings.TrimPrefix(orbit, "/api/v1/orbits/")
	_, a := e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "Support"})
	id := a["id"].(string)
	if _, body := e.do(t, "GET", orbit+"/insights/logs", tok, nil); body["archived"] != nil {
		t.Fatalf("nothing is archived yet: %v", body)
	}
	day := time.Now().UTC().AddDate(0, 0, -10)
	if _, err := e.db.W.Exec(`INSERT INTO insight_summary(archive_id, orbit_id, day, app_id, kind, source, answers, settled) VALUES ('x', ?, ?, ?, 'assistant', 'web', 4, 1)`,
		orbitID, day.Format("2006-01-02"), id); err != nil {
		t.Fatal(err)
	}
	_, body := e.do(t, "GET", orbit+"/insights/logs", tok, nil)
	arch, _ := body["archived"].(map[string]any)
	if arch["from"] != day.Format("2006-01-02") || arch["through"] != day.Format("2006-01-02") {
		t.Fatalf("logs: %v", body)
	}
	_, st := e.do(t, "GET", orbit+"/insights/stats?days=30", tok, nil)
	n := 0
	for _, d := range st["days"].([]any) {
		if d.(map[string]any)["archived"] == true {
			n++
			if d.(map[string]any)["messages"] != float64(4) {
				t.Fatalf("archived day: %v", d)
			}
		}
	}
	if n != 1 {
		t.Fatalf("archived days: %d (%v)", n, st["days"])
	}
}
