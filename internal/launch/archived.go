package launch

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"time"

	"mercury/internal/identity"
)

// Archived periods. The log archive job moves old messages and flow runs into
// files and, before deleting them, writes their daily numbers to
// insight_summary (per archive file, app and source). Insights adds those rows
// to the live ones: the archived rows are gone from the live tables, so nothing
// is counted twice, and only a settled archive (every row deleted) is read.
//
// Two limits, both because the summary names no one and keeps one row per UTC
// day: a summary day is shown on the viewer's calendar day that holds its
// noon, so with a time zone far from UTC the first and last archived hours of a
// day can sit on a neighbouring day (the totals are not affected); and people
// are counted per day, app and source, so a person who came on several days or
// through several apps is counted once for each in the totals of a period that
// includes archived days.

// archivedGroup is one day of one app in the summary.
type archivedGroup struct {
	day                                           string
	app, kind                                     string
	answers, runs, users, errors, duration, timed int64
	tokensIn, tokensOut, cost, annotated          int64
}

// archivedGroups reads the settled summary rows of the days in [from, to]
// (UTC dates, YYYY-MM-DD), for one app or all.
func (s *Service) archivedGroups(ctx context.Context, orbitID, appID, from, to string) ([]archivedGroup, error) {
	q := `SELECT day, app_id, kind, SUM(answers), SUM(runs), SUM(users), SUM(errors), SUM(duration_ms), SUM(timed),
		SUM(tokens_in), SUM(tokens_out), SUM(cost_micros), SUM(annotated)
		FROM insight_summary WHERE orbit_id = ? AND settled = 1 AND day >= ? AND day <= ?
		AND NOT (kind = 'flow' AND source = 'console')` // as for live runs: a flow run from the console is a test, not traffic
	args := []any{orbitID, from, to}
	if appID != "" {
		q += ` AND app_id = ?`
		args = append(args, appID)
	}
	rows, err := s.db.R.QueryContext(ctx, q+` GROUP BY day, app_id, kind`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []archivedGroup
	for rows.Next() {
		var g archivedGroup
		if err := rows.Scan(&g.day, &g.app, &g.kind, &g.answers, &g.runs, &g.users, &g.errors, &g.duration, &g.timed,
			&g.tokensIn, &g.tokensOut, &g.cost, &g.annotated); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// localDay is the viewer's day number (days since the epoch) a UTC summary
// day is shown on: the one holding its noon.
func localDay(utcDay string, shift int64) (int64, bool) {
	t, err := time.Parse("2006-01-02", utcDay)
	if err != nil {
		return 0, false
	}
	return (t.UnixMilli() + 43_200_000 + shift) / 86_400_000, true
}

// addArchived adds the archived days to the live numbers. at returns the day
// of out.Days a viewer's day number belongs to (nil outside the period).
func (s *Service) addArchived(ctx context.Context, orbitID, appID string, first int64, days int, shift int64, at func(int64) *Day, out *Stats) (map[string]*AppStat, error) {
	const dayMS = 86_400_000
	// Two days of slack on each side: the noon rule moves a day by at most one.
	lo := time.UnixMilli((first-2)*dayMS - shift).UTC().Format("2006-01-02")
	hi := time.UnixMilli((first+int64(days)+2)*dayMS - shift).UTC().Format("2006-01-02")
	groups, err := s.archivedGroups(ctx, orbitID, appID, lo, hi)
	if err != nil {
		return nil, err
	}
	byApp := map[string]*AppStat{}
	for _, g := range groups {
		idx, ok := localDay(g.day, shift)
		if !ok {
			continue
		}
		d := at(idx)
		if d == nil {
			continue
		}
		d.Messages += g.answers
		d.Runs += g.runs
		d.Users += g.users
		d.Errors += g.errors
		d.TokensIn += g.tokensIn
		d.TokensOut += g.tokensOut
		d.costMicros += g.cost
		d.latSum += g.duration
		d.latN += g.timed
		d.Annotated += g.annotated
		d.Archived = true
		out.Totals.Users += g.users
		a := byApp[g.app]
		if a == nil {
			a = &AppStat{App: App{ID: g.app, OrbitID: orbitID, Kind: g.kind}}
			byApp[g.app] = a
		}
		a.Turns += g.answers + g.runs
		a.Users += g.users
		a.Errors += g.errors
		a.Cost += float64(g.cost) / 1e6
	}
	return byApp, nil
}

// mergeApps adds the archived numbers of each app to the live list, names the
// apps that have only archived turns, and keeps the 50 busiest.
func (s *Service) mergeApps(ctx context.Context, orbitID string, since int64, live []AppStat, archived map[string]*AppStat) ([]AppStat, error) {
	index := map[string]int{}
	for i, a := range live {
		index[a.ID] = i
	}
	var missing []string
	for id, a := range archived {
		if i, ok := index[id]; ok {
			live[i].Turns += a.Turns
			live[i].Users += a.Users
			live[i].Errors += a.Errors
			live[i].Cost += a.Cost
		} else {
			missing = append(missing, id)
		}
	}
	sort.Strings(missing)
	var added []string
	for _, id := range missing {
		a, err := s.app(ctx, orbitID, id)
		if err != nil {
			continue // deleted since: its rows go with it, this is only a race
		}
		st := *archived[id]
		st.App = *a
		index[id] = len(live)
		live = append(live, st)
		added = append(added, id)
	}
	if len(added) > 0 {
		// Feedback is never archived: the likes of these apps are read live.
		args := []any{orbitID, since}
		for _, id := range added {
			args = append(args, id)
		}
		//nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
		fb, err := s.db.R.QueryContext(ctx, `SELECT app_id, SUM(CASE WHEN rating = 1 THEN 1 ELSE 0 END), SUM(CASE WHEN rating = -1 THEN 1 ELSE 0 END)
			FROM feedback WHERE orbit_id = ? AND created_at >= ? AND app_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(added)), ",")+`) GROUP BY app_id`, args...)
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
			live[index[id]].Likes, live[index[id]].Dislikes = likes, dislikes
		}
		if err := fb.Err(); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(live, func(i, j int) bool { return live[i].Turns > live[j].Turns })
	if len(live) > 50 {
		live = live[:50]
	}
	return live, nil
}

// ArchivedRange is the span of days whose records were moved to the archive.
type ArchivedRange struct {
	From    string `json:"from"`
	Through string `json:"through"`
}

// Archived says which days (UTC dates) have records in the archive, for one app
// or all, or nil when none have. The logs use it to say that older days are
// not empty but archived.
func (s *Service) Archived(ctx context.Context, orbitID, actor, appID string) (*ArchivedRange, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	q := `SELECT MIN(day), MAX(day) FROM insight_summary WHERE orbit_id = ? AND settled = 1`
	args := []any{orbitID}
	if appID != "" {
		q += ` AND app_id = ?`
		args = append(args, appID)
	}
	var from, through sql.NullString
	if err := s.db.R.QueryRowContext(ctx, q, args...).Scan(&from, &through); err != nil {
		return nil, err
	}
	if !from.Valid {
		return nil, nil
	}
	return &ArchivedRange{From: from.String, Through: through.String}, nil
}
