package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"mercury/internal/apptag"
	"mercury/internal/billing"
	"mercury/internal/blueprint"
	"mercury/internal/launch"
)

// Tags are the labels of an orbit's apps. Any editor makes tags and tags apps;
// renaming, recolouring and deleting a tag is for admins, since it changes what
// every member sees. A tag list belongs to the orbit, so reading it needs access
// to assistants or flows (either).

func (s *Server) tagRoutes(api routeMux) {
	base := "/api/v1/orbits/{orbitID}/tags"
	api.HandleFunc("GET "+base, s.authed(s.listTags))
	api.HandleFunc("POST "+base, s.authed(s.createTag))
	api.HandleFunc("PATCH "+base+"/{tagID}", s.authed(s.updateTag))
	api.HandleFunc("DELETE "+base+"/{tagID}", s.authed(s.deleteTag))
	api.HandleFunc("PUT /api/v1/orbits/{orbitID}/assistants/{assistantID}/tags", s.authed(s.setAssistantTags))
	api.HandleFunc("PUT /api/v1/orbits/{orbitID}/flows/{flowID}/tags", s.authed(s.setFlowTags))
	api.HandleFunc("POST /api/v1/orbits/{orbitID}/apps/{appID}/duplicate", s.authed(s.duplicateApp))
}

func (s *Server) tagError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, apptag.ErrNameTaken):
		writeError(w, http.StatusConflict, "tag_name_taken", "a tag with this name already exists")
	case errors.Is(err, apptag.ErrTooManyTags):
		writeError(w, http.StatusConflict, "too_many_tags", "an orbit has at most 100 tags")
	default:
		s.identityError(w, r, err)
	}
}

func (s *Server) listTags(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Tags.List(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.tagError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "colors": apptag.Palette})
}

func (s *Server) createTag(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	t, err := s.d.Tags.Create(r.Context(), orbitID, accountID(r), in.Name, in.Color)
	if err != nil {
		s.tagError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "tag.changed", map[string]string{"id": t.ID})
	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) updateTag(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name  *string `json:"name"`
		Color *string `json:"color"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID, id := r.PathValue("orbitID"), r.PathValue("tagID")
	t, err := s.d.Tags.Update(r.Context(), orbitID, accountID(r), id, in.Name, in.Color)
	if err != nil {
		s.tagError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "tag.changed", map[string]string{"id": id})
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) deleteTag(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("tagID")
	if err := s.d.Tags.Delete(r.Context(), orbitID, accountID(r), id); err != nil {
		s.tagError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "tag.changed", map[string]string{"id": id})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) setAppTags(w http.ResponseWriter, r *http.Request, kind apptag.Kind, appID string) {
	var in struct {
		TagIDs []string `json:"tag_ids"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	ids, err := s.d.Tags.SetAppTags(r.Context(), orbitID, accountID(r), kind, appID, in.TagIDs)
	if err != nil {
		s.tagError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "tag.changed", map[string]string{"app": appID})
	writeJSON(w, http.StatusOK, map[string]any{"tag_ids": ids})
}

func (s *Server) setAssistantTags(w http.ResponseWriter, r *http.Request) {
	s.setAppTags(w, r, apptag.Assistant, r.PathValue("assistantID"))
}

func (s *Server) setFlowTags(w http.ResponseWriter, r *http.Request) {
	s.setAppTags(w, r, apptag.Flow, r.PathValue("flowID"))
}

func tagKind(appKind string) apptag.Kind {
	if appKind == launch.KindAssistant {
		return apptag.Assistant
	}
	return apptag.Flow
}

// applyTags gives a freshly made app the tags a blueprint carried, matched by
// name and made when missing. What does not fit is reported as a warning.
func (s *Server) applyTags(ctx context.Context, orbitID, actor, appID string, p *blueprint.Parsed) {
	if len(p.Tags) == 0 || s.d.Tags == nil {
		return
	}
	ids, skipped, err := s.d.Tags.Ensure(ctx, orbitID, actor, p.Tags)
	if err == nil {
		_, err = s.d.Tags.SetAppTags(ctx, orbitID, actor, tagKind(p.Kind), appID, ids)
	}
	if err != nil {
		p.Warnings = append(p.Warnings, blueprint.Warning{What: "tags", Name: strings.Join(p.Tags, ", "), Message: "the tags could not be added"})
		return
	}
	if len(skipped) > 0 {
		p.Warnings = append(p.Warnings, blueprint.Warning{What: "tags", Name: strings.Join(skipped, ", "), Message: "these tags were not added: too many or not valid"})
	}
}

// duplicateApp copies an assistant or a flow inside its orbit, with its
// page settings and tags, as "<name> (copy)". Secrets are not copied (the same
// rule as an export), so the copy may need them entered again.
func (s *Server) duplicateApp(w http.ResponseWriter, r *http.Request) {
	orbitID, actor, appID := r.PathValue("orbitID"), accountID(r), r.PathValue("appID")
	// An assistant of any kind is copied whole (its agent files and page
	// included) by the assistant duplicate, which also keeps its tags.
	if s.d.Studio != nil {
		if _, err := s.d.Studio.GetAssistant(r.Context(), orbitID, actor, appID); err == nil {
			r.SetPathValue("assistantID", appID)
			s.duplicateAssistant(w, r)
			return
		}
	}
	if !s.planGate(w, r, orbitID, billing.LimitAssistants, 1) {
		return
	}
	// A copy is new, so every library and app its steps use must be in the role's lists.
	if s.d.Flows != nil {
		if f, err := s.d.Flows.Get(r.Context(), orbitID, actor, appID); err == nil && f.Graph != nil {
			if raw, err := json.Marshal(f.Graph); err == nil {
				if libs, apps := graphRefs(raw); !s.roleRefsAllowed(r, libs, apps, nil, nil) {
					writeError(w, http.StatusForbidden, "role_forbids", "your role does not reach a library or app a step points at")
					return
				}
			}
		}
	}
	x, err := s.exportApp(r, orbitID, appID, true)
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	items, err := s.orbitItems(r, orbitID)
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	p, err := blueprint.Import(x.file, items)
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	name := []rune(p.Name)
	if len(name) > 72 {
		name = name[:72]
	}
	p.Name = string(name) + " (copy)"
	id, err := s.createApp(r.Context(), orbitID, actor, p)
	if err != nil {
		s.appFailure(w, r, err)
		return
	}
	s.audit(r, orbitID, "app.duplicate", id, map[string]any{"from": appID})
	s.publishOrbit(orbitID, "tag.changed", map[string]string{"app": id})
	warnings := p.Warnings
	if warnings == nil {
		warnings = []blueprint.Warning{}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"kind": p.Kind, "id": id, "name": p.Name, "warnings": warnings})
}
