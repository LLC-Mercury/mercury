package httpapi

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"mercury/internal/billing"
	"mercury/internal/connector"
	"mercury/internal/egress"
	"mercury/internal/events"
	"mercury/internal/flow"
	"mercury/internal/identity"
	"mercury/internal/jobs"
	"mercury/internal/library"
	"mercury/internal/metrics"
	"mercury/internal/moderation"
	"mercury/internal/notify"
	"mercury/internal/secrets"
	"mercury/internal/store/storetest"
	"mercury/internal/studio"
	"mercury/internal/trigger"
)

// fullServer builds a Server with every optional service switched on, so all
// route groups are registered.
func fullServer(t *testing.T) *Server {
	t.Helper()
	ctx := context.Background()
	db, err := storetest.Open(ctx, t, "api.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	rand.Read(key)
	kr, _ := secrets.NewKeyring(key)
	ids, err := identity.NewService(db, kr, identity.NewPasswordHasher(2), nil)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cl := egress.NewClient(egress.Options{AllowPrivate: true})
	st := studio.New(db, kr, ids, cl, nil)
	q := jobs.NewQueue(db, log)
	flows := flow.New(db, ids, nil, flow.Options{Log: log})
	mod := moderation.New(db, kr, ids, moderation.Options{Client: cl, Log: log})
	conns := connector.New(db, kr, ids, cl, connector.Options{Log: log})
	t.Cleanup(conns.Close)
	d := Deps{
		Log: log, DB: db, Identity: ids, Bus: events.NewBus(64), Studio: st, Metrics: metrics.New(),
		SPA: http.NotFoundHandler(), Version: "test", PublicURL: "http://localhost", AllowSignup: true,
		Library:    library.New(db, ids, st, q, library.Options{FilesDir: filepath.Join(t.TempDir(), "files"), Log: log}),
		Connectors: conns, Flows: flows,
		Triggers:   trigger.New(db, kr, ids, flows, q, trigger.Options{Log: log}),
		Billing:    billing.New(db, nil, billing.Options{}),
		Notify:     notify.New(db, kr, ids, notify.Options{Client: cl, Log: log}),
		Moderation: mod,
	}
	s, _ := build(d)
	return s
}

// Every orbit route must be classified: a route missing from orbitRules
// would be refused to custom-role members, and a stale entry hides a typo.
func TestEveryOrbitRouteIsClassified(t *testing.T) {
	s := fullServer(t)
	registered := map[string]bool{}
	for _, p := range s.routes.patterns {
		key, ok := ruleKey(p)
		if !ok {
			if strings.Contains(p, "{orbitID}") && !orbitExempt[p] {
				t.Errorf("route %q mentions an orbit but is neither classified nor exempt", p)
			}
			continue
		}
		registered[key] = true
		if _, ok := orbitRules[key]; !ok {
			t.Errorf("orbit route %q is not classified in orbitRules", p)
		}
	}
	for key := range orbitRules {
		if !registered[key] {
			t.Errorf("orbitRules has %q, which is not a registered route", key)
		}
	}
	if len(registered) < 100 {
		t.Fatalf("only %d orbit routes found", len(registered))
	}
	for key, rl := range orbitRules {
		for _, a := range rl.areas {
			found := false
			for _, x := range identity.Areas {
				found = found || x == a
			}
			if !found {
				t.Errorf("%q names unknown area %q", key, a)
			}
		}
	}
}
