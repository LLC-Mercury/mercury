package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"mercury/internal/identity"
)

// A step's outputs up to traceLimit stay in the run's trace in the database.
// Bigger ones go to a file in the data directory, up to maxOutputFile; the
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

// storeOutput writes one step's full outputs and returns the file's path
// under the outputs directory. It reports false when files are off or the
// write failed (the trace then has the preview only).
func (s *Service) storeOutput(runID, nodeRunID string, data []byte) (ref string, ok bool) {
	if s.outDir == "" || !fileIDRe.MatchString(runID) || !fileIDRe.MatchString(nodeRunID) {
		return "", false
	}
	dir := filepath.Join(s.outDir, runID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.log.Warn("flows: output directory", "err", err)
		return "", false
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		s.log.Warn("flows: saving a step output", "err", err)
		return "", false
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	final := filepath.Join(dir, nodeRunID+".json")
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), final) != nil {
		_ = os.Remove(tmp.Name())
		s.log.Warn("flows: saving a step output", "run", runID, "err", fmt.Sprint(werr, cerr))
		return "", false
	}
	return runID + "/" + nodeRunID + ".json", true
}

// outputPath turns a stored ref into a path, refusing anything that is not
// <run>/<node run>.json.
func (s *Service) outputPath(ref string) (string, bool) {
	run, name, ok := strings.Cut(ref, "/")
	id, isJSON := strings.CutSuffix(name, ".json")
	if s.outDir == "" || !ok || !isJSON || !fileIDRe.MatchString(run) || !fileIDRe.MatchString(id) {
		return "", false
	}
	return filepath.Join(s.outDir, run, id+".json"), true
}

// OutputFile is a step's full outputs, open for reading.
type OutputFile struct {
	*os.File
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
	path, ok := s.outputPath(ref)
	if !ok {
		return nil, identity.ErrNotFound
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, identity.ErrNotFound
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, identity.ErrNotFound
	}
	return &OutputFile{File: f, Size: st.Size()}, nil
}

// removeRunOutputs deletes the output files of the given runs.
func (s *Service) removeRunOutputs(runIDs []string) {
	if s.outDir == "" {
		return
	}
	for _, id := range runIDs {
		if fileIDRe.MatchString(id) {
			_ = os.RemoveAll(filepath.Join(s.outDir, id))
		}
	}
}

// SweepOutputs deletes the output files of runs that no longer exist (the
// retention deleted them, or their flow or orbit went). It returns how many
// runs' folders it removed.
func (s *Service) SweepOutputs(ctx context.Context) (int, error) {
	if s.outDir == "" {
		return 0, nil
	}
	entries, err := os.ReadDir(s.outDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if !e.IsDir() || !fileIDRe.MatchString(e.Name()) {
			continue
		}
		var one int
		err := s.db.R.QueryRowContext(ctx, `SELECT 1 FROM flow_runs WHERE id = ?`, e.Name()).Scan(&one)
		if err == nil {
			continue
		}
		if err != sql.ErrNoRows {
			return removed, err
		}
		if os.RemoveAll(filepath.Join(s.outDir, e.Name())) == nil {
			removed++
		}
	}
	return removed, nil
}
