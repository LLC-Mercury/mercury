package events

import "testing"

func TestPublishDeliversToTopicOnly(t *testing.T) {
	b := NewBus(8)
	a := b.Subscribe("orbit:a", 0)
	defer a.Close()
	b.Publish("orbit:b", "x", 1)
	b.Publish("orbit:a", "y", 2)
	ev := <-a.C
	if ev.Topic != "orbit:a" || ev.Type != "y" {
		t.Fatalf("got %+v", ev)
	}
	select {
	case ev := <-a.C:
		t.Fatalf("unexpected %+v", ev)
	default:
	}
}

func TestResumeReplaysMissedEvents(t *testing.T) {
	b := NewBus(8)
	first := b.Publish("t", "1", nil)
	b.Publish("other", "x", nil)
	b.Publish("t", "2", nil)
	b.Publish("t", "3", nil)
	s := b.Subscribe("t", first.ID)
	defer s.Close()
	if s.Gap || len(s.Replay) != 2 || s.Replay[0].Type != "2" || s.Replay[1].Type != "3" {
		t.Fatalf("replay %+v gap %v", s.Replay, s.Gap)
	}
}

func TestResumeReportsGapWhenRingOverflowed(t *testing.T) {
	b := NewBus(4)
	first := b.Publish("t", "0", nil)
	for i := 0; i < 10; i++ {
		b.Publish("t", "n", nil)
	}
	s := b.Subscribe("t", first.ID)
	defer s.Close()
	if !s.Gap || len(s.Replay) != 4 {
		t.Fatalf("want gap and 4 replayed, got gap=%v n=%d", s.Gap, len(s.Replay))
	}
}

func TestSlowSubscriberIsDropped(t *testing.T) {
	b := NewBus(8)
	s := b.Subscribe("t", 0)
	for i := 0; i < b.bufSz+1; i++ {
		b.Publish("t", "n", nil)
	}
	n := 0
	for range s.C {
		n++
	}
	if n != b.bufSz || b.Subscribers() != 0 {
		t.Fatalf("drained %d, subscribers %d", n, b.Subscribers())
	}
	s.Close() // must not panic after drop
}

func TestPublishLiveSkipsTheRing(t *testing.T) {
	b := NewBus(4)
	s := b.Subscribe("flow:1", 0)
	defer s.Close()
	for i := 0; i < 20; i++ {
		b.PublishLive("flow:1", "aware", i)
	}
	kept := b.Publish("orbit:a", "x", nil)
	if kept.ID != 1 {
		t.Fatalf("live events took IDs: %d", kept.ID)
	}
	got := 0
	for len(s.C) > 0 {
		ev := <-s.C
		if ev.ID != 0 {
			t.Fatalf("live event has ID %d", ev.ID)
		}
		got++
	}
	if got == 0 {
		t.Fatal("subscriber got nothing")
	}
}

func TestResumeWithUnknownIDAsksForRefetch(t *testing.T) {
	b := NewBus(8)
	b.Publish("t", "1", nil)
	s := b.Subscribe("t", 500)
	defer s.Close()
	if !s.Gap || len(s.Replay) != 0 {
		t.Fatalf("gap %v replay %v", s.Gap, s.Replay)
	}
	if b.Transport() != "memory" || b.Health() != nil {
		t.Fatal("a plain bus is memory and healthy")
	}
}
