package main

import (
	"context"
	"testing"

	"mercury/internal/connector"
)

// The console mark of a request survives as the flow run's origin, and only a
// console origin puts it back.
func TestConsoleOriginRoundTrip(t *testing.T) {
	o := consoleOrigin()
	if got := o.Of(context.Background()); got != "" {
		t.Fatalf("a plain context has origin %q", got)
	}
	console := connector.WithConsole(context.Background())
	if got := o.Of(console); got != "console" {
		t.Fatalf("a console request has origin %q", got)
	}
	if !connector.IsConsole(o.Restore(context.Background(), "console")) {
		t.Fatal("the console mark was not restored")
	}
	for _, origin := range []string{"", "web", "api", "mcp", "trigger", "webhook"} {
		if connector.IsConsole(o.Restore(context.Background(), origin)) {
			t.Fatalf("origin %q got the console mark", origin)
		}
	}
}
