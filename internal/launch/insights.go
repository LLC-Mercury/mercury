package launch

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"time"

	"mercury/internal/identity"
)

// Day is one day of activity.
type Day struct {
	Day       string  `json:"day"`
	Messages  int64   `json:"messages"`
	Runs      int64   `json:"runs"`
	Users     int64   `json:"users"`
	Errors    int64   `json:"errors"`
	TokensIn  int64   `json:"tokens_in"`
	TokensOut int64   `json:"tokens_out"`
	Cost      float64 `json:"cost"`
	LatencyMS int64   `json:"latency_ms"`
	Likes     int64   `json:"likes"`
	Dislikes  int64   `json:"dislikes"`
	Annotated int64   `json:"annotated"`
	// Archived is true when part of the day comes from the log archive's
	// summary: its records were moved to a file and only their numbers remain.
	Archived   bool `json:"archived,omitempty"`
	costMicros int64
	latSum     int64
	latN       int64
}

// AppStat is one app's share of the period.
type AppStat struct {
	App
	Turns    int64   `json:"turns"`
	Users    int64   `json:"users"`
	Cost     float64 `json:"cost"`
	Likes    int64   `json:"likes"`
	Dislikes int64   `json:"dislikes"`
	Errors   int64   `json:"errors"`
}

// Stats is activity over a period, by day and by app.
type Stats struct {
	Days   []Day     `json:"days"`
	Totals Day       `json:"totals"`
	Apps   []AppStat `json:"apps"`
}

// Stats sums up the orbit's (or one app's) activity over the last days.
// tzMinutes shifts day boundaries to the viewer's time zone.
func (s *Service) Stats(ctx context.Context, orbitID, actor, appID string, days, tzMinutes int) (*Stats, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if days < 1 || days > 365 {
		days = 30
	}
	if tzMinutes < -720 || tzMinutes > 840 {
		tzMinutes = 0
	}
	shift := int64(tzMinutes) * 60_000
	const dayMS = 86_400_000
	today := (s.now().UnixMilli() + shift) / dayMS
	first := today - int64(days) + 1
	since := first*dayMS - shift

	out := &Stats{Days: make([]Day, days), Apps: []AppStat{}}
	for i := range out.Days {
		out.Days[i].Day = time.UnixMilli((first + int64(i)) * dayMS).UTC().Format("2006-01-02")
	}
	at := func(day int64) *Day {
		if i := day - first; i >= 0 && i < int64(days) {
			return &out.Days[i]
		}
		return nil
	}
	appMsg, appRun := "", ""
	args := []any{shift, orbitID, since}
	if appID != "" {
		appMsg, appRun = " AND a.id = ?", " AND r.flow_id = ?"
		args = append(args, appID)
	}

	rows, err := s.db.R.QueryContext(ctx, `SELECT (m.created_at + ?) / 86400000, COUNT(*), SUM(CASE WHEN m.status = 'error' THEN 1 ELSE 0 END), SUM(m.tokens_in), SUM(m.tokens_out),
		SUM(COALESCE(m.cost_micros, 0)), SUM(m.latency_ms), SUM(CASE WHEN m.annotation_id IS NOT NULL THEN 1 ELSE 0 END)
		FROM messages m JOIN conversations c ON c.id = m.conversation_id JOIN assistants a ON a.id = c.assistant_id
		WHERE a.orbit_id = ? AND m.created_at >= ?`+appMsg+` GROUP BY 1`, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var day, n, errs, tin, tout, cost, lat, ann int64
		if err := rows.Scan(&day, &n, &errs, &tin, &tout, &cost, &lat, &ann); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return nil, err
		}
		if d := at(day); d != nil {
			d.Messages += n
			d.Errors += errs
			d.TokensIn += tin
			d.TokensOut += tout
			d.costMicros += cost
			d.latSum += lat
			d.latN += n
			d.Annotated += ann
		}
	}
	_ = rows.Close()

	runArgs := []any{shift, orbitID, since}
	if appID != "" {
		runArgs = append(runArgs, appID)
	}
	rows, err = s.db.R.QueryContext(ctx, `SELECT (r.created_at + ?) / 86400000, COUNT(*), SUM(CASE WHEN r.status IN ('failed', 'interrupted') THEN 1 ELSE 0 END), SUM(r.tokens_in), SUM(r.tokens_out),
		SUM(COALESCE(r.cost_micros, 0)), SUM(r.elapsed_ms)
		FROM flow_runs r WHERE r.orbit_id = ? AND r.created_at >= ? AND r.source != 'console'`+appRun+` GROUP BY 1`, runArgs...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var day, n, errs, tin, tout, cost, lat int64
		if err := rows.Scan(&day, &n, &errs, &tin, &tout, &cost, &lat); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return nil, err
		}
		if d := at(day); d != nil {
			d.Runs += n
			d.Errors += errs
			d.TokensIn += tin
			d.TokensOut += tout
			d.costMicros += cost
			d.latSum += lat
			d.latN += n
		}
	}
	_ = rows.Close()

	// People: whoever wrote, from the console, a public page or the API.
	userArgs := []any{shift, orbitID, since}
	if appID != "" {
		userArgs = append(userArgs, appID)
	}
	userArgs = append(userArgs, shift, orbitID, since)
	if appID != "" {
		userArgs = append(userArgs, appID)
	}
	users := `SELECT (m.created_at + ?) / 86400000 AS day, COALESCE(c.end_user, c.account_id) AS who
		FROM messages m JOIN conversations c ON c.id = m.conversation_id JOIN assistants a ON a.id = c.assistant_id
		WHERE a.orbit_id = ? AND m.created_at >= ?` + appMsg + `
		UNION ALL SELECT (r.created_at + ?) / 86400000, COALESCE(r.end_user, r.account_id)
		FROM flow_runs r WHERE r.orbit_id = ? AND r.created_at >= ? AND r.source != 'console'` + appRun
	rows, err = s.db.R.QueryContext(ctx, `SELECT day, COUNT(DISTINCT who) FROM (`+users+`) GROUP BY day`, userArgs...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var day, n int64
		if err := rows.Scan(&day, &n); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return nil, err
		}
		if d := at(day); d != nil {
			d.Users = n
		}
	}
	_ = rows.Close()
	var total int64
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(DISTINCT who) FROM (`+users+`)`, userArgs...).Scan(&total); err != nil {
		return nil, err
	}
	out.Totals.Users = total

	fbArgs := []any{shift, orbitID, since}
	fbApp := ""
	if appID != "" {
		fbApp = " AND app_id = ?"
		fbArgs = append(fbArgs, appID)
	}
	rows, err = s.db.R.QueryContext(ctx, `SELECT (created_at + ?) / 86400000, SUM(CASE WHEN rating = 1 THEN 1 ELSE 0 END), SUM(CASE WHEN rating = -1 THEN 1 ELSE 0 END)
		FROM feedback WHERE orbit_id = ? AND created_at >= ?`+fbApp+` GROUP BY 1`, fbArgs...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var day, likes, dislikes int64
		if err := rows.Scan(&day, &likes, &dislikes); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return nil, err
		}
		if d := at(day); d != nil {
			d.Likes += likes
			d.Dislikes += dislikes
		}
	}
	_ = rows.Close()

	archivedApps, err := s.addArchived(ctx, orbitID, appID, first, days, shift, at, out)
	if err != nil {
		return nil, err
	}

	t := &out.Totals
	t.Day = ""
	for i := range out.Days {
		d := &out.Days[i]
		d.Cost = float64(d.costMicros) / 1e6
		if d.latN > 0 {
			d.LatencyMS = d.latSum / d.latN
		}
		t.Messages += d.Messages
		t.Runs += d.Runs
		t.Errors += d.Errors
		t.TokensIn += d.TokensIn
		t.TokensOut += d.TokensOut
		t.costMicros += d.costMicros
		t.latSum += d.latSum
		t.latN += d.latN
		t.Likes += d.Likes
		t.Dislikes += d.Dislikes
		t.Annotated += d.Annotated
	}
	t.Cost = float64(t.costMicros) / 1e6
	if t.latN > 0 {
		t.LatencyMS = t.latSum / t.latN
	}

	if appID == "" {
		if out.Apps, err = s.appStats(ctx, orbitID, since); err != nil {
			return nil, err
		}
		if out.Apps, err = s.mergeApps(ctx, orbitID, since, out.Apps, archivedApps); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Service) appStats(ctx context.Context, orbitID string, since int64) ([]AppStat, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT app, kind, name, SUM(n), COUNT(DISTINCT who), SUM(cost), SUM(errs) FROM (
			SELECT a.id AS app, 'assistant' AS kind, a.name AS name, 1 AS n, COALESCE(c.end_user, c.account_id) AS who,
				COALESCE(m.cost_micros, 0) AS cost, CASE WHEN m.status = 'error' THEN 1 ELSE 0 END AS errs
			FROM messages m JOIN conversations c ON c.id = m.conversation_id JOIN assistants a ON a.id = c.assistant_id
			WHERE a.orbit_id = ?1 AND m.created_at >= ?2
			UNION ALL SELECT f.id, CASE f.kind WHEN 'chat' THEN 'chat_flow' ELSE 'flow' END, f.name, 1, COALESCE(r.end_user, r.account_id),
				COALESCE(r.cost_micros, 0), CASE WHEN r.status IN ('failed', 'interrupted') THEN 1 ELSE 0 END
			FROM flow_runs r JOIN flows f ON f.id = r.flow_id
			WHERE r.orbit_id = ?1 AND r.created_at >= ?2 AND r.source != 'console'
		) GROUP BY app, kind, name ORDER BY SUM(n) DESC LIMIT 1000`, orbitID, since)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []AppStat{}
	index := map[string]int{}
	for rows.Next() {
		var a AppStat
		var cost int64
		if err := rows.Scan(&a.ID, &a.Kind, &a.Name, &a.Turns, &a.Users, &cost, &a.Errors); err != nil {
			return nil, err
		}
		a.OrbitID, a.Cost = orbitID, float64(cost)/1e6
		index[a.ID] = len(out)
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	fb, err := s.db.R.QueryContext(ctx, `SELECT app_id, SUM(CASE WHEN rating = 1 THEN 1 ELSE 0 END), SUM(CASE WHEN rating = -1 THEN 1 ELSE 0 END) FROM feedback WHERE orbit_id = ? AND created_at >= ? GROUP BY app_id`, orbitID, since)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fb.Close() }()
	for fb.Next() {
		var id string
		var likes, dislikes int64
		if err := fb.Scan(&id, &likes, &dislikes); err != nil {
			return nil, err
		}
		if i, ok := index[id]; ok {
			out[i].Likes, out[i].Dislikes = likes, dislikes
		}
	}
	return out, fb.Err()
}

// Turn is one question and answer, or one flow run, in the logs.
type Turn struct {
	ID             string   `json:"id"`
	AppID          string   `json:"app_id"`
	AppName        string   `json:"app_name"`
	Kind           string   `json:"kind"`
	ConversationID string   `json:"conversation_id,omitempty"`
	Source         string   `json:"source"`
	User           string   `json:"user"`
	Query          string   `json:"query"`
	Inputs         string   `json:"inputs,omitempty"`
	Answer         string   `json:"answer"`
	Status         string   `json:"status"`
	Error          string   `json:"error,omitempty"`
	TokensIn       int64    `json:"tokens_in"`
	TokensOut      int64    `json:"tokens_out"`
	Cost           *float64 `json:"cost,omitempty"`
	LatencyMS      int64    `json:"latency_ms"`
	Rating         int      `json:"rating,omitempty"`
	Comment        string   `json:"comment,omitempty"`
	Annotated      bool     `json:"annotated,omitempty"`
	// Moderated is "input" or "output" when content moderation flagged the
	// turn; ModerationNote is the reason or the checker's own error.
	Moderated      string    `json:"moderated,omitempty"`
	ModerationNote string    `json:"moderation_note,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

// LogFilter narrows the logs.
type LogFilter struct {
	AppID  string
	Source string // console, web, api, mcp, trigger, agent
	Rating string // like, dislike, rated
	Status string // error
	// Moderated keeps only the turns content moderation flagged.
	Moderated bool
	Query     string
	Since     int64  // unix ms; 0 means no lower bound
	Before    int64  // unix ms cursor; 0 means now
	BeforeID  string // id of the last turn shown, so turns sharing Before's millisecond are not skipped
	Limit     int
}

const turnsFrom = `(
	SELECT m.id AS id, a.id AS app_id, a.name AS app_name, 'assistant' AS kind, c.id AS conv, c.source AS source,
		COALESCE(c.end_user, ac.email, '') AS who, m.query AS query, c.inputs_json AS inputs, m.answer AS answer,
		CASE m.status WHEN 'done' THEN 'succeeded' ELSE m.status END AS status, m.error AS error,
		m.tokens_in AS tin, m.tokens_out AS tout, m.cost_micros AS cost, m.latency_ms AS lat, CASE WHEN m.annotation_id IS NOT NULL THEN 1 ELSE 0 END AS ann,
		m.created_at AS at, a.orbit_id AS orbit, m.moderated AS moderated, m.moderation_note AS modnote
	FROM messages m JOIN conversations c ON c.id = m.conversation_id JOIN assistants a ON a.id = c.assistant_id
	LEFT JOIN accounts ac ON ac.id = c.account_id
	UNION ALL
	SELECT r.id, f.id, f.name, CASE f.kind WHEN 'chat' THEN 'chat_flow' ELSE 'flow' END, COALESCE(r.conversation_id, ''), r.source,
		COALESCE(r.end_user, ac.email, ''), r.query, r.inputs_json,
		CASE WHEN r.answer != '' THEN r.answer ELSE r.outputs_json END,
		r.status, r.error, r.tokens_in, r.tokens_out, r.cost_micros, r.elapsed_ms, 0, r.created_at, r.orbit_id, r.moderated, r.moderation_note
	FROM flow_runs r JOIN flows f ON f.id = r.flow_id LEFT JOIN accounts ac ON ac.id = r.account_id
) t LEFT JOIN feedback fb ON fb.target_id = t.id`

func (s *Service) turns(ctx context.Context, orbitID string, f LogFilter, full bool) (*sql.Rows, error) {
	where := []string{"t.orbit = ?"}
	args := []any{orbitID}
	if f.AppID != "" {
		where, args = append(where, "t.app_id = ?"), append(args, f.AppID)
	}
	switch f.Source {
	case "console", "web", "api", "mcp", "trigger", "agent":
		where, args = append(where, "t.source = ?"), append(args, f.Source)
	}
	switch f.Rating {
	case "like":
		where = append(where, "fb.rating = 1")
	case "dislike":
		where = append(where, "fb.rating = -1")
	case "rated":
		where = append(where, "fb.rating IS NOT NULL")
	}
	if f.Status == "error" {
		where = append(where, "t.status IN ('error', 'failed', 'interrupted')")
	}
	if f.Moderated {
		where = append(where, "t.moderated <> ''")
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + escapeLike(q) + "%"
		where = append(where, `(t.query LIKE ? ESCAPE '\' OR t.answer LIKE ? ESCAPE '\' OR t.who LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like)
	}
	if f.Since > 0 {
		where, args = append(where, "t.at >= ?"), append(args, f.Since)
	}
	switch {
	case f.Before > 0 && f.BeforeID != "":
		// Compound cursor: the order below is (at, id), so rows sharing the
		// boundary millisecond continue after the last id shown.
		where, args = append(where, "(t.at < ? OR (t.at = ? AND t.id < ?))"), append(args, f.Before, f.Before, f.BeforeID)
	case f.Before > 0:
		where, args = append(where, "t.at < ?"), append(args, f.Before)
	}
	answer := "substr(t.answer, 1, 400)"
	if full {
		answer = "t.answer"
	}
	limit := f.Limit
	if limit <= 0 || limit > 100_000 {
		limit = 50
	}
	args = append(args, limit)
	return s.db.R.QueryContext(ctx, `SELECT t.id, t.app_id, t.app_name, t.kind, t.conv, t.source, t.who, t.query, t.inputs, `+answer+`,
		t.status, t.error, t.tin, t.tout, t.cost, t.lat, t.ann, t.at, COALESCE(fb.rating, 0), COALESCE(fb.comment, ''), t.moderated, t.modnote
		FROM `+turnsFrom+` WHERE `+strings.Join(where, " AND ")+` ORDER BY t.at DESC, t.id DESC LIMIT ?`, args...)
}

func scanTurn(rows *sql.Rows) (Turn, error) {
	var t Turn
	var cost sql.NullInt64
	var at int64
	err := rows.Scan(&t.ID, &t.AppID, &t.AppName, &t.Kind, &t.ConversationID, &t.Source, &t.User, &t.Query, &t.Inputs, &t.Answer,
		&t.Status, &t.Error, &t.TokensIn, &t.TokensOut, &cost, &t.LatencyMS, &t.Annotated, &at, &t.Rating, &t.Comment, &t.Moderated, &t.ModerationNote)
	if cost.Valid {
		c := float64(cost.Int64) / 1e6
		t.Cost = &c
	}
	if t.Inputs == "{}" {
		t.Inputs = ""
	}
	t.CreatedAt = time.UnixMilli(at)
	return t, err
}

// Logs returns recent turns, newest first.
func (s *Service) Logs(ctx context.Context, orbitID, actor string, f LogFilter) ([]Turn, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	rows, err := s.turns(ctx, orbitID, f, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Turn{}
	for rows.Next() {
		t, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Conversation returns every turn of one conversation, oldest first, in full.
func (s *Service) Conversation(ctx context.Context, orbitID, actor, convID string) ([]Turn, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT t.id, t.app_id, t.app_name, t.kind, t.conv, t.source, t.who, t.query, t.inputs, t.answer,
		t.status, t.error, t.tin, t.tout, t.cost, t.lat, t.ann, t.at, COALESCE(fb.rating, 0), COALESCE(fb.comment, ''), t.moderated, t.modnote
		FROM `+turnsFrom+` WHERE t.orbit = ? AND t.conv = ? ORDER BY t.at LIMIT 1000`, orbitID, convID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Turn{}
	for rows.Next() {
		t, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, identity.ErrNotFound
	}
	return out, nil
}

// csvText keeps a spreadsheet from running text as a formula: a cell that
// starts with = + - @ tab or CR gets a leading apostrophe.
func csvText(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

// Export writes the turns of the last days as CSV or JSON Lines.
func (s *Service) Export(ctx context.Context, orbitID, actor string, f LogFilter, days int, format string, w io.Writer) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	if days < 1 || days > 365 {
		days = 30
	}
	f.Since = s.now().Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
	f.Limit = 100_000
	rows, err := s.turns(ctx, orbitID, f, true)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var cw *csv.Writer
	var enc *json.Encoder
	if format == "jsonl" {
		enc = json.NewEncoder(w)
	} else {
		_, _ = w.Write([]byte("\xef\xbb\xbf")) // so spreadsheet programs read UTF-8
		cw = csv.NewWriter(w)
		_ = cw.Write([]string{"time", "app", "kind", "source", "user", "conversation", "inputs", "query", "answer", "status", "error",
			"tokens_in", "tokens_out", "cost_usd", "latency_ms", "rating", "comment", "ready_answer"})
	}
	for rows.Next() {
		t, err := scanTurn(rows)
		if err != nil {
			return err
		}
		if enc != nil {
			if err := enc.Encode(t); err != nil {
				return err
			}
			continue
		}
		cost := ""
		if t.Cost != nil {
			cost = strconv.FormatFloat(*t.Cost, 'f', 6, 64)
		}
		if err := cw.Write([]string{t.CreatedAt.UTC().Format(time.RFC3339), csvText(t.AppName), t.Kind, t.Source, csvText(t.User), t.ConversationID, csvText(t.Inputs),
			csvText(t.Query), csvText(t.Answer), t.Status, csvText(t.Error), strconv.FormatInt(t.TokensIn, 10), strconv.FormatInt(t.TokensOut, 10), cost,
			strconv.FormatInt(t.LatencyMS, 10), strconv.Itoa(t.Rating), csvText(t.Comment), strconv.FormatBool(t.Annotated)}); err != nil {
			return err
		}
	}
	if cw != nil {
		cw.Flush()
		if err := cw.Error(); err != nil {
			return err
		}
	}
	return rows.Err()
}
