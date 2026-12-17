package httpapi

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"mercury/internal/billing"
	"mercury/internal/studio"
)

// Agents are assistants of kind "agent" (see studio/agents.go): they share the
// assistants' endpoints for settings, publishing, chat, logs and keys. These
// routes add the agent list, skills, strategies, attached files and Build.

func (s *Server) registerAgents(api routeMux) {
	const o = "/api/v1/orbits/{orbitID}"
	api.HandleFunc("GET /api/v1/agent-strategies", s.authed(s.listStrategies))
	api.HandleFunc("GET "+o+"/agents", s.authed(s.listAgents))
	api.HandleFunc("POST "+o+"/agents", s.authed(s.createAgent))
	api.HandleFunc("GET "+o+"/skills", s.authed(s.listSkills))
	api.HandleFunc("POST "+o+"/skills", s.authed(s.createSkill))
	api.HandleFunc("POST "+o+"/skills/upload", s.authed(s.uploadSkill))
	api.HandleFunc("GET "+o+"/skills/{skillID}", s.authed(s.getSkill))
	api.HandleFunc("PUT "+o+"/skills/{skillID}", s.authed(s.updateSkill))
	api.HandleFunc("DELETE "+o+"/skills/{skillID}", s.authed(s.deleteSkill))
	api.HandleFunc("GET "+o+"/skills/{skillID}/export", s.authed(s.exportSkill))
	api.HandleFunc("GET "+o+"/assistants/{assistantID}/files", s.authed(s.listAgentFiles))
	api.HandleFunc("POST "+o+"/assistants/{assistantID}/files", s.authed(s.uploadAgentFile))
	api.HandleFunc("DELETE "+o+"/assistants/{assistantID}/files/{fileID}", s.authed(s.deleteAgentFile))
	api.HandleFunc("POST "+o+"/assistants/{assistantID}/build", s.authed(s.buildAgent))
}

// isAgentUpload reports a skill or agent-file upload: a multipart body.
func isAgentUpload(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/orbits/") &&
		(strings.HasSuffix(r.URL.Path, "/skills/upload") ||
			(strings.HasSuffix(r.URL.Path, "/files") && strings.Contains(r.URL.Path, "/assistants/")))
}

func (s *Server) agentError(w http.ResponseWriter, r *http.Request, err error) {
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe):
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the file is too large")
	case errors.Is(err, studio.ErrFilesUnavailable):
		writeError(w, http.StatusNotImplemented, "files_unavailable", "file storage is not available on this server")
	default:
		s.studioError(w, r, err)
	}
}

func (s *Server) listStrategies(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"data": studio.Strategies()})
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Studio.ListAgents(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) createAgent(w http.ResponseWriter, r *http.Request) {
	var in studio.AgentInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	if !s.planGate(w, r, orbitID, billing.LimitAssistants, 1) {
		return
	}
	a, err := s.d.Studio.CreateAgent(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "assistant.created", map[string]string{"id": a.ID})
	writeJSON(w, http.StatusCreated, a)
}

// ---- skills ----

func (s *Server) listSkills(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Studio.ListSkills(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) createSkill(w http.ResponseWriter, r *http.Request) {
	var in studio.SkillInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	sk, err := s.d.Studio.CreateSkill(r.Context(), r.PathValue("orbitID"), accountID(r), in)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.audit(r, r.PathValue("orbitID"), "skill.create", sk.ID, map[string]any{"name": sk.Name})
	writeJSON(w, http.StatusCreated, sk)
}

func (s *Server) getSkill(w http.ResponseWriter, r *http.Request) {
	sk, err := s.d.Studio.GetSkill(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("skillID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sk)
}

func (s *Server) updateSkill(w http.ResponseWriter, r *http.Request) {
	var in studio.SkillInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	sk, err := s.d.Studio.UpdateSkill(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("skillID"), in)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sk)
}

func (s *Server) deleteSkill(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("skillID")
	if err := s.d.Studio.DeleteSkill(r.Context(), orbitID, accountID(r), id); err != nil {
		s.studioError(w, r, err)
		return
	}
	s.audit(r, orbitID, "skill.delete", id, nil)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) exportSkill(w http.ResponseWriter, r *http.Request) {
	sk, err := s.d.Studio.GetSkill(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("skillID"))
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="SKILL.md"`)
	_, _ = io.WriteString(w, studio.RenderSkillMD(studio.SkillInput{Name: sk.Name, Description: sk.Description, Body: sk.Body}))
}

// formFile reads the "file" part of a multipart request, at most max bytes.
func formFile(r *http.Request, max int64) (name string, data []byte, err error) {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "multipart/form-data" {
		return "", nil, errBadUpload
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return "", nil, errBadUpload
	}
	for {
		part, err := mr.NextPart()
		if err != nil {
			return "", nil, errBadUpload
		}
		if part.FormName() != "file" || part.FileName() == "" {
			_ = part.Close()
			continue
		}
		data, err := io.ReadAll(io.LimitReader(part, max+1))
		name := part.FileName()
		_ = part.Close()
		if err != nil {
			return "", nil, err
		}
		if int64(len(data)) > max {
			return "", nil, &http.MaxBytesError{Limit: max}
		}
		return name, data, nil
	}
}

var errBadUpload = errors.New("send the file as multipart/form-data in the field \"file\"")

func (s *Server) uploadSkill(w http.ResponseWriter, r *http.Request) {
	name, data, err := formFile(r, studio.MaxSkillUpload)
	if errors.Is(err, errBadUpload) {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err != nil {
		s.agentError(w, r, err)
		return
	}
	sk, skipped, err := s.d.Studio.ImportSkill(r.Context(), r.PathValue("orbitID"), accountID(r), name, data)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	s.audit(r, r.PathValue("orbitID"), "skill.create", sk.ID, map[string]any{"name": sk.Name, "upload": true})
	if skipped == nil {
		skipped = []string{}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"skill": sk, "skipped": skipped})
}

// ---- files ----

func (s *Server) listAgentFiles(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Studio.ListAgentFiles(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"))
	if err != nil {
		s.agentError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) uploadAgentFile(w http.ResponseWriter, r *http.Request) {
	name, data, err := formFile(r, studio.MaxAgentFileSize)
	if errors.Is(err, errBadUpload) {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err != nil {
		s.agentError(w, r, err)
		return
	}
	f, err := s.d.Studio.AddAgentFile(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), name, data)
	if err != nil {
		s.agentError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, f)
}

func (s *Server) deleteAgentFile(w http.ResponseWriter, r *http.Request) {
	err := s.d.Studio.DeleteAgentFile(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), r.PathValue("fileID"))
	if err != nil {
		s.agentError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- build ----

func (s *Server) buildAgent(w http.ResponseWriter, r *http.Request) {
	var in studio.BuildInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	res, err := s.d.Studio.BuildAgent(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("assistantID"), in)
	if err != nil {
		s.studioError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
