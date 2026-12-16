package flow

import (
	"context"
	"io"
	"testing"

	"mercury/internal/blob"
	"mercury/internal/blob/blobtest"
)

// Big step outputs kept in object storage: read back, swept with their runs.
func TestBigOutputsInObjectStorage(t *testing.T) {
	f := blobtest.New("AK", "SK", "us-east-1", "bkt", true)
	defer f.Close()
	st, err := blob.NewS3(blob.S3Config{Endpoint: f.URL, Bucket: "bkt", AccessKey: "AK", SecretKey: "SK", PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	s, _, db := setupWith(t, Options{Blobs: blob.Prefix(st, "flow-outputs/")})
	ctx := context.Background()
	id := bigFlow(t, s, 100_000)
	r1, _ := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, nil)
	r2, _ := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, nil)
	if len(f.Keys()) != 2 {
		t.Fatalf("objects %v", f.Keys())
	}
	tr, _ := s.RunTrace(ctx, "o1", "vw", id, r1.RunID)
	n := bigNode(t, tr)
	o, err := s.OpenOutput(ctx, "o1", "vw", id, r1.RunID, n.ID)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(o)
	o.Close()
	if int64(len(body)) != n.OutputsSize || o.Size != n.OutputsSize {
		t.Fatalf("read %d bytes, size %d / %d", len(body), o.Size, n.OutputsSize)
	}
	if _, err := db.W.Exec(`DELETE FROM flow_runs WHERE id = ?`, r1.RunID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.SweepOutputs(ctx); err != nil || n != 1 || len(f.Keys()) != 1 {
		t.Fatalf("swept %d, %v, left %v", n, err, f.Keys())
	}
	if err := s.Delete(ctx, "o1", "ed", id); err != nil {
		t.Fatal(err)
	}
	if len(f.Keys()) != 0 {
		t.Fatalf("left %v", f.Keys())
	}
	_ = r2
	if f.BadSignatures() != 0 {
		t.Fatal("bad signatures")
	}
}
