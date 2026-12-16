package connector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"mercury/internal/identity"
)

func debugService(t *testing.T) *Service {
	t.Helper()
	s := permService(t)
	if _, err := s.SetPluginSettings(context.Background(), "o1", "owner", PluginSettings{InstallPolicy: InstallAdmins, DebugPolicy: DebugAdmins}); err != nil {
		t.Fatal(err)
	}
	return s
}

func newKey(t *testing.T, s *Service, name string) (*DebugKey, string) {
	t.Helper()
	k, secret, err := s.CreateDebugKey(context.Background(), "o1", "admin", name, 0)
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	return k, secret
}

func debugUpload(t *testing.T, s *Service, secret string, wasm []byte) *DebugUpload {
	t.Helper()
	ctx := context.Background()
	info, err := s.AuthDebugKey(ctx, secret)
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	up, err := s.UploadDebug(ctx, info, bytes.NewReader(wasm), nil, map[string]string{"greeting": "yo"})
	if err != nil {
		t.Fatalf("debug upload: %v", err)
	}
	return up
}

func TestDebugKeyPolicyAndRoles(t *testing.T) {
	s := permService(t)
	ctx := context.Background()
	// Off by default: nobody makes a key.
	for _, who := range []string{"owner", "admin"} {
		if _, _, err := s.CreateDebugKey(ctx, "o1", who, "k", 0); !errors.Is(err, ErrDebugOff) {
			t.Fatalf("%s with debugging off: %v", who, err)
		}
	}
	s2 := debugService(t)
	for _, who := range []string{"owner", "admin"} {
		if _, _, err := s2.CreateDebugKey(ctx, "o1", who, "k-"+who, 0); err != nil {
			t.Fatalf("%s: %v", who, err)
		}
	}
	for _, who := range []string{"editor", "viewer", "stranger"} {
		if _, _, err := s2.CreateDebugKey(ctx, "o1", who, "k", 0); !errors.Is(err, identity.ErrForbidden) {
			t.Fatalf("%s created a key: %v", who, err)
		}
		if _, err := s2.DebugKeys(ctx, "o1", who); !errors.Is(err, identity.ErrForbidden) {
			t.Fatalf("%s listed keys: %v", who, err)
		}
	}
}

func TestDebugKeyHashedShownOnceCappedAndLimited(t *testing.T) {
	s := debugService(t)
	ctx := context.Background()
	k, secret := newKey(t, s, "laptop")
	if !strings.HasPrefix(secret, "mdk-") || len(secret) < 30 {
		t.Fatalf("secret %q", secret)
	}
	// Only the hash is stored.
	var stored []byte
	var raw string
	if err := s.db.R.QueryRow(`SELECT key_hash, key_hint FROM plugin_debug_keys WHERE id = ?`, k.ID).Scan(&stored, &raw); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(secret))
	if !bytes.Equal(stored, sum[:]) || strings.Contains(string(stored), secret) || raw != secret[len(secret)-4:] {
		t.Fatal("the key is not stored as a hash")
	}
	var rows int
	s.db.R.QueryRow(`SELECT COUNT(*) FROM plugin_debug_keys WHERE key_hash = ? OR key_hint = ? OR name = ?`, []byte(secret), secret, secret).Scan(&rows)
	if rows != 0 {
		t.Fatal("the secret is in the table")
	}
	list, err := s.DebugKeys(ctx, "o1", "admin")
	if err != nil || len(list) != 1 || list[0].Hint != k.Hint {
		t.Fatalf("list: %+v %v", list, err)
	}
	// A key lives at most 7 days, whatever is asked.
	now := time.Now()
	s.now = func() time.Time { return now }
	long, _, err := s.CreateDebugKey(ctx, "o1", "admin", "long", 90*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if d := long.ExpiresAt.Sub(now); d > MaxDebugTTL || d < MaxDebugTTL-time.Minute {
		t.Fatalf("ttl %s", d)
	}
	short, _, err := s.CreateDebugKey(ctx, "o1", "admin", "short", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if d := short.ExpiresAt.Sub(now); d != time.Hour {
		t.Fatalf("short ttl %s", d)
	}
	if _, _, err := s.CreateDebugKey(ctx, "o1", "admin", "x", 30*time.Second); err == nil {
		t.Fatal("a key under a minute was accepted")
	}
	// At most 3 active keys.
	if _, _, err := s.CreateDebugKey(ctx, "o1", "admin", "fourth", 0); !errors.Is(err, ErrTooManyDebugKeys) {
		t.Fatalf("fourth key: %v", err)
	}
	// Revoking frees a slot; expiry does too.
	if err := s.RevokeDebugKey(ctx, "o1", "admin", k.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeDebugKey(ctx, "o1", "admin", k.ID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("second revoke: %v", err)
	}
	if err := s.RevokeDebugKey(ctx, "o1", "editor", short.ID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor revoke: %v", err)
	}
	if _, _, err := s.CreateDebugKey(ctx, "o1", "admin", "fourth", 0); err != nil {
		t.Fatalf("after revoke: %v", err)
	}
	s.now = func() time.Time { return now.Add(2 * time.Hour) } // "short" has expired
	if list, _ := s.DebugKeys(ctx, "o1", "admin"); len(list) != 2 {
		t.Fatalf("active after expiry: %d", len(list))
	}
}

func TestDebugKeyAuth(t *testing.T) {
	s := debugService(t)
	ctx := context.Background()
	k, secret := newKey(t, s, "dev")
	info, err := s.AuthDebugKey(ctx, secret)
	if err != nil || info.OrbitID != "o1" || info.ID != k.ID {
		t.Fatalf("auth: %+v %v", info, err)
	}
	for _, bad := range []string{"", "mdk-", "mdk-nope", secret + "x", strings.ToUpper(secret), "Bearer " + secret, strings.Repeat("a", 500)} {
		if _, err := s.AuthDebugKey(ctx, bad); !errors.Is(err, ErrBadDebugKey) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	// Turning debugging off ends the keys and their plugins.
	debugUpload(t, s, secret, sample(t, "extismtest"))
	if _, err := s.SetPluginSettings(ctx, "o1", "owner", PluginSettings{InstallPolicy: InstallAdmins, DebugPolicy: DebugOff}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AuthDebugKey(ctx, secret); !errors.Is(err, ErrBadDebugKey) {
		t.Fatalf("after policy off: %v", err)
	}
	if list, _ := s.List(ctx, "o1", "viewer"); len(list) != 1 {
		t.Fatalf("debug plugin survived: %d connectors", len(list))
	}
}

func TestDebugUploadValidationAndSlots(t *testing.T) {
	s := debugService(t)
	ctx := context.Background()
	_, secret := newKey(t, s, "dev")
	info, _ := s.AuthDebugKey(ctx, secret)
	// The same validation as a normal upload.
	if _, err := s.UploadDebug(ctx, info, strings.NewReader("not wasm at all"), nil, nil); err == nil {
		t.Fatal("a non-wasm file was accepted")
	}
	if _, err := s.UploadDebug(ctx, info, bytes.NewReader([]byte("\x00asm\x01\x00\x00\x00junk")), []byte(`{"name":"x","tools":[{"name":"t"}]}`), nil); err == nil {
		t.Fatal("a broken module was accepted")
	}
	if _, err := s.UploadDebug(ctx, info, bytes.NewReader(sample(t, "extismtest")), []byte(`{"name":"x","tools":[{"name":"nope"}]}`), nil); err == nil {
		t.Fatal("a tool that is not exported was accepted")
	}
	if _, err := s.UploadDebug(ctx, info, bytes.NewReader(sample(t, "extismtest")), nil, map[string]string{"nosuch": "1"}); err == nil {
		t.Fatal("an unknown setting was accepted")
	}
	// A revoked key cannot upload, even with an already authenticated info.
	k2, secret2 := newKey(t, s, "other")
	info2, _ := s.AuthDebugKey(ctx, secret2)
	if err := s.RevokeDebugKey(ctx, "o1", "admin", k2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UploadDebug(ctx, info2, bytes.NewReader(sample(t, "extismtest")), nil, nil); !errors.Is(err, ErrBadDebugKey) {
		t.Fatalf("revoked key upload: %v", err)
	}

	// Same name, same slot: the connector stays, the build changes.
	first := debugUpload(t, s, secret, sample(t, "extismtest"))
	again := debugUpload(t, s, secret, sample(t, "extismtest"))
	if first.Replaced || !again.Replaced || first.ConnectorID != again.ConnectorID {
		t.Fatalf("slots: %+v %+v", first, again)
	}
	// Another name takes another slot, up to 5.
	for i := 0; i < 4; i++ {
		m := `{"name":"Fixture ` + string(rune('A'+i)) + `","tools":[{"name":"greet","description":"d"}]}`
		if _, err := s.UploadDebug(ctx, info, bytes.NewReader(sample(t, "extismtest")), []byte(m), nil); err != nil {
			t.Fatalf("slot %d: %v", i, err)
		}
	}
	if _, err := s.UploadDebug(ctx, info, bytes.NewReader(sample(t, "extismtest")), []byte(`{"name":"One too many","tools":[{"name":"greet"}]}`), nil); !errors.Is(err, ErrTooManyDebugPlugins) {
		t.Fatalf("sixth slot: %v", err)
	}
}

func TestDebugPluginLifecycleAndExclusion(t *testing.T) {
	s := debugService(t)
	ctx := context.Background()
	k, secret := newKey(t, s, "dev")
	up := debugUpload(t, s, secret, sample(t, "extismtest"))

	// It appears in the tool list, marked.
	list, err := s.List(ctx, "o1", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	var found *Connector
	for i := range list {
		if list[i].ID == up.ConnectorID {
			found = &list[i]
		}
	}
	if found == nil || !found.Debug || found.Kind != KindPlugin || len(found.Tools) != 8 {
		t.Fatalf("listed: %+v", found)
	}
	// Its settings were sealed and not shown.
	if !found.HasSecret || strings.Contains(mustMarshal(found), "yo") {
		t.Fatalf("settings: %+v", found)
	}
	dp, err := s.DebugPlugins(ctx, "o1", "admin")
	if err != nil || len(dp) != 1 || dp[0].KeyName != "dev" || dp[0].ConnectorID != up.ConnectorID {
		t.Fatalf("debug plugins: %+v %v", dp, err)
	}
	if _, err := s.DebugPlugins(ctx, "o1", "editor"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor: %v", err)
	}

	// Normal edits are refused.
	if _, err := s.Update(ctx, "o1", "admin", up.ConnectorID, Input{Name: "x"}); err == nil {
		t.Fatal("a debug plugin was updated by hand")
	}

	// Console: Try works, and the call is recorded with the plugin's log.
	out := tryTool(t, s, up.ConnectorID, "greet", `"orbit"`)
	if out.IsError || out.Text != `yo, "orbit"` {
		t.Fatalf("try: %+v", out)
	}
	tryTool(t, s, up.ConnectorID, "vars", `{}`)
	tryTool(t, s, up.ConnectorID, "fail", `{}`)
	calls, err := s.DebugCalls(ctx, "o1", "admin", up.ConnectorID)
	if err != nil || len(calls) != 3 {
		t.Fatalf("calls: %+v %v", calls, err)
	}
	if calls[0].Tool != "fail" || !calls[0].IsError || !strings.Contains(calls[0].Output, "always fails") {
		t.Fatalf("failed call: %+v", calls[0])
	}
	if calls[1].Tool != "vars" || !strings.Contains(calls[1].Logs, "[info] stored") || calls[1].Output != "v1" {
		t.Fatalf("logs: %+v", calls[1])
	}
	if calls[2].Input != `"orbit"` || calls[2].Output != `yo, "orbit"` {
		t.Fatalf("history: %+v", calls[2])
	}
	if _, err := s.DebugCalls(ctx, "o1", "editor", up.ConnectorID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor calls: %v", err)
	}
	// Only the last 50 are kept.
	for i := 0; i < 55; i++ {
		s.recordDebugCall(mustLoad(t, s, up.ConnectorID), "greet", nil, Output{Text: "x"}, nil, time.Millisecond)
	}
	if calls, _ = s.DebugCalls(ctx, "o1", "admin", up.ConnectorID); len(calls) != maxDebugCalls {
		t.Fatalf("kept %d calls", len(calls))
	}

	// Binding for an app: the console gets the tools, every other caller
	// (public page, Service API, MCP, webhooks and triggers carry no console
	// marker) gets none.
	refs := []Ref{{Connector: up.ConnectorID}, {Connector: Builtin, Tools: []string{"get_time"}}}
	if got, err := s.Bind(WithConsole(ctx), "o1", refs); err != nil || !hasTool(got, "greet") {
		t.Fatalf("console bind: %v %v", err, names(got))
	}
	got, err := s.Bind(ctx, "o1", refs)
	if err != nil || hasTool(got, "greet") || hasTool(got, "count_vowels") {
		t.Fatalf("outside bind: %v %v", err, names(got))
	}

	// Revoking the key removes the plugin, its calls and (once unused) its file.
	if err := s.RevokeDebugKey(ctx, "o1", "admin", k.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.load(ctx, "o1", up.ConnectorID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("plugin survived the key: %v", err)
	}
	var n int
	s.db.R.QueryRow(`SELECT COUNT(*) FROM plugin_debug_calls`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d calls left", n)
	}
	if got, _ := s.Bind(WithConsole(ctx), "o1", refs); hasTool(got, "greet") {
		t.Fatal("tools of a revoked key still bind")
	}
}

func TestDebugPluginGoesWhenKeyExpires(t *testing.T) {
	s := debugService(t)
	ctx := context.Background()
	now := time.Now()
	s.now = func() time.Time { return now }
	k, secret, err := s.CreateDebugKey(ctx, "o1", "admin", "dev", 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_ = k
	up := debugUpload(t, s, secret, sample(t, "extismtest"))
	refs := []Ref{{Connector: up.ConnectorID}}
	if got, _ := s.Bind(WithConsole(ctx), "o1", refs); !hasTool(got, "greet") {
		t.Fatal("tools missing while the key lives")
	}
	s.now = func() time.Time { return now.Add(3 * time.Hour) }
	// Even before anything purges it, an expired key's plugin does not bind.
	if got, _ := s.Bind(WithConsole(ctx), "o1", refs); hasTool(got, "greet") {
		t.Fatal("tools of an expired key bind")
	}
	if _, err := s.AuthDebugKey(ctx, secret); !errors.Is(err, ErrBadDebugKey) {
		t.Fatalf("expired key auth: %v", err)
	}
	// The maintenance sweep removes it.
	if _, err := s.SweepPlugins(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.load(ctx, "o1", up.ConnectorID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("expired plugin survived the sweep: %v", err)
	}
}

func TestDebugPluginCannotExposeEndpoints(t *testing.T) {
	s := debugService(t)
	ctx := context.Background()
	_, secret := newKey(t, s, "dev")
	up := debugUpload(t, s, secret, sample(t, "extismtest"))
	if _, err := s.EnableEndpoint(ctx, "o1", "admin", up.ConnectorID, "echo"); !errors.Is(err, ErrDebugEndpoint) {
		t.Fatalf("enable on a debug plugin: %v", err)
	}
	eps, err := s.Endpoints(ctx, "o1", "admin")
	if err != nil || len(eps) != 0 {
		t.Fatalf("debug endpoints listed: %+v %v", eps, err)
	}
}

func hasTool(list []Bound, name string) bool {
	for _, b := range list {
		if b.Name == name {
			return true
		}
	}
	return false
}

func names(list []Bound) []string {
	var out []string
	for _, b := range list {
		out = append(out, b.Name)
	}
	return out
}

func mustLoad(t *testing.T, s *Service, id string) *Connector {
	t.Helper()
	c, err := s.load(context.Background(), "o1", id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mustMarshal(v any) string {
	b, _ := jsonMarshal(v)
	return string(b)
}

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }
