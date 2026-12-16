package httpapi

import (
	"errors"
	"net/http"

	"mercury/internal/pyruntime"
)

// The built-in Python (internal/pyruntime): for the operator of this
// Mercury only, never for orbit members. The routes are not under an orbit,
// so they have no entry in the orbit RBAC table; each handler checks
// isOperator itself, and every change is written to the audit log (without an orbit).

const pyBase = "/api/v1/operator/python"

func (s *Server) registerPython(api routeMux) {
	api.HandleFunc("GET "+pyBase, s.pyOperator(s.pyStatus))
	api.HandleFunc("POST "+pyBase+"/install", s.pyOperator(s.pyInstall))
	api.HandleFunc("GET "+pyBase+"/pool", s.pyOperator(s.pyPool))
	api.HandleFunc("GET "+pyBase+"/packages", s.pyOperator(s.pyPackages))
	api.HandleFunc("POST "+pyBase+"/packages", s.pyOperator(s.pyAddPackage))
	api.HandleFunc("POST "+pyBase+"/packages/rebuild", s.pyOperator(s.pyRebuild))
	api.HandleFunc("DELETE "+pyBase+"/packages/{name}", s.pyOperator(s.pyRemovePackage))
	api.HandleFunc("GET "+pyBase+"/jobs", s.pyOperator(s.pyJobs))
	api.HandleFunc("GET "+pyBase+"/jobs/{jobID}", s.pyOperator(s.pyJob))
}

// pyOperator allows only the operators (MERCURY_OPERATOR_EMAILS).
func (s *Server) pyOperator(h http.HandlerFunc) http.HandlerFunc {
	return s.authed(func(w http.ResponseWriter, r *http.Request) {
		if !s.isOperator(r) {
			writeError(w, http.StatusForbidden, "operator_only", "only the operator of this Mercury can do this")
			return
		}
		h(w, r)
	})
}

// pyBackend is "sidecar" when the step runs on a configured sidecar (the
// managed Python is then not used), else "managed".
func (s *Server) pyBackend() string {
	if s.d.PythonEnabled {
		return "sidecar"
	}
	return "managed"
}

func (s *Server) pyStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"backend": s.pyBackend(),
		"runtime": s.d.Python.Status(),
		"pool":    s.d.Python.PoolStats(),
	})
}

func (s *Server) pyPool(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.d.Python.PoolStats())
}

func (s *Server) pyInstall(w http.ResponseWriter, r *http.Request) {
	if s.pyBackend() == "sidecar" {
		writeError(w, http.StatusConflict, "sidecar_in_use", "this server runs Python steps on a sidecar (MERCURY_PYTHON_SIDECAR_URL); unset it to use the built-in Python")
		return
	}
	if err := s.d.Python.Install(); err != nil {
		s.pyError(w, err)
		return
	}
	s.audit(r, "", "python.install", pyruntime.Release, nil)
	writeJSON(w, http.StatusAccepted, map[string]any{"runtime": s.d.Python.Status()})
}

func (s *Server) pyPackages(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Python.Packages(r.Context())
	if err != nil {
		s.d.Log.Error("python packages", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) pyAddPackage(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Spec string `json:"spec"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	job, err := s.d.Python.AddPackage(r.Context(), in.Spec, accountID(r))
	if err != nil {
		s.pyError(w, err)
		return
	}
	s.audit(r, "", "python.package_add", job.Spec, map[string]any{"job": job.ID})
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job})
}

func (s *Server) pyRemovePackage(w http.ResponseWriter, r *http.Request) {
	job, err := s.d.Python.RemovePackage(r.Context(), r.PathValue("name"))
	if err != nil {
		s.pyError(w, err)
		return
	}
	s.audit(r, "", "python.package_remove", job.Spec, map[string]any{"job": job.ID})
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job})
}

func (s *Server) pyRebuild(w http.ResponseWriter, r *http.Request) {
	job, err := s.d.Python.RebuildEnv()
	if err != nil {
		s.pyError(w, err)
		return
	}
	s.audit(r, "", "python.rebuild", "", map[string]any{"job": job.ID})
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job})
}

func (s *Server) pyJobs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"data": s.d.Python.Jobs()})
}

func (s *Server) pyJob(w http.ResponseWriter, r *http.Request) {
	j, ok := s.d.Python.JobLog(r.PathValue("jobID"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such job (only the last 20 are kept until a restart)")
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) pyError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, pyruntime.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, pyruntime.ErrNotReady):
		writeError(w, http.StatusConflict, "python_not_ready", err.Error())
	case errors.Is(err, pyruntime.ErrAlreadyReady), errors.Is(err, pyruntime.ErrInstalling), errors.Is(err, pyruntime.ErrDisabled):
		writeError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, pyruntime.ErrUnsupported):
		writeError(w, http.StatusUnprocessableEntity, "unsupported", err.Error())
	case errors.Is(err, pyruntime.ErrTooManyJobs):
		writeError(w, http.StatusTooManyRequests, "busy", err.Error())
	default:
		// A bad package spec is the only other error the runtime returns to a caller.
		writeJSON(w, http.StatusUnprocessableEntity, map[string]apiError{"error": {Code: "validation", Message: err.Error(), Field: "spec"}})
	}
}
