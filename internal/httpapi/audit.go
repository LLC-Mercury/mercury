package httpapi

import (
	"encoding/csv"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mercury/internal/identity"
)

func (s *Server) registerAudit(api routeMux) {
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/audit", s.authed(s.listAudit))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/audit/export", s.authed(s.exportAudit))
}

// audit records what the signed-in member just did in the orbit. The work is
// already done, so a failure to write is logged and never fails the request.
func (s *Server) audit(r *http.Request, orbitID, action, target string, meta map[string]any) {
	if err := s.d.Identity.Audit(r.Context(), orbitID, accountID(r), action, target, meta); err != nil {
		s.d.Log.Error("audit write failed", "action", action, "err", err)
	}
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit > 200 {
		limit = 200
	}
	list, next, err := s.d.Identity.ListAudit(r.Context(), r.PathValue("orbitID"), accountID(r),
		identity.AuditQuery{Action: q.Get("action"), Before: q.Get("before"), Limit: limit})
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "next": next})
}

// exportAudit sends the log as CSV, newest first, up to identity.AuditExportMax rows.
func (s *Server) exportAudit(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	list, _, err := s.d.Identity.ListAudit(r.Context(), orbitID, accountID(r),
		identity.AuditQuery{Action: r.URL.Query().Get("action"), Limit: identity.AuditExportMax})
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/csv; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="mercury-audit-`+time.Now().UTC().Format("2006-01-02")+`.csv"`)
	_, _ = w.Write([]byte("\xef\xbb\xbf")) // BOM: spreadsheets then read the text as UTF-8
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"time_utc", "actor_name", "actor_email", "action", "target", "details"})
	for _, e := range list {
		target := e.Target
		if e.TargetLabel != "" {
			target = e.TargetLabel
		}
		_ = cw.Write([]string{
			e.CreatedAt.UTC().Format(time.RFC3339), csvCell(e.ActorName), csvCell(e.ActorEmail),
			csvCell(e.Action), csvCell(target), csvCell(string(e.Meta)),
		})
	}
	cw.Flush()
}

// csvCell stops a spreadsheet from running a cell as a formula: a value that
// starts with = + - @ (or a tab or carriage return) gets a leading apostrophe.
func csvCell(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}
