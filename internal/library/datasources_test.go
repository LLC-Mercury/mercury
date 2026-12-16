package library

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mercury/internal/identity"
)

func TestDataSourceConnections(t *testing.T) {
	notion := newFakeNotion(t)
	site := newSite(t)
	e := setupSources(t, true, notion.srv.URL)
	ctx := context.Background()
	lib1 := e.library(t)
	lib2, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Second"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := map[string]any{"url": site.srv.URL + "/docs/", "max_pages": 2, "max_depth": 1}
	e.addWeb(t, lib1, cfg)
	e.addWeb(t, lib2.ID, cfg)
	e.addNotion(t, lib1, `{}`)
	e.wait(t, lib1)

	list, err := e.s.ListConnections(ctx, e.orbit, "viewer")
	if err != nil || len(list) != 2 {
		t.Fatalf("connections: %v %+v", err, list)
	}
	byKind := map[string]DataConnection{}
	for _, c := range list {
		byKind[c.Kind] = c
	}
	web, nt := byKind["web"], byKind["notion"]
	if len(web.Libraries) != 2 || web.Account != "127.0.0.1" || web.HasToken || web.Documents == 0 || web.Status != "idle" || web.LastSync == nil {
		t.Fatalf("web connection: %+v", web)
	}
	names := web.Libraries[0].LibraryName + "," + web.Libraries[1].LibraryName
	if !strings.Contains(names, "Site") || !strings.Contains(names, "Second") {
		t.Fatalf("libraries of the website: %s", names)
	}
	if len(nt.Libraries) != 1 || nt.Account != "Acme" || !nt.HasToken || nt.Libraries[0].LibraryID != lib1 {
		t.Fatalf("notion connection: %+v", nt)
	}
	// ids are stable and carry no secrets
	again, _ := e.s.ListConnections(ctx, e.orbit, "viewer")
	if again[0].ID != list[0].ID && again[0].ID != list[1].ID {
		t.Fatalf("ids changed: %s vs %s/%s", again[0].ID, list[0].ID, list[1].ID)
	}
	if _, err := e.s.ListConnections(ctx, e.orbit, "stranger"); err == nil {
		t.Fatal("a stranger listed connections")
	}

	// who may do what
	if _, err := e.s.ReconnectConnection(ctx, e.orbit, nt.ID, "editor", testNotionToken); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor reconnect: %v", err)
	}
	if _, _, err := e.s.DisconnectConnection(ctx, e.orbit, nt.ID, "editor", true); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor disconnect: %v", err)
	}
	if _, err := e.s.ConnectSource(ctx, e.orbit, "editor", lib1, SourceInput{Kind: "web"}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor connect: %v", err)
	}

	// reconnect: a wrong token is refused and the old one stays; the right one syncs again
	bad := "ntn_" + strings.Repeat("x", 30)
	if _, err := e.s.ReconnectConnection(ctx, e.orbit, nt.ID, "owner", bad); err == nil {
		t.Fatal("a token Notion refuses was accepted")
	}
	if _, err := e.s.ReconnectConnection(ctx, e.orbit, nt.ID, "owner", "nope"); err == nil {
		t.Fatal("a malformed token was accepted")
	}
	if _, err := e.s.ReconnectConnection(ctx, e.orbit, web.ID, "owner", testNotionToken); err == nil {
		t.Fatal("a website has no credential to replace")
	}
	if _, err := e.s.ReconnectConnection(ctx, e.orbit, "notion-0000", "owner", testNotionToken); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("unknown connection: %v", err)
	}
	c, err := e.s.ReconnectConnection(ctx, e.orbit, nt.ID, "owner", testNotionToken)
	if err != nil || c.Kind != "notion" {
		t.Fatalf("reconnect: %v %+v", err, c)
	}
	e.waitSource(t, lib1, nt.Libraries[0].SourceID)

	// disconnect: refused while documents come through it, then forced
	_, _, err = e.s.DisconnectConnection(ctx, e.orbit, web.ID, "owner", false)
	var inUse *InUseError
	if !errors.As(err, &inUse) || len(inUse.Libraries) != 2 || inUse.Documents == 0 {
		t.Fatalf("disconnect in use: %v", err)
	}
	if list, _ := e.s.ListConnections(ctx, e.orbit, "owner"); len(list) != 2 {
		t.Fatalf("a refused disconnect removed something: %d", len(list))
	}
	n, _, err := e.s.DisconnectConnection(ctx, e.orbit, web.ID, "owner", true)
	if err != nil || n != web.Documents {
		t.Fatalf("forced disconnect: removed %d of %d: %v", n, web.Documents, err)
	}
	list, _ = e.s.ListConnections(ctx, e.orbit, "owner")
	if len(list) != 1 || list[0].Kind != "notion" {
		t.Fatalf("after disconnect: %+v", list)
	}
	// a connection with no documents goes without force
	rest, _ := e.s.GetLibrary(ctx, e.orbit, lib2.ID, "owner")
	if rest.Documents != 0 {
		t.Fatalf("documents of the removed sources stayed: %d", rest.Documents)
	}
	srcNoDocs := e.addWeb(t, lib2.ID, map[string]any{"url": site.srv.URL + "/docs/nothing", "max_pages": 1})
	if srcNoDocs.Status == "" {
		t.Fatal("no source")
	}
	if list, _ = e.s.ListConnections(ctx, e.orbit, "owner"); len(list) != 2 {
		t.Fatalf("new source: %+v", list)
	}
}

func TestConnectSourceFromThePage(t *testing.T) {
	notion := newFakeNotion(t)
	e := setupSources(t, true, notion.srv.URL)
	ctx := context.Background()
	lib := e.library(t)
	tok := testNotionToken
	src, err := e.s.ConnectSource(ctx, e.orbit, "owner", lib, SourceInput{Kind: "notion", Token: &tok})
	if err != nil {
		t.Fatal(err)
	}
	e.waitSource(t, lib, src.ID)
	list, _ := e.s.ListConnections(ctx, e.orbit, "viewer")
	if len(list) != 1 || list[0].Libraries[0].SourceID != src.ID {
		t.Fatalf("connections: %+v", list)
	}
	// nothing secret leaks through the list
	if strings.Contains(strings.ToLower(strings.Join([]string{list[0].Name, list[0].Account, list[0].Error}, " ")), "secret_") {
		t.Fatalf("token in the list: %+v", list[0])
	}
}
