package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"mercury/internal/blueprint"
	"mercury/internal/identity"
)

// The templates people publish: an assistant or a flow, exported as a
// blueprint (so without documents, keys, connector credentials, public-page
// codes or API keys), shown to the members of one orbit or, when an operator
// publishes it, to every orbit of the server.

// templateRole is the signed-in person's role in the orbit; viewers cannot
// publish, and the server's scope is for operators (MERCURY_OPERATOR_EMAILS).
func (s *Server) templateRole(w http.ResponseWriter, r *http.Request, orbitID string) (string, bool) {
	role, err := s.d.Identity.Role(r.Context(), orbitID, accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return "", false
	}
	return role, true
}

func (s *Server) isOperator(r *http.Request) bool {
	return s.d.Billing != nil && s.d.Billing.IsOperator(r.Context(), accountID(r))
}

// canDelete: the author and the orbit's admins may delete an orbit's
// template; a server template is deleted by an operator.
func (s *Server) canDeleteTemplate(r *http.Request, t *blueprint.Template, role string) bool {
	if role == identity.RoleViewer {
		return false
	}
	if t.Scope == blueprint.ScopeInstance {
		return s.isOperator(r)
	}
	return t.AuthorID == accountID(r) || role == identity.RoleAdmin || role == identity.RoleOwner
}

type tmplText struct {
	RU string `json:"ru"`
	EN string `json:"en"`
}

func (t tmplText) text() blueprint.Text { return blueprint.Text{RU: t.RU, EN: t.EN} }

func (s *Server) publishTemplate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Scope       string     `json:"scope"`
		Title       tmplText   `json:"title"`
		Description tmplText   `json:"description"`
		Tags        []tmplText `json:"tags"`
		Icon        string     `json:"icon"`
		Category    string     `json:"category"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID, appID, actor := r.PathValue("orbitID"), r.PathValue("appID"), accountID(r)
	role, ok := s.templateRole(w, r, orbitID)
	if !ok {
		return
	}
	if role == identity.RoleViewer {
		s.identityError(w, r, identity.ErrForbidden)
		return
	}
	switch in.Scope {
	case "":
		in.Scope = blueprint.ScopeOrbit
	case blueprint.ScopeOrbit:
	case blueprint.ScopeInstance:
		if !s.isOperator(r) {
			writeError(w, http.StatusForbidden, "operator_only", "only the operator of this Mercury can publish for the whole server")
			return
		}
	default:
		writeError(w, http.StatusUnprocessableEntity, "validation", "scope is orbit or instance")
		return
	}
	x, err := s.exportApp(r, orbitID, appID, false)
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	pub := blueprint.Publication{Scope: in.Scope, OrbitID: orbitID, AppID: appID, AuthorID: actor, Kind: x.kind,
		Category: in.Category, Icon: strings.TrimSpace(in.Icon), Blueprint: x.file}
	bad := func(field, msg string) {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]apiError{"error": {Code: "validation", Message: msg, Field: field}})
	}
	if pub.Title = in.Title.text().Both(); strings.TrimSpace(pub.Title.RU+pub.Title.EN) == "" {
		pub.Title = blueprint.Text{RU: x.name, EN: x.name}
	}
	pub.Title = trimText(pub.Title)
	if utf8.RuneCountInString(pub.Title.RU) > 80 || utf8.RuneCountInString(pub.Title.EN) > 80 {
		bad("title", "at most 80 characters")
		return
	}
	pub.Descr = trimText(in.Description.text().Both())
	if strings.TrimSpace(pub.Descr.RU+pub.Descr.EN) == "" {
		d := x.description
		if d == "" {
			d = x.name
		}
		pub.Descr = blueprint.Text{RU: d, EN: d}
	}
	if utf8.RuneCountInString(pub.Descr.RU) > 400 || utf8.RuneCountInString(pub.Descr.EN) > 400 {
		bad("description", "at most 400 characters")
		return
	}
	if len(in.Tags) > 8 {
		bad("tags", "at most 8 tags")
		return
	}
	for _, t := range in.Tags {
		t := trimText(t.text().Both())
		if t.RU == "" && t.EN == "" {
			continue
		}
		if utf8.RuneCountInString(t.RU) > 40 || utf8.RuneCountInString(t.EN) > 40 {
			bad("tags", "a tag is at most 40 characters")
			return
		}
		pub.Tags = append(pub.Tags, blueprint.Tag(t))
	}
	if utf8.RuneCountInString(pub.Icon) > 8 {
		bad("icon", "one emoji")
		return
	}
	if pub.Category == "" {
		pub.Category = "automation"
		if x.kind == "assistant" {
			pub.Category = "support"
		}
	}
	if !contains(blueprint.Categories, pub.Category) {
		bad("category", "unknown category")
		return
	}
	pub.Needs = blueprint.NeedsOf(x.file)
	// The knowledge base's settings travel with the template; its documents do not.
	if libs := blueprint.Libraries(x.raw); len(libs) > 0 && s.d.Library != nil {
		if l, err := s.d.Library.GetLibrary(r.Context(), orbitID, libs[0], actor); err == nil {
			mode := string(l.Chunks.Mode)
			switch mode {
			case "plain", "parent_child", "qa":
			default:
				mode = "plain"
			}
			pub.Library = &blueprint.LibrarySpec{Name: blueprint.Text{RU: l.Name, EN: l.Name}, Mode: mode}
		}
	}
	t, created, err := s.d.Catalog.Publish(r.Context(), pub)
	switch {
	case errors.Is(err, blueprint.ErrTooMany):
		writeError(w, http.StatusConflict, "too_many_templates", "there are too many templates here: delete one first")
		return
	case errors.Is(err, blueprint.ErrFormat):
		writeError(w, http.StatusUnprocessableEntity, "blueprint_invalid", "this app cannot be turned into a template")
		return
	case err != nil:
		if errors.Is(err, blueprint.ErrTemplate) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the template is too big (512 KB at most)")
			return
		}
		s.launchError(w, r, err)
		return
	}
	s.audit(r, orbitID, "template.publish", t.ID, map[string]any{"scope": t.Scope, "version": t.Version, "app": appID})
	t.Mine, t.CanDelete = true, true
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{"template": t, "created": created})
}

func trimText(t blueprint.Text) blueprint.Text {
	return blueprint.Text{RU: strings.TrimSpace(t.RU), EN: strings.TrimSpace(t.EN)}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (s *Server) listUserTemplates(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	role, ok := s.templateRole(w, r, orbitID)
	if !ok {
		return
	}
	list, err := s.d.Catalog.List(r.Context(), orbitID)
	if err != nil {
		s.d.Log.Error("list templates", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "the templates could not be loaded")
		return
	}
	for _, t := range list {
		t.Mine = t.AuthorID == accountID(r)
		t.CanDelete = s.canDeleteTemplate(r, t, role)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "categories": blueprint.Categories})
}

func (s *Server) getOrbitTemplate(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	role, ok := s.templateRole(w, r, orbitID)
	if !ok {
		return
	}
	t, err := s.findTemplateIn(r.Context(), orbitID, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "the templates could not be loaded")
		return
	}
	if t == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such template")
		return
	}
	pv, err := t.Preview(templateLang(r, ""))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "the template could not be shown")
		return
	}
	t.Mine = t.AuthorID != "" && t.AuthorID == accountID(r)
	t.CanDelete = t.Source == "user" && s.canDeleteTemplate(r, t, role)
	writeJSON(w, http.StatusOK, struct {
		*blueprint.Template
		Preview *blueprint.Preview `json:"preview"`
	}{t, pv})
}

func (s *Server) deleteUserTemplate(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("id")
	role, ok := s.templateRole(w, r, orbitID)
	if !ok {
		return
	}
	if !blueprint.IsUserID(id) {
		writeError(w, http.StatusForbidden, "forbidden", "built-in templates cannot be deleted")
		return
	}
	t, err := s.d.Catalog.Get(r.Context(), orbitID, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such template")
		return
	}
	if !s.canDeleteTemplate(r, t, role) {
		if t.Scope == blueprint.ScopeInstance {
			writeError(w, http.StatusForbidden, "operator_only", "only the operator of this Mercury can delete a template of the whole server")
			return
		}
		s.identityError(w, r, identity.ErrForbidden)
		return
	}
	if err := s.d.Catalog.Delete(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such template")
		return
	}
	s.audit(r, orbitID, "template.delete", id, map[string]any{"scope": t.Scope})
	w.WriteHeader(http.StatusNoContent)
}
