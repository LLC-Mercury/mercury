package httpapi

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strconv"

	"mercury/internal/filescan"
	"mercury/internal/library"
)

// The file security scan: settings for the orbit's admins, and the plumbing
// that sends every upload through filescan.Service before it is stored.

func (s *Server) registerFileScan(api routeMux) {
	const o = "/api/v1/orbits/{orbitID}/file-scan"
	api.HandleFunc("GET "+o, s.authed(s.getFileScan))
	api.HandleFunc("PUT "+o, s.authed(s.putFileScan))
	api.HandleFunc("GET "+o+"/blocked", s.authed(s.listBlockedFiles))
}

// FileGuard is the hook the library calls with each spooled upload: it runs
// the security scan. maxUpload is the largest accepted file in bytes.
func FileGuard(fs *filescan.Service, maxUpload int64) library.FileGuard {
	return func(ctx context.Context, f library.FileInfo) error {
		return fs.Check(ctx, filescan.Input{OrbitID: f.OrbitID, ActorID: f.Actor, Name: f.Name, Source: f.Source,
			Size: f.Size, R: f.R, Profile: filescan.ProfileDocument, MaxSize: maxUpload})
	}
}

// writeFileRejected answers 422 file_rejected. message is the English reason;
// reason is the rule, which the console turns into words.
func writeFileRejected(w http.ResponseWriter, rej *filescan.Rejected) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]apiError{"error": {Code: "file_rejected", Message: rej.Reason, Field: "file", Reason: rej.Rule}})
}

// fileScanError answers for a scan verdict; false when err is not one.
func (s *Server) fileScanError(w http.ResponseWriter, err error) bool {
	var rej *filescan.Rejected
	if errors.As(err, &rej) {
		writeFileRejected(w, rej)
		return true
	}
	return false
}

// scanPlugin checks an uploaded plugin module (already in memory, 20 MB at most).
func (s *Server) scanPlugin(r *http.Request, orbitID, name string, wasm []byte) error {
	return s.scanPluginAs(r.Context(), orbitID, accountID(r), name, wasm)
}

// scanPluginAs is scanPlugin for a caller that is not a signed-in person (a
// debug upload has no actor).
func (s *Server) scanPluginAs(ctx context.Context, orbitID, actor, name string, wasm []byte) error {
	return s.d.FileScan.Check(ctx, filescan.Input{OrbitID: orbitID, ActorID: actor, Name: name, Source: "plugin",
		Size: int64(len(wasm)), R: bytes.NewReader(wasm), Profile: filescan.ProfilePlugin})
}

func (s *Server) getFileScan(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	set, err := s.d.FileScan.Settings(r.Context(), orbitID, accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	blocked, err := s.d.FileScan.RecentBlocked(r.Context(), orbitID, accountID(r), 50)
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": set, "clamav": s.d.FileScan.Status(r.Context()), "blocked": blocked,
		"max_upload_mb": s.d.MaxUpload >> 20})
}

func (s *Server) putFileScan(w http.ResponseWriter, r *http.Request) {
	var in filescan.Settings
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	set, err := s.d.FileScan.SetSettings(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	s.audit(r, orbitID, "file_scan.update", orbitID, map[string]any{"block_macros": set.BlockMacros, "clamav": set.ClamAV, "fail_mode": set.FailMode})
	writeJSON(w, http.StatusOK, map[string]any{"settings": set})
}

func (s *Server) listBlockedFiles(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.d.FileScan.RecentBlocked(r.Context(), r.PathValue("orbitID"), accountID(r), limit)
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}
