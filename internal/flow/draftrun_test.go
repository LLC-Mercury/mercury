package flow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestLatestDraftRunKeepsValuesAfterReload(t *testing.T) {
	s, _ := setupEnv(t)
	ctx := context.Background()
	id := create(t, s, "flow", envFlow())
	setEnv(t, s, id)

	if d, err := s.LatestDraftRun(ctx, "o1", "ed", id); err != nil || d != nil {
		t.Fatalf("no run yet: %v %v", d, err)
	}
	first, err := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = first
	second, err := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A run by someone else, and a run of the published version, do not count.
	theirs, err := s.Run(ctx, "o1", "vw", id, RunInput{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.LatestDraftRun(ctx, "o1", "ed", id)
	if err != nil || d == nil {
		t.Fatalf("%v %v", d, err)
	}
	if d.ID != second.RunID {
		t.Fatalf("latest run %s, want %s", d.ID, second.RunID)
	}
	var byNode = map[string]NodeEvent{}
	for _, n := range d.Nodes {
		byNode[n.NodeID] = n
	}
	if byNode["tpl"].Outputs["text"] != "hello n=42" || byNode["hdr"].Outputs["auth"] != "Bearer "+redactMark {
		t.Fatalf("%+v", byNode)
	}
	raw, _ := json.Marshal(d)
	if strings.Contains(string(raw), testSecret) {
		t.Fatal("the secret is in the stored run")
	}
	// Everyone sees only their own runs.
	if o, err := s.LatestDraftRun(ctx, "o1", "vw", id); err != nil || o == nil || o.ID != theirs.RunID {
		t.Fatalf("another account: %v %v", o, err)
	}
	// A published run is not a draft run.
	if _, err := s.Publish(ctx, "o1", "ed", id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RunAsApp(ctx, "o1", id, "api", "api:x", RunInput{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	again, _ := s.LatestDraftRun(ctx, "o1", "ed", id)
	if again == nil || again.ID != second.RunID {
		t.Fatalf("a live run took over: %+v", again)
	}
}
