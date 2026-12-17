package httpapi

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"mercury/internal/logarchive"
)

// Archived logs: the retention choice, the list of archive files, a streamed
// download and delete. Settings, list and download are for owners and admins;
// deleting an archive is for owners. Download and delete are audited.

func (s *Server) registerLogArchive(api routeMux) {
	const o = "/api/v1/orbits/{orbitID}/log-archive"
	api.HandleFunc("GET "+o, s.authed(s.getLogArchive))
	api.HandleFunc("PUT "+o, s.authed(s.putLogArchive))
	api.HandleFunc("GET "+o+"/files", s.authed(s.listLogArchives))
	api.HandleFunc("GET "+o+"/files/{archiveID}/download", s.authed(s.downloadLogArchive))
	api.HandleFunc("DELETE "+o+"/files/{archiveID}", s.authed(s.deleteLogArchive))
}

func (s *Server) logArchiveError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, logarchive.ErrPending):
		writeError(w, http.StatusConflict, "archive_pending", "the archive is not finished yet")
	case errors.Is(err, logarchive.ErrNoStorage):
		writeError(w, http.StatusServiceUnavailable, "no_storage", "file storage is not available")
	default:
		s.identityError(w, r, err)
	}
}

func (s *Server) getLogArchive(w http.ResponseWriter, r *http.Request) {
	set, last, err := s.d.LogArchive.Get(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.logArchiveError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": set, "last_run": last, "live_choices": logarchive.LiveChoices})
}

func (s *Server) putLogArchive(w http.ResponseWriter, r *http.Request) {
	var in logarchive.Settings
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	if err := s.d.LogArchive.Set(r.Context(), orbitID, accountID(r), in); err != nil {
		s.logArchiveError(w, r, err)
		return
	}
	s.audit(r, orbitID, "log_archive.settings", orbitID, map[string]any{"live_days": in.LiveDays, "archive_days": in.ArchiveDays})
	set, last, err := s.d.LogArchive.Get(r.Context(), orbitID, accountID(r))
	if err != nil {
		s.logArchiveError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": set, "last_run": last, "live_choices": logarchive.LiveChoices})
}

func (s *Server) listLogArchives(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.LogArchive.List(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.logArchiveError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

// downloadLogArchive streams the stored .jsonl.gz as it is: the file is never
// held in memory, and its SHA-256 (the one in the list) is in a header.
func (s *Server) downloadLogArchive(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	a, rc, err := s.d.LogArchive.Open(r.Context(), orbitID, accountID(r), r.PathValue("archiveID"))
	if err != nil {
		s.logArchiveError(w, r, err)
		return
	}
	defer func() { _ = rc.Close() }()
	s.audit(r, orbitID, "log_archive.download", a.ID, map[string]any{"day": a.Day, "part": a.Part, "size": a.Size, "sha256": a.SHA256})
	name := "mercury-logs-" + a.Day + ".jsonl.gz"
	if a.Part > 1 {
		name = "mercury-logs-" + a.Day + "-part" + strconv.Itoa(a.Part) + ".jsonl.gz"
	}
	h := w.Header()
	h.Set("Content-Type", "application/gzip")
	h.Set("Content-Disposition", `attachment; filename="`+name+`"`)
	h.Set("Content-Length", strconv.FormatInt(a.Size, 10))
	h.Set("X-Content-SHA256", a.SHA256)
	h.Set("X-Content-Type-Options", "nosniff")
	_, _ = io.Copy(w, rc)
}

func (s *Server) deleteLogArchive(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	a, err := s.d.LogArchive.Delete(r.Context(), orbitID, accountID(r), r.PathValue("archiveID"))
	if err != nil {
		s.logArchiveError(w, r, err)
		return
	}
	s.audit(r, orbitID, "log_archive.delete", a.ID, map[string]any{"day": a.Day, "part": a.Part, "size": a.Size, "sha256": a.SHA256})
	w.WriteHeader(http.StatusNoContent)
}
