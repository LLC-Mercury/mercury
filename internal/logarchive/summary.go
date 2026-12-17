package logarchive

import (
	"bufio"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"sort"

	"mercury/internal/blob"
)

// The daily summary. Archived rows leave the live tables, and Insights reads
// those, so before an archive's rows are deleted the numbers Insights shows are
// written to insight_summary: per archive file, app and source. They name no
// one (people are only counted), so they stay when the archive file expires.
// The numbers are built from the very records that go into the file, so what
// leaves the live tables is exactly what the summary holds.

// sumKey is one row of the summary: an app and the way it was reached.
type sumKey struct{ app, source string }

type sumAcc struct {
	kind                                       string
	answers, runs, errors, duration, timed     int64
	tokensIn, tokensOut, cost, likes, dislikes int64
	moderated, annotated                       int64
	users                                      map[string]struct{}
}

// SummaryRow is one row of insight_summary.
type SummaryRow struct {
	App, Kind, Source                             string
	Answers, Runs, Users, Errors, Duration, Timed int64
	TokensIn, TokensOut, Cost, Likes, Dislikes    int64
	Moderated, Annotated                          int64
}

type convInfo struct {
	app, source, who string
	hasWho           bool
}

type pendingMsg struct {
	id, status, moderated string
	tin, tout, cost, lat  int64
	annotated             bool
}

type rated struct {
	id  string
	key sumKey
}

// aggregator turns the records of one archive (messages with their
// conversations, flow runs) into summary rows. A message comes before its
// conversation in the stream, so it waits for the conversation line.
type aggregator struct {
	convs   map[string]convInfo
	waiting map[string][]pendingMsg
	acc     map[sumKey]*sumAcc
	toRate  []rated
	// rate returns the feedback rating (1 or -1) of each target id that has one.
	rate func(ids []string) (map[string]int, error)
	err  error
}

const rateBatch = 500

func newAggregator(rate func(ids []string) (map[string]int, error)) *aggregator {
	return &aggregator{convs: map[string]convInfo{}, waiting: map[string][]pendingMsg{}, acc: map[sumKey]*sumAcc{}, rate: rate}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func (a *aggregator) at(k sumKey, kind string) *sumAcc {
	c := a.acc[k]
	if c == nil {
		c = &sumAcc{kind: kind, users: map[string]struct{}{}}
		a.acc[k] = c
	}
	return c
}

// add takes one record of the stream (kind as in the archive file).
func (a *aggregator) add(kind string, d map[string]any) {
	switch kind {
	case "conversation":
		id := str(d["id"])
		ci := convInfo{app: str(d["assistant_id"]), source: str(d["source"])}
		// COALESCE(end_user, account_id): an empty end user still counts as one.
		if v, ok := d["end_user"].(string); ok {
			ci.who, ci.hasWho = v, true
		} else if v, ok := d["account_id"].(string); ok {
			ci.who, ci.hasWho = v, true
		}
		a.convs[id] = ci
		for _, m := range a.waiting[id] {
			a.applyMessage(ci, m)
		}
		delete(a.waiting, id)
	case "message":
		m := pendingMsg{id: str(d["id"]), status: str(d["status"]), moderated: str(d["moderated"]),
			tin: asInt(d["tokens_in"]), tout: asInt(d["tokens_out"]), cost: asInt(d["cost_micros"]), lat: asInt(d["latency_ms"]),
			annotated: d["annotation_id"] != nil}
		cid := str(d["conversation_id"])
		if ci, ok := a.convs[cid]; ok {
			a.applyMessage(ci, m)
		} else {
			a.waiting[cid] = append(a.waiting[cid], m)
		}
	case "flow_run":
		k := sumKey{app: str(d["flow_id"]), source: str(d["source"])}
		c := a.at(k, "flow")
		c.runs++
		switch str(d["status"]) {
		case "failed", "interrupted":
			c.errors++
		}
		c.duration += asInt(d["elapsed_ms"])
		c.timed++
		c.tokensIn += asInt(d["tokens_in"])
		c.tokensOut += asInt(d["tokens_out"])
		c.cost += asInt(d["cost_micros"])
		if str(d["moderated"]) != "" {
			c.moderated++
		}
		if v, ok := d["end_user"].(string); ok {
			c.users[v] = struct{}{}
		} else if v, ok := d["account_id"].(string); ok {
			c.users[v] = struct{}{}
		}
		a.queueRating(str(d["id"]), k)
	}
}

func (a *aggregator) applyMessage(ci convInfo, m pendingMsg) {
	k := sumKey{app: ci.app, source: ci.source}
	c := a.at(k, "assistant")
	c.answers++
	if m.status == "error" {
		c.errors++
	}
	c.duration += m.lat
	c.timed++
	c.tokensIn += m.tin
	c.tokensOut += m.tout
	c.cost += m.cost
	if m.annotated {
		c.annotated++
	}
	if m.moderated != "" {
		c.moderated++
	}
	if ci.hasWho {
		c.users[ci.who] = struct{}{}
	}
	a.queueRating(m.id, k)
}

func (a *aggregator) queueRating(id string, k sumKey) {
	if a.rate == nil || id == "" {
		return
	}
	a.toRate = append(a.toRate, rated{id, k})
	if len(a.toRate) >= rateBatch {
		a.flushRatings()
	}
}

func (a *aggregator) flushRatings() {
	if len(a.toRate) == 0 || a.err != nil {
		a.toRate = a.toRate[:0]
		return
	}
	ids := make([]string, len(a.toRate))
	for i, r := range a.toRate {
		ids[i] = r.id
	}
	got, err := a.rate(ids)
	if err != nil {
		a.err = err
		return
	}
	for _, r := range a.toRate {
		switch got[r.id] {
		case 1:
			a.acc[r.key].likes++
		case -1:
			a.acc[r.key].dislikes++
		}
	}
	a.toRate = a.toRate[:0]
}

// rows ends the stream and returns the summary rows in a stable order. A
// message whose conversation never came is counted under no app and dropped.
func (a *aggregator) rows() ([]SummaryRow, error) {
	a.flushRatings()
	if a.err != nil {
		return nil, a.err
	}
	out := make([]SummaryRow, 0, len(a.acc))
	for k, c := range a.acc {
		if k.app == "" {
			continue
		}
		out = append(out, SummaryRow{App: k.app, Kind: c.kind, Source: k.source, Answers: c.answers, Runs: c.runs,
			Users: int64(len(c.users)), Errors: c.errors, Duration: c.duration, Timed: c.timed, TokensIn: c.tokensIn,
			TokensOut: c.tokensOut, Cost: c.cost, Likes: c.likes, Dislikes: c.dislikes, Moderated: c.moderated, Annotated: c.annotated})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].App != out[j].App {
			return out[i].App < out[j].App
		}
		return out[i].Source < out[j].Source
	})
	return out, nil
}

// ratings looks up the feedback on answers and runs. Feedback is never
// archived, so it is read from its own table.
func (s *Service) ratings(ctx context.Context) func(ids []string) (map[string]int, error) {
	return func(ids []string) (map[string]int, error) {
		rows, err := s.db.R.QueryContext(ctx, `SELECT target_id, rating FROM feedback WHERE target_id IN (`+marks(len(ids))+`)`, anys(ids)...) //nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		out := map[string]int{}
		for rows.Next() {
			var id string
			var r int
			if err := rows.Scan(&id, &r); err != nil {
				return nil, err
			}
			out[id] = r
		}
		return out, rows.Err()
	}
}

const summaryInsert = `INSERT INTO insight_summary(archive_id, orbit_id, day, app_id, kind, source, answers, runs, users, errors, duration_ms, timed,
	tokens_in, tokens_out, cost_micros, likes, dislikes, moderated, annotated, settled)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(archive_id, app_id, source) DO UPDATE SET kind = excluded.kind, answers = excluded.answers, runs = excluded.runs,
	users = excluded.users, errors = excluded.errors, duration_ms = excluded.duration_ms, timed = excluded.timed,
	tokens_in = excluded.tokens_in, tokens_out = excluded.tokens_out, cost_micros = excluded.cost_micros, likes = excluded.likes,
	dislikes = excluded.dislikes, moderated = excluded.moderated, annotated = excluded.annotated, settled = excluded.settled`

// writeSummary stores an archive's rows. Running it again for the same archive
// replaces them, so a retried job never counts twice.
func writeSummary(ctx context.Context, tx *sql.Tx, archiveID, orbitID, day string, rows []SummaryRow, settled bool) error {
	flag := 0
	if settled {
		flag = 1
	}
	for _, r := range rows {
		if _, err := tx.ExecContext(ctx, summaryInsert, archiveID, orbitID, day, r.App, r.Kind, r.Source, r.Answers, r.Runs, r.Users, r.Errors,
			r.Duration, r.Timed, r.TokensIn, r.TokensOut, r.Cost, r.Likes, r.Dislikes, r.Moderated, r.Annotated, flag); err != nil {
			return err
		}
	}
	return nil
}

// summarizeFile builds the summary of an archive from its file.
func (s *Service) summarizeFile(ctx context.Context, a Archive) ([]SummaryRow, error) {
	rc, err := s.blobs.Get(ctx, a.key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	zr, err := gzip.NewReader(rc)
	if err != nil {
		return nil, err
	}
	defer func() { _ = zr.Close() }()
	agg := newAggregator(s.ratings(ctx))
	br := bufio.NewReaderSize(zr, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			var l struct {
				Kind string         `json:"kind"`
				Data map[string]any `json:"data"`
			}
			if jerr := json.Unmarshal(line, &l); jerr != nil {
				return nil, jerr
			}
			agg.add(l.Kind, l.Data)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return agg.rows()
}

// backfill writes the summary of complete archives made before summaries
// existed, reading their files, so Insights also covers those days. An archive
// whose file cannot be read is logged and left for the next run.
func (s *Service) backfill(ctx context.Context, orbitID string) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+archiveCols+` FROM log_archives la WHERE orbit_id = ? AND state = ?
		AND NOT EXISTS (SELECT 1 FROM insight_summary i WHERE i.archive_id = la.id) ORDER BY day, part`, orbitID, StateComplete)
	if err != nil {
		s.log.Warn("log archive: looking for archives without a summary", "orbit", orbitID, "err", err)
		return
	}
	var todo []Archive
	for rows.Next() {
		a, err := scanArchive(rows)
		if err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			s.log.Warn("log archive: reading the archive list", "orbit", orbitID, "err", err)
			return
		}
		todo = append(todo, a)
	}
	_ = rows.Close()
	for _, a := range todo {
		if ctx.Err() != nil {
			return
		}
		sum, err := s.summarizeFile(ctx, a)
		if err != nil {
			if !errors.Is(err, blob.ErrNotFound) {
				s.log.Warn("log archive: summarizing an old archive", "orbit", orbitID, "day", a.Day, "part", a.Part, "err", err)
			}
			continue
		}
		err = s.db.Tx(ctx, func(tx *sql.Tx) error { return writeSummary(ctx, tx, a.ID, orbitID, a.Day, sum, true) })
		if err != nil {
			s.log.Warn("log archive: saving the summary of an old archive", "orbit", orbitID, "day", a.Day, "part", a.Part, "err", err)
		}
	}
}
