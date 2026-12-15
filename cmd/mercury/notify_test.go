package main

import (
	"context"
	"testing"
	"time"

	"mercury/internal/flow"
)

func TestFlowNotifierCapsPerOrbit(t *testing.T) {
	n := newFlowNotifier()
	n.limit = 3
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	n.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if !n.allow("o1") {
			t.Fatalf("send %d refused", i)
		}
	}
	if n.allow("o1") {
		t.Fatal("the fourth send in an hour went through")
	}
	if !n.allow("o2") {
		t.Fatal("another orbit is capped too")
	}
	now = now.Add(61 * time.Minute)
	if !n.allow("o1") {
		t.Fatal("the cap does not reset after an hour")
	}
}

func TestFlowNotifierWithoutChannels(t *testing.T) {
	if err := newFlowNotifier().Notify(context.Background(), flow.Notification{OrbitID: "o1"}); err == nil {
		t.Fatal("no error without a notify service")
	}
}
