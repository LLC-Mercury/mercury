package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"

	"mercury/internal/billing"
	"mercury/internal/blueprint"
	"mercury/internal/egress"
	"mercury/internal/flow"
	"mercury/internal/identity"
	"mercury/internal/library"
	"mercury/internal/studio"
	"mercury/internal/varspec"
)

// The template gallery: built-in blueprints and, when MERCURY_TEMPLATES_URL
// is set, a remote catalog. Using a template goes through the blueprint
// import path (createApp), after the chosen model is put in.

func (s *Server) registerTemplates(api routeMux) {
	api.HandleFunc("GET /api/v1/templates", s.authed(s.listTemplates))
	api.HandleFunc("GET /api/v1/templates/{id}", s.authed(s.getTemplate))
	api.HandleFunc("POST /api/v1/orbits/{orbitID}/templates/{id}/use", s.authed(s.useTemplate))
	// The templates people publish: this orbit's and the server's.
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/templates", s.authed(s.listUserTemplates))
	api.HandleFunc("GET /api/v1/orbits/{orbitID}/templates/{id}", s.authed(s.getOrbitTemplate))
	api.HandleFunc("DELETE /api/v1/orbits/{orbitID}/templates/{id}", s.authed(s.deleteUserTemplate))
	api.HandleFunc("POST /api/v1/orbits/{orbitID}/apps/{appID}/template", s.authed(s.publishTemplate))
}

var (
	builtinOnce      sync.Once
	builtinTemplates []*blueprint.Template
	builtinErr       error

	// templatesClient fetches the remote catalog. It is the public egress
	// client: private and loopback addresses are refused. Tests replace it.
	templatesClient = egress.NewClient(egress.Options{})

	remoteMu       sync.Mutex
	remoteCatalogs = map[string]*blueprint.Remote{}
)

func builtins() ([]*blueprint.Template, error) {
	builtinOnce.Do(func() { builtinTemplates, builtinErr = blueprint.Builtin() })
	return builtinTemplates, builtinErr
}

// remoteCatalog returns the catalog named by MERCURY_TEMPLATES_URL, or nil.
func remoteCatalog() *blueprint.Remote {
	u := os.Getenv("MERCURY_TEMPLATES_URL")
	if u == "" {
		return nil
	}
	remoteMu.Lock()
	defer remoteMu.Unlock()
	r := remoteCatalogs[u]
	if r == nil {
		taken := map[string]bool{}
		list, _ := builtins()
		for _, t := range list {
			taken[t.ID] = true
		}
		r = &blueprint.Remote{URL: u, Client: templatesClient, Validate: validateTemplate, Taken: taken}
		remoteCatalogs[u] = r
	}
	return r
}

// stubModel stands in for the model a person picks, to check a template.
const stubModel, stubCredential, stubLibrary = "model", "credential", "library"

// validateTemplate checks what only the server can: that the body imports,
// that an assistant's settings fit and that a flow has no errors once a model
// and a knowledge base are chosen.
func validateTemplate(t *blueprint.Template) error {
	text, err := t.Render("ru")
	if err != nil {
		return err
	}
	p, err := blueprint.Import(text, blueprint.Orbit{Connectors: []blueprint.Item{{ID: "builtin", Kind: "builtin", Name: "Mercury"}}})
	if err != nil {
		return err
	}
	body, err := blueprint.FillModels(p.Body, stubCredential, stubModel)
	if err != nil {
		return err
	}
	if body, err = blueprint.BindLibraries(body, []string{stubLibrary}); err != nil {
		return err
	}
	if t.Kind == "assistant" {
		cfg := studio.NewConfig()
		if err := json.Unmarshal(body, &cfg); err != nil {
			return err
		}
		return validateAssistantKind(cfg)
	}
	g, err := flow.ParseGraph(body)
	if err != nil {
		return err
	}
	kind := "flow"
	if t.Kind == "chat_flow" {
		kind = "chat"
	}
	if issues := flow.Check(g, kind); flow.HasErrors(issues) {
		for _, i := range issues {
			if i.Severity == "error" {
				return fmt.Errorf("%s: %s", i.Node, i.Message)
			}
		}
	}
	return nil
}

// validateAssistantKind checks the kind of an imported assistant config: an
// ordinary assistant, an agent or a text generator, and only the settings that
// belong to that kind.
func validateAssistantKind(cfg studio.Config) error {
	switch cfg.Kind {
	case "":
		if cfg.Profile != nil || cfg.Completion != nil {
			return errors.New("a profile or text generator settings need a kind")
		}
	case studio.KindAgent:
		if cfg.Completion != nil {
			return errors.New("an agent has no text generator settings")
		}
	case studio.KindCompletion:
		if mv := cfg.Completion; mv != nil && mv.MainVariable != "" && !contains(studio.Variables(cfg.Prompt), mv.MainVariable) {
			return errors.New("the main variable is not a field of the prompt")
		}
	default:
		return fmt.Errorf("unknown assistant kind %q", cfg.Kind)
	}
	return nil
}

func templateLang(r *http.Request, fromBody string) string {
	if l := r.URL.Query().Get("lang"); l != "" {
		fromBody = l
	}
	if fromBody == "en" {
		return "en"
	}
	return "ru"
}

// find looks a template up among the built-in ones, then the remote catalog.
func findTemplate(ctx context.Context, id string) (*blueprint.Template, error) {
	list, err := builtins()
	if err != nil {
		return nil, err
	}
	for _, t := range list {
		if t.ID == id {
			return t, nil
		}
	}
	if rc := remoteCatalog(); rc != nil {
		if t := rc.Get(ctx, id); t != nil {
			return t, nil
		}
	}
	return nil, nil
}

// findTemplateIn looks a template up as seen from an orbit: the ones people
// published (this orbit's and the server's), then the built-in and remote ones.
func (s *Server) findTemplateIn(ctx context.Context, orbitID, id string) (*blueprint.Template, error) {
	if blueprint.IsUserID(id) {
		t, err := s.d.Catalog.Get(ctx, orbitID, id)
		if errors.Is(err, blueprint.ErrNoTemplate) {
			return nil, nil
		}
		return t, err
	}
	t, err := findTemplate(ctx, id)
	if t == nil && err == nil && s.d.Market != nil {
		// A template an extra marketplace index offers (downloaded, checked against its sha256).
		if t, err = s.d.Market.RemoteTemplate(ctx, id); err != nil {
			s.d.Log.Warn("marketplace template unavailable", "template", id, "err", err)
			return nil, nil
		}
	}
	return t, err
}

func (s *Server) listTemplates(w http.ResponseWriter, r *http.Request) {
	list, err := builtins()
	if err != nil {
		s.d.Log.Error("built-in templates are broken", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "the templates could not be loaded")
		return
	}
	out := append([]*blueprint.Template{}, list...)
	remote := map[string]any{"enabled": false}
	if rc := remoteCatalog(); rc != nil {
		res := rc.List(r.Context())
		out = append(out, res.Templates...)
		remote = map[string]any{"enabled": true, "count": len(res.Templates), "skipped": res.Skipped}
		if res.Err != nil {
			s.d.Log.Warn("template catalog fetch failed", "err", res.Err)
			remote["error"] = "unavailable"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out, "categories": blueprint.Categories, "remote": remote})
}

func (s *Server) getTemplate(w http.ResponseWriter, r *http.Request) {
	t, err := findTemplate(r.Context(), r.PathValue("id"))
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
	writeJSON(w, http.StatusOK, struct {
		*blueprint.Template
		Preview *blueprint.Preview `json:"preview"`
	}{t, pv})
}

// useBody picks the models for a template. Everything is optional: what is
// left out comes back as a setup note.
type useBody struct {
	CredentialID string `json:"credential_id"`
	Model        string `json:"model"`
	// EmbeddingCredentialID and EmbeddingModel let a template that needs a
	// knowledge base create an empty one; LibraryID uses an existing one.
	EmbeddingCredentialID string `json:"embedding_credential_id"`
	EmbeddingModel        string `json:"embedding_model"`
	LibraryID             string `json:"library_id"`
	Name                  string `json:"name"`
	Lang                  string `json:"lang"`
	// Inputs answer the questions the template asks (its inputs).
	Inputs map[string]string `json:"inputs"`
}

// setupNote is something still to do after a template is used.
type setupNote struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

var setupMessages = map[string]blueprint.Text{
	"chat_model":      {RU: "Выберите провайдера и модель: пока шагам с моделью нечем отвечать.", EN: "Choose a provider and a model: the steps that use a model have none yet."},
	"embedding_model": {RU: "Выберите модель эмбеддингов, чтобы создать базу знаний.", EN: "Choose an embedding model to create the knowledge base."},
	"knowledge_base":  {RU: "Подключите базу знаний: создайте её на вкладке «Базы знаний» и выберите в настройках.", EN: "Connect a knowledge base: create one on the Knowledge bases tab and pick it in the settings."},
	"library_created": {RU: "Создана пустая база знаний «%s»: загрузите в неё документы.", EN: "An empty knowledge base “%s” was created: upload documents to it."},
	"skill":           {RU: "Не нашлось навыка «%s»: создайте его на вкладке «Навыки» и подключите к агенту.", EN: "The skill “%s” was not found: create it on the Skills tab and attach it to the agent."},
	"agent_file":      {RU: "Файл «%s» не переносится вместе с приложением: прикрепите его к агенту заново.", EN: "The file “%s” does not travel with the app: attach it to the agent again."},
	"connector":       {RU: "Не нашлось подключения «%s»: добавьте его на вкладке «Инструменты» и выберите в настройках.", EN: "The connection “%s” was not found: add it on the Tools tab and pick it in the settings."},
}

func note(lang, code string, a ...any) setupNote {
	m := setupMessages[code].For(lang)
	if len(a) > 0 {
		m = fmt.Sprintf(m, a...)
	}
	return setupNote{Code: code, Message: m}
}

func (s *Server) useTemplate(w http.ResponseWriter, r *http.Request) {
	orbitID, actor := r.PathValue("orbitID"), accountID(r)
	role, err := s.d.Identity.Role(r.Context(), orbitID, actor)
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	if role == identity.RoleViewer {
		s.identityError(w, r, identity.ErrForbidden)
		return
	}
	if !s.planGate(w, r, orbitID, billing.LimitAssistants, 1) {
		return
	}
	var in useBody
	if err := decodeJSON(r, &in); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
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
	var values map[string]string
	if len(t.Inputs) > 0 {
		if values, err = varspec.Resolve(t.Inputs, in.Inputs); err != nil {
			s.studioError(w, r, err)
			return
		}
	}
	lang := templateLang(r, in.Lang)
	items, err := s.orbitItems(r, orbitID)
	if err != nil {
		s.launchError(w, r, err)
		return
	}
	hasProvider := func(id string) bool {
		for _, p := range items.Providers {
			if p.ID == id {
				return true
			}
		}
		return false
	}
	switch {
	case in.CredentialID != "" && !hasProvider(in.CredentialID), in.EmbeddingCredentialID != "" && !hasProvider(in.EmbeddingCredentialID):
		writeError(w, http.StatusUnprocessableEntity, "provider_not_found", "the provider is not in this orbit")
		return
	case in.CredentialID != "" && in.Model == "", in.CredentialID == "" && in.Model != "":
		writeError(w, http.StatusUnprocessableEntity, "model_required", "choose both a provider and a model")
		return
	case (in.EmbeddingCredentialID == "") != (in.EmbeddingModel == ""):
		writeError(w, http.StatusUnprocessableEntity, "embedding_required", "choose both an embedding provider and an embedding model")
		return
	}
	text, err := t.RenderWith(lang, values)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "the template could not be read")
		return
	}
	p, err := blueprint.Import(text, items)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "blueprint_invalid", "the template is not a valid blueprint")
		return
	}
	if in.Name != "" {
		p.Name = in.Name
	}
	if p.Body, err = blueprint.FillModels(p.Body, in.CredentialID, in.Model); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "the template could not be filled in")
		return
	}

	var setup []setupNote
	if in.CredentialID == "" && t.Wants("chat_model") {
		// A published template names the provider it was made with: the note
		// is needed only when this orbit has none like it.
		unmatched := t.Source != "user"
		for _, wn := range p.Warnings {
			if wn.What == "provider" && wn.MatchedName == "" {
				unmatched = true
			}
		}
		if unmatched {
			setup = append(setup, note(lang, "chat_model"))
		}
	}
	var createdLibrary *library.Library
	// A published template whose knowledge base this orbit already has (same
	// name) is wired to it by the import; nothing to set up then.
	wantsKB := t.Wants("knowledge_base") && (t.Source != "user" || in.LibraryID != "" || len(blueprint.Libraries(p.Body)) == 0)
	if wantsKB {
		libID := ""
		switch {
		case in.LibraryID != "":
			for _, l := range items.Libraries {
				if l.ID == in.LibraryID {
					libID = l.ID
				}
			}
			if libID == "" {
				writeError(w, http.StatusUnprocessableEntity, "library_not_found", "the knowledge base is not in this orbit")
				return
			}
		case in.EmbeddingCredentialID != "" && s.d.Library != nil:
			spec := library.LibraryInput{CredentialID: in.EmbeddingCredentialID, EmbeddingModel: in.EmbeddingModel,
				Name: t.Title.For(lang), Chunks: &library.ChunkSettings{Mode: library.ModePlain}}
			if g := t.Library; g != nil {
				spec.Name = g.Name.For(lang)
				switch g.Mode {
				case "parent_child":
					spec.Chunks.Mode = library.ModeParentChild
				case "qa":
					spec.Chunks.Mode = library.ModeQA
					spec.Chunks.QA = library.QASettings{CredentialID: in.CredentialID, Model: in.Model, Language: "auto", PerChunk: 3}
				}
			}
			if spec.Chunks.Mode == library.ModeQA && in.CredentialID == "" {
				// The pairs are written by the chat model, which was not chosen.
				setup = append(setup, note(lang, "chat_model"))
				break
			}
			createdLibrary, err = s.d.Library.CreateLibrary(r.Context(), orbitID, actor, spec)
			if err != nil {
				s.libraryError(w, r, err)
				return
			}
			libID = createdLibrary.ID
		case in.EmbeddingCredentialID == "":
			setup = append(setup, note(lang, "embedding_model"))
		}
		if libID != "" {
			if p.Body, err = blueprint.BindLibraries(p.Body, []string{libID}); err != nil {
				writeError(w, http.StatusInternalServerError, "internal", "the template could not be filled in")
				return
			}
		}
		if createdLibrary != nil {
			setup = append(setup, note(lang, "library_created", createdLibrary.Name))
		} else if libID == "" {
			setup = append(setup, note(lang, "knowledge_base"))
		}
	}
	for _, wn := range p.Warnings {
		switch {
		case wn.What == "connector" && wn.MatchedName == "":
			setup = append(setup, note(lang, "connector", wn.Name))
		case wn.What == "skill" && wn.MatchedName == "":
			setup = append(setup, note(lang, "skill", wn.Name))
		case wn.What == "file":
			setup = append(setup, note(lang, "agent_file", wn.Name))
		}
	}
	for _, sn := range t.Setup {
		setup = append(setup, setupNote{Code: sn.Code, Message: sn.Text.For(lang)})
	}

	id, err := s.createApp(r.Context(), orbitID, actor, p)
	if err != nil {
		if createdLibrary != nil {
			_ = s.d.Library.DeleteLibrary(r.Context(), orbitID, createdLibrary.ID, actor)
		}
		s.appFailure(w, r, err)
		return
	}
	if s.d.Market != nil {
		s.d.Market.RecordTemplateUse(r.Context(), orbitID, actor, t.ID, id, p.Name) // "installed" in the marketplace
	}
	if createdLibrary != nil {
		s.publishOrbit(orbitID, "library.created", createdLibrary)
	}
	if setup == nil {
		setup = []setupNote{}
	}
	res := map[string]any{"kind": p.Kind, "id": id, "name": p.Name, "template": t.ID, "setup": setup}
	warnings := p.Warnings
	if warnings == nil {
		warnings = []blueprint.Warning{}
	}
	res["warnings"] = warnings
	if createdLibrary != nil {
		res["library_id"] = createdLibrary.ID
	}
	writeJSON(w, http.StatusCreated, res)
}
