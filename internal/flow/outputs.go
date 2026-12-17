package flow

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"

	"mercury/internal/identity"
)

// A step's outputs up to traceLimit stay in the run's trace in the database.
// Bigger ones go to a stored file (the data directory or object storage), up to maxOutputFile; the
// trace keeps a preview of the start. Past maxOutputFile the output is not
// kept at all (the preview says so); the step itself is not affected, later
// steps still get the whole value.
const traceLimit = 64 << 10

var maxOutputFile = 16 << 20

var fileIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// clipOut bounds a step's outputs for the trace. A big output becomes a
// preview note; its JSON is returned as full when it fits in a file, so the
// recorder can keep it.
func clipOut(m map[string]any) (preview map[string]any, full []byte) {
	if m == nil {
		return nil, nil
	}
	b, err := json.Marshal(m)
	if err != nil || len(b) <= traceLimit {
		return m, nil
	}
	p := clipJSON(b, traceLimit)
	if len(b) > maxOutputFile {
		p["_over_limit"] = true
		p["_limit"] = maxOutputFile
		return p, nil
	}
	return p, b
}

// storeOutput writes one step's full outputs and returns the file's ref:
// <run>/<node run>.json. It reports false when files are off or the write
// failed (the trace then has the preview only).
func (s *Service) storeOutput(runID, nodeRunID string, data []byte) (ref string, ok bool) {
	if s.blobs == nil || !fileIDRe.MatchString(runID) || !fileIDRe.MatchString(nodeRunID) {
		return "", false
	}
	ref = runID + "/" + nodeRunID + ".json"
	if err := s.blobs.Put(context.Background(), ref, bytes.NewReader(data), int64(len(data))); err != nil {
		s.log.Warn("flows: saving a step output", "run", runID, "err", err)
		return "", false
	}
	return ref, true
}

// validRef refuses anything that is not <run>/<node run>.json.
func validRef(ref string) bool {
	run, name, ok := strings.Cut(ref, "/")
	id, isJSON := strings.CutSuffix(name, ".json")
	return ok && isJSON && fileIDRe.MatchString(run) && fileIDRe.MatchString(id)
}

// OutputFile is a step's full outputs, open for reading.
type OutputFile struct {
	io.ReadCloser
	Size int64
}

// OpenOutput opens the full outputs of one step run. Anyone who may read the
// run may read them. It is identity.ErrNotFound when the step's outputs
// were small, were over the size limit, or are gone with an expired run.
func (s *Service) OpenOutput(ctx context.Context, orbitID, actor, flowID, runID, nodeRunID string) (*OutputFile, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	var ref string
	err := s.db.R.QueryRowContext(ctx, `SELECT n.outputs_ref FROM node_runs n JOIN flow_runs r ON r.id = n.run_id
		WHERE n.id = ? AND r.id = ? AND r.flow_id = ? AND r.orbit_id = ?`, nodeRunID, runID, flowID, orbitID).Scan(&ref)
	if err != nil {
		return nil, notFound(err)
	}
	if s.blobs == nil || !validRef(ref) {
		return nil, identity.ErrNotFound
	}
	info, err := s.blobs.Stat(ctx, ref)
	if err != nil {
		return nil, identity.ErrNotFound
	}
	r, err := s.blobs.Get(ctx, ref)
	if err != nil {
		return nil, identity.ErrNotFound
	}
	return &OutputFile{ReadCloser: r, Size: info.Size}, nil
}

// removeRunOutputs deletes the output files of the given runs.
func (s *Service) removeRunOutputs(runIDs []string) {
	if s.blobs == nil {
		return
	}
	ctx := context.Background()
	for _, id := range runIDs {
		if fileIDRe.MatchString(id) {
			_ = s.removeRunFiles(ctx, id)
		}
	}
}

func (s *Service) removeRunFiles(ctx context.Context, runID string) error {
	var keys []string
	if err := s.blobs.List(ctx, runID+"/", func(k string) error { keys = append(keys, k); return nil }); err != nil {
		return err
	}
	var first error
	for _, k := range keys {
		if err := s.blobs.Delete(ctx, k); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// SweepOutputs deletes the output files of runs that no longer exist (the
// retention deleted them, or their flow or orbit went). It returns how many
// runs' files it removed. Keys that are not <run>/<file> are left alone.
func (s *Service) SweepOutputs(ctx context.Context) (int, error) {
	if s.blobs == nil {
		return 0, nil
	}
	runs := map[string]bool{}
	if err := s.blobs.List(ctx, "", func(k string) error {
		if run, _, ok := strings.Cut(k, "/"); ok && fileIDRe.MatchString(run) {
			runs[run] = true
		}
		return ctx.Err()
	}); err != nil {
		return 0, err
	}
	removed := 0
	for run := range runs {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		var one int
		err := s.db.R.QueryRowContext(ctx, `SELECT 1 FROM flow_runs WHERE id = ?`, run).Scan(&one)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return removed, err
		}
		if s.removeRunFiles(ctx, run) == nil {
			removed++
		}
	}
	return removed, nil
}

// OrbitRuns lists the IDs of the orbit's runs. Call it before the orbit is
// deleted, then hand the list to RemoveOutputs.
func (s *Service) OrbitRuns(ctx context.Context, orbitID string) ([]string, error) {
	if s.blobs == nil {
		return nil, nil
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id FROM flow_runs WHERE orbit_id = ?`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// RemoveOutputs deletes the output files of the given runs.
func (s *Service) RemoveOutputs(runIDs []string) { s.removeRunOutputs(runIDs) }
