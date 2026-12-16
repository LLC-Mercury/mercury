package connector

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type endlessEvents struct {
	line string
	rest string
	read int
}

func (e *endlessEvents) Read(p []byte) (int, error) {
	if e.rest == "" {
		e.rest = e.line
	}
	n := copy(p, e.rest)
	e.rest = e.rest[n:]
	e.read += n
	return n, nil
}

func TestReadEventsCapsOneEvent(t *testing.T) {
	src := &endlessEvents{line: "data: " + strings.Repeat("A", 1<<20) + "\n"}
	err := readEvents(src, func(string, string) bool { return false })
	if err == nil {
		t.Fatal("endless event accepted")
	}
	if src.read > 16<<20 {
		t.Fatalf("read %d MB before giving up", src.read>>20)
	}
}

func TestFailedCreateLeavesNoPooledClient(t *testing.T) {
	s, _ := setup(t, true)
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello"))
	}))
	defer plain.Close()
	_, err := s.Create(context.Background(), "o1", "admin", Input{Kind: KindMCP, Name: "Site", Config: Config{URL: plain.URL}})
	if err == nil {
		t.Fatal("not an MCP server accepted")
	}
	s.mcp.mu.Lock()
	n := len(s.mcp.clients)
	s.mcp.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d clients left in the pool", n)
	}
}
