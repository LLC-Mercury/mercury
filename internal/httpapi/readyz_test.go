package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"mercury/internal/blob"
)

type brokenStore struct{ blob.Store }

func (brokenStore) Ping(context.Context) error {
	return errors.New("endpoint http://10.0.0.5:9000 refused")
}

func readyz(t *testing.T, e *env) (int, map[string]any, string) {
	t.Helper()
	resp, err := http.Get(e.srv.URL + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not JSON: %s", b)
	}
	return resp.StatusCode, m, string(b)
}

func TestReadyzReportsParts(t *testing.T) {
	fs := blob.NewFS(t.TempDir())
	e := newEnv(t, func(d *Deps) { d.Storage = fs; d.Mode = "api" })
	code, m, _ := readyz(t, e)
	if code != 200 || m["status"] != "ready" || m["mode"] != "api" {
		t.Fatalf("%d %v", code, m)
	}
	st := m["storage"].(map[string]any)
	ev := m["events"].(map[string]any)
	db := m["database"].(map[string]any)
	if st["backend"] != "fs" || st["status"] != "ok" || ev["backend"] != "memory" || ev["status"] != "ok" || db["status"] != "ok" {
		t.Fatalf("%v", m)
	}
}

func TestReadyzFailsWhenStorageIsDownWithoutLeaking(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Storage = brokenStore{blob.NewFS(t.TempDir())} })
	code, m, raw := readyz(t, e)
	if code != http.StatusServiceUnavailable || m["status"] != "unavailable" || m["storage"].(map[string]any)["status"] != "unavailable" {
		t.Fatalf("%d %v", code, m)
	}
	if strings.Contains(raw, "10.0.0.5") {
		t.Fatalf("the address leaked: %s", raw)
	}
}
