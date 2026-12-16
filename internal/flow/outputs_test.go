package flow

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mercury/internal/identity"
)

// bigFlow is Start -> a code step that outputs n bytes of text -> End.
func bigFlow(t *testing.T, s *Service, n int) string {
	t.Helper()
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("big", "code", codeNode{Code: "function main() { return {text: 'x'.repeat(" + itoa(n) + "), n: 1} }",
				Outputs: []Output{{Name: "text", Type: "string"}}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "n", Value: "{{big.n}}"}}}),
		},
		Edges: []Edge{edge("start", "", "big"), edge("big", "", "end")},
	}
	return create(t, s, "flow", g)
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func bigNode(t *testing.T, tr *RunDetail) NodeEvent {
	t.Helper()
	for _, n := range tr.Nodes {
		if n.NodeID == "big" {
			return n
		}
	}
	t.Fatal("no big node in the trace")
	return NodeEvent{}
}

func TestBigOutputGoesToAFile(t *testing.T) {
	dir := t.TempDir()
	s, _, _ := setupWith(t, Options{OutputsDir: dir})
	ctx := context.Background()
	id := bigFlow(t, s, 200_000)
	res, err := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, nil)
	if err != nil || res.Status != "succeeded" {
		t.Fatalf("%+v %v", res, err)
	}
	tr, err := s.RunTrace(ctx, "o1", "vw", id, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	n := bigNode(t, tr)
	if n.Outputs["_truncated"] != true || len(n.Outputs["_preview"].(string)) > traceLimit {
		t.Fatalf("preview: %v", n.Outputs)
	}
	want := "/api/v1/orbits/o1/flows/" + id + "/runs/" + res.RunID + "/nodes/" + n.ID + "/outputs"
	if n.OutputsURL != want || n.OutputsSize < 200_000 {
		t.Fatalf("url %q size %d", n.OutputsURL, n.OutputsSize)
	}
	// A viewer reads the whole thing.
	f, err := s.OpenOutput(ctx, "o1", "vw", id, res.RunID, n.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	body, _ := io.ReadAll(f)
	var full map[string]any
	if err := json.Unmarshal(body, &full); err != nil {
		t.Fatal(err)
	}
	if got := full["text"].(string); len(got) != 200_000 || strings.Trim(got, "x") != "" || int64(len(body)) != n.OutputsSize || f.Size != n.OutputsSize {
		t.Fatalf("full output is wrong: %d bytes", len(body))
	}
	// Later steps got the whole value, not the preview.
	if res.Outputs["n"] != float64(1) {
		t.Fatalf("outputs %v", res.Outputs)
	}
	// Someone outside the orbit, another flow or run, and unknown ids get nothing.
	for _, c := range []struct{ orbit, actor, flow, run, node string }{
		{"o2", "vw", id, res.RunID, n.ID},
		{"o1", "vw", "nope", res.RunID, n.ID},
		{"o1", "vw", id, "nope", n.ID},
		{"o1", "vw", id, res.RunID, "../../x"},
	} {
		if g, err := s.OpenOutput(ctx, c.orbit, c.actor, c.flow, c.run, c.node); err == nil {
			g.Close()
			t.Fatalf("%+v opened", c)
		}
	}
}

func TestSmallOutputHasNoFile(t *testing.T) {
	dir := t.TempDir()
	s, _, _ := setupWith(t, Options{OutputsDir: dir})
	ctx := context.Background()
	id := bigFlow(t, s, 1000)
	res, _ := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, nil)
	tr, _ := s.RunTrace(ctx, "o1", "vw", id, res.RunID)
	n := bigNode(t, tr)
	if n.OutputsURL != "" || n.Outputs["_truncated"] != nil {
		t.Fatalf("%+v", n)
	}
	if _, err := s.OpenOutput(ctx, "o1", "vw", id, res.RunID, n.ID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("err %v", err)
	}
	if es, _ := os.ReadDir(dir); len(es) != 0 {
		t.Fatalf("files written: %v", es)
	}
}

func TestOutputOverTheCapIsNotKept(t *testing.T) {
	old := maxOutputFile
	maxOutputFile = 100 << 10
	t.Cleanup(func() { maxOutputFile = old })
	dir := t.TempDir()
	s, _, _ := setupWith(t, Options{OutputsDir: dir})
	ctx := context.Background()
	id := bigFlow(t, s, 200_000)
	res, _ := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, nil)
	if res.Status != "succeeded" {
		t.Fatalf("the step must still succeed: %+v", res)
	}
	tr, _ := s.RunTrace(ctx, "o1", "vw", id, res.RunID)
	n := bigNode(t, tr)
	if n.Outputs["_over_limit"] != true || n.OutputsURL != "" {
		t.Fatalf("%+v", n)
	}
	if es, _ := os.ReadDir(dir); len(es) != 0 {
		t.Fatalf("files written: %v", es)
	}
}

func TestOutputsWithoutADirectoryKeepThePreview(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	id := bigFlow(t, s, 200_000)
	res, _ := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, nil)
	tr, _ := s.RunTrace(ctx, "o1", "vw", id, res.RunID)
	n := bigNode(t, tr)
	if n.Outputs["_truncated"] != true || n.OutputsURL != "" {
		t.Fatalf("%+v", n)
	}
}

func TestOutputFilesGoWithRuns(t *testing.T) {
	dir := t.TempDir()
	s, _, db := setupWith(t, Options{OutputsDir: dir})
	ctx := context.Background()
	id := bigFlow(t, s, 100_000)
	r1, _ := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, nil)
	r2, _ := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, nil)
	exists := func(run string) bool { _, err := os.Stat(filepath.Join(dir, run)); return err == nil }
	if !exists(r1.RunID) || !exists(r2.RunID) {
		t.Fatal("the output files are missing")
	}
	// The retention deletes a run; the sweep removes its files, not the other's.
	if _, err := db.W.Exec(`DELETE FROM flow_runs WHERE id = ?`, r1.RunID); err != nil {
		t.Fatal(err)
	}
	// Stray things in the directory that are not run folders stay alone.
	_ = os.WriteFile(filepath.Join(dir, "note.txt"), []byte("x"), 0o600)
	n, err := s.SweepOutputs(ctx)
	if err != nil || n != 1 || exists(r1.RunID) || !exists(r2.RunID) {
		t.Fatalf("swept %d, %v", n, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "note.txt")); err != nil {
		t.Fatal("the sweep touched a file that is not a run folder")
	}
	// Deleting the flow deletes the files of its runs at once.
	if err := s.Delete(ctx, "o1", "ed", id); err != nil {
		t.Fatal(err)
	}
	if exists(r2.RunID) {
		t.Fatal("the run's files outlived its flow")
	}
}
