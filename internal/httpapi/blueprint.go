package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"mercury/internal/apptag"
	"mercury/internal/billing"
	"mercury/internal/blueprint"
	"mercury/internal/flow"
	"mercury/internal/identity"
	"mercury/internal/launch"
	"mercury/internal/studio"
)

func (s *Server) registerBlueprints(api routeMux) {
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/apps/{appID}/blueprint", s.authed(s.exportBlueprint))
	api.HandleFunc("POST /api/v1/orbits/{orbitID}/blueprints", s.authed(s.importBlueprint))
	s.registerTemplates(api)
}

// orbitItems lists what an export may refer to and an import may match.
func (s *Server) orbitItems(r *http.Request, orbitID string) (blueprint.Orbit, error) {
	var o blueprint.Orbit
	creds, err := s.d.Studio.ListCredentials(r.Context(), orbitID, accountID(r))
	if err != nil {
		return o, err
	}
	for _, c := range creds {
		o.Providers = append(o.Providers, blueprint.Item{ID: c.ID, Kind: string(c.Kind), Name: c.Name})
	}
	if s.d.Library != nil {
		if libs, err := s.d.Library.ListLibraries(r.Context(), orbitID, accountID(r)); err == nil {
			for _, l := range libs {
				o.Libraries = append(o.Libraries, blueprint.Item{ID: l.ID, Name: l.Name})
			}
		}
	}
	if s.d.Connectors != nil {
		if list, err := s.d.Connectors.List(r.Context(), orbitID, accountID(r)); err == nil {
			for _, c := range list {
				o.Connectors = append(o.Connectors, blueprint.Item{ID: c.ID, Kind: c.Kind, Name: c.Name})
			}
		}
	}
	return o, nil
}

var unsafeName = regexp.MustCompile(`[^\p{L}\p{N}_-]+`)

// exported is an app written as a blueprint.
type exported struct {
	kind, name, description string
	raw                     json.RawMessage // the settings before references are renamed
	file                    []byte
}

// exportApp writes the blueprint of an assistant or a flow of the orbit.
// withTags puts the app's tag names in the file (a download or a copy keeps
// them; a published template does not, since tags belong to one orbit).
func (s *Server) exportApp(r *http.Request, orbitID, appID string, withTags bool) (*exported, error) {
	app, err := s.d.Launch.App(r.Context(), orbitID, accountID(r), appID)
	if err != nil {
		return nil, err
	}
	x := &exported{kind: app.Kind, name: app.Name}
	if app.Kind == launch.KindAssistant {
		a, err := s.d.Studio.GetAssistant(r.Context(), orbitID, accountID(r), appID)
		if err != nil {
			return nil, err
		}
		x.raw, _ = json.Marshal(a.Config)
	} else {
		f, err := s.d.Flows.Get(r.Context(), orbitID, accountID(r), appID)
		if err != nil {
			return nil, err
		}
		// Secret variables go out empty: a file, a template or a publication never carries one.
		x.raw, _ = json.Marshal(f.Graph.ForExport())
		x.description = f.Description
	}
	site, err := s.d.Launch.Site(r.Context(), orbitID, accountID(r), appID)
	if err != nil {
		return nil, err
	}
	items, err := s.orbitItems(r, orbitID)
	if err != nil {
		return nil, err
	}
	var tags []string
	if withTags && s.d.Tags != nil {
		if tags, err = apptag.Names(r.Context(), s.d.DB.R, tagKind(app.Kind), appID); err != nil {
			return nil, err
		}
	}
	x.file, err = blueprint.ExportTagged(app.Kind, app.Name, x.description, tags, x.raw, site, items)
	return x, err
}

func (s *Server) exportBlueprint(w http.ResponseWriter, r *http.Request) {
	x, err := s.exportApp(r, r.PathValue("orbitID"), r.PathValue("appID"), true)
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	app, out := struct{ Name string }{x.name}, x.file
	name := strings.Trim(unsafeName.ReplaceAllString(app.Name, "-"), "-")
	if name == "" {
		name = "app"
	}
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="app.mercury.yaml"; filename*=UTF-8''%s.mercury.yaml`, url.PathEscape(strings.ReplaceAll(name, " ", "-"))))
	_, _ = w.Write(out)
}

func (s *Server) importBlueprint(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Blueprint string `json:"blueprint"`
		Name      string `json:"name"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if len(in.Blueprint) > 1<<20 {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "a blueprint is at most 1 MB")
		return
	}
	orbitID, actor := r.PathValue("orbitID"), accountID(r)
	if !s.planGate(w, r, orbitID, billing.LimitAssistants, 1) {
		return
	}
	items, err := s.orbitItems(r, orbitID)
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	p, err := blueprint.Import([]byte(in.Blueprint), items)
	if errors.Is(err, blueprint.ErrFormat) {
		writeError(w, http.StatusUnprocessableEntity, "blueprint_invalid", "the file is not a Mercury blueprint")
		return
	}
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	if strings.TrimSpace(in.Name) != "" {
		p.Name = in.Name
	}
	id, err := s.createApp(r.Context(), orbitID, actor, p)
	if err != nil {
		s.appFailure(w, r, err)
		return
	}
	warnings := p.Warnings
	if warnings == nil {
		warnings = []blueprint.Warning{}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"kind": p.Kind, "id": id, "name": p.Name, "warnings": warnings})
}

// createFailure is a reason an app could not be made that the client can act on.
type createFailure struct {
	status    int
	code, msg string
}

func (e *createFailure) Error() string { return e.msg }

func (s *Server) appFailure(w http.ResponseWriter, r *http.Request, err error) {
	var f *createFailure
	if errors.As(err, &f) {
		writeError(w, f.status, f.code, f.msg)
		return
	}
	s.launchError(w, r, err)
}

// createApp makes an assistant or a flow from an imported blueprint, with its
// page settings, and returns its id. Nothing is left behind on failure.
func (s *Server) createApp(ctx context.Context, orbitID, actor string, p *blueprint.Parsed) (string, error) {
	var id string
	switch p.Kind {
	case launch.KindAssistant:
		cfg := studio.NewConfig()
		if err := json.Unmarshal(p.Body, &cfg); err != nil {
			return "", &createFailure{http.StatusUnprocessableEntity, "blueprint_invalid", "the assistant settings in the file are broken"}
		}
		tools := cfg.Agent.Tools[:0]
		for _, t := range cfg.Agent.Tools {
			if t.Connector != "" {
				tools = append(tools, t)
			}
		}
		cfg.Agent.Tools = tools
		a, err := s.d.Studio.CreateAssistant(ctx, orbitID, actor, p.Name)
		if err != nil {
			return "", err
		}
		if _, err := s.d.Studio.UpdateAssistant(ctx, orbitID, actor, a.ID, a.Name, cfg); err != nil {
			_ = s.d.Studio.DeleteAssistant(ctx, orbitID, actor, a.ID)
			return "", err
		}
		id = a.ID
	default:
		if s.d.Flows == nil {
			return "", &createFailure{http.StatusNotFound, "not_found", "flows are off on this server"}
		}
		kind := "flow"
		if p.Kind == launch.KindChatFlow {
			kind = "chat"
		}
		f, err := s.d.Flows.Create(ctx, orbitID, actor, flow.CreateInput{Name: p.Name, Kind: kind, Description: p.Description})
		if err != nil {
			return "", err
		}
		if _, err := s.d.Flows.Save(ctx, orbitID, actor, f.ID, flow.SaveInput{Graph: p.Body, Revision: f.Revision, AdoptEnv: true}); err != nil {
			_ = s.d.Flows.Delete(ctx, orbitID, actor, f.ID)
			return "", err
		}
		id = f.ID
	}
	if len(p.Site) > 0 {
		var site launch.Site
		if err := json.Unmarshal(p.Site, &site); err != nil {
			p.Warnings = append(p.Warnings, blueprint.Warning{What: "site", Name: "settings", Message: "the page settings in the file are broken"})
		} else if _, err := s.d.Launch.SaveSite(ctx, orbitID, actor, id, site); err != nil {
			msg := err.Error()
			var ve *identity.ValidationError
			if errors.As(err, &ve) {
				msg = ve.Field + ": " + ve.Message
			}
			p.Warnings = append(p.Warnings, blueprint.Warning{What: "site", Name: "settings", Message: msg})
		}
	}
	s.applyTags(ctx, orbitID, actor, id, p)
	return id, nil
}
