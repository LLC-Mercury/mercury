package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"

	"mercury/internal/blueprint"
	"mercury/internal/connector"
	"mercury/internal/identity"
	"mercury/internal/marketplace"
)

// The marketplace: one catalog of plugins, MCP servers, OpenAPI connectors,
// templates and bundles. The catalog (internal/marketplace) is a versioned
// JSON index; installing goes through the connector service (plugins, MCP,
// OpenAPI) or the template "use" path (templates), so roles, plan limits and
// the audit log are the ones those already have.

func newMarket(d Deps) *marketplace.Service {
	o := marketplace.Options{DB: d.DB, Connectors: d.Connectors, Client: templatesClient, Indexes: d.MarketIndexes,
		Templates: builtins, ValidateTemplate: validateTemplate, Log: d.Log}
	if d.Catalog != nil {
		o.OrbitTemplates = d.Catalog.List
	}
	return marketplace.New(o)
}

func (s *Server) registerMarketplace(api routeMux) {
	const base = "/api/v1/orbits/{orbitID}/marketplace"
	api.HandleFunc("GET "+base, s.authed(s.listMarketplace))
	api.HandleFunc("GET "+base+"/{id}", s.authed(s.getMarketplaceEntry))
	api.HandleFunc("POST "+base+"/{id}/install", s.authed(s.installMarketplaceEntry))
	api.HandleFunc("GET "+base+"/publications/{id}/export", s.authed(s.exportPublication))
}

type installedView struct {
	marketplace.Install
	UpdateAvailable bool `json:"update_available"`
}

type marketView struct {
	marketplace.Item
	Installed *installedView `json:"installed"`
	Mine      bool           `json:"mine,omitempty"`
}

func (s *Server) marketViews(r *http.Request, orbitID string, items []marketplace.Item) ([]marketView, error) {
	installs, err := s.d.Market.Installs(r.Context(), orbitID)
	if err != nil {
		return nil, err
	}
	out := make([]marketView, 0, len(items))
	for _, it := range items {
		v := marketView{Item: it, Mine: it.AuthorID() != "" && it.AuthorID() == accountID(r)}
		if in, ok := installs[it.ID]; ok {
			v.Installed = &installedView{Install: in, UpdateAvailable: marketplace.Newer(it.Version, in.Version)}
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) marketError(w http.ResponseWriter, r *http.Request, err error) {
	var need *marketplace.InputRequired
	switch {
	case errors.As(err, &need):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": map[string]any{
			"code": "input_required", "message": "this entry needs more from you before it can be installed", "fields": need.Fields}})
	case errors.Is(err, marketplace.ErrChecksum):
		writeError(w, http.StatusUnprocessableEntity, "checksum_mismatch", "the downloaded file does not match the sha256 of the catalog: it was not installed")
	case errors.Is(err, marketplace.ErrTooLarge):
		writeError(w, http.StatusUnprocessableEntity, "too_large", "the file is larger than the catalog or the limit allows")
	case errors.Is(err, marketplace.ErrFetch):
		s.d.Log.Warn("marketplace download failed", "err", err)
		writeError(w, http.StatusBadGateway, "fetch_failed", "the file could not be downloaded")
	case errors.Is(err, marketplace.ErrOff):
		writeError(w, http.StatusServiceUnavailable, "unavailable", "connectors are not available on this server")
	case errors.Is(err, marketplace.ErrAlreadyInstalled):
		writeError(w, http.StatusConflict, "already_installed", "this entry is already installed: update it instead")
	case errors.Is(err, marketplace.ErrNotInstallable):
		writeError(w, http.StatusUnprocessableEntity, "not_installable", "this entry is not installed as a connector")
	default:
		s.connectorError(w, r, err, nil)
	}
}

func (s *Server) listMarketplace(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	if _, ok := s.templateRole(w, r, orbitID); !ok {
		return
	}
	q := r.URL.Query()
	listing, err := s.d.Market.Catalog(r.Context(), orbitID)
	if err != nil {
		s.d.Log.Error("marketplace catalog", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "the catalog could not be loaded")
		return
	}
	f := marketplace.Filter{Kind: q.Get("kind"), Tag: q.Get("tag"), Text: q.Get("q")}
	byText := marketplace.Filter{Text: f.Text}
	var matched, forTags []marketplace.Item
	kinds := map[string]int{}
	for _, it := range listing.Items {
		if !byText.Match(it) {
			continue
		}
		kinds[it.Kind]++
		if (marketplace.Filter{Kind: f.Kind}).Match(it) {
			forTags = append(forTags, it)
		}
		if f.Match(it) {
			matched = append(matched, it)
		}
	}
	lang := templateLang(r, "")
	sort.SliceStable(matched, func(i, j int) bool {
		return strings.ToLower(matched[i].Name.For(lang)) < strings.ToLower(matched[j].Name.For(lang))
	})
	views, err := s.marketViews(r, orbitID, matched)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "the catalog could not be loaded")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data":            views,
		"tags":            marketplace.Tags(forTags),
		"kinds":           kinds,
		"sources":         listing.Sources,
		"plugins_enabled": s.d.Connectors != nil && s.d.Connectors.PluginsEnabled(),
		"connectors":      s.d.Connectors != nil,
	})
}

type bundleItem struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind,omitempty"`
	Name      *marketplace.Text `json:"name,omitempty"`
	Installed bool              `json:"installed"`
	Missing   bool              `json:"missing,omitempty"`
}

func (s *Server) getMarketplaceEntry(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("id")
	if _, ok := s.templateRole(w, r, orbitID); !ok {
		return
	}
	it, err := s.d.Market.Find(r.Context(), orbitID, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "the catalog could not be loaded")
		return
	}
	if it == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such entry")
		return
	}
	views, err := s.marketViews(r, orbitID, []marketplace.Item{*it})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "the catalog could not be loaded")
		return
	}
	out := map[string]any{"entry": views[0], "draft": marketplace.DraftOf(*it, templateLang(r, ""))}
	if it.Kind == marketplace.KindBundle {
		listing, _ := s.d.Market.Catalog(r.Context(), orbitID)
		installs, _ := s.d.Market.Installs(r.Context(), orbitID)
		items := []bundleItem{}
		for _, id := range it.Source.Items {
			bi := bundleItem{ID: id, Missing: true}
			for _, x := range listing.Items {
				if x.ID == id {
					_, got := installs[id]
					bi = bundleItem{ID: id, Kind: x.Kind, Name: &x.Name, Installed: got}
				}
			}
			items = append(items, bi)
		}
		out["items"] = items
	}
	writeJSON(w, http.StatusOK, out)
}

// installBody is what a person gives when installing. Everything is optional;
// what an entry still needs comes back as an input_required answer.
type installBody struct {
	Name     string            `json:"name"`
	Lang     string            `json:"lang"`
	Secret   *string           `json:"secret"`
	Username string            `json:"username"`
	Env      map[string]string `json:"env"`
	// Update installs the newer version over the connector made earlier.
	Update bool `json:"update"`
	// For a template: the choices the template "use" endpoint takes.
	CredentialID          string            `json:"credential_id"`
	Model                 string            `json:"model"`
	EmbeddingCredentialID string            `json:"embedding_credential_id"`
	EmbeddingModel        string            `json:"embedding_model"`
	LibraryID             string            `json:"library_id"`
	Inputs                map[string]string `json:"inputs"`
}

func (b installBody) use() useBody {
	return useBody{CredentialID: b.CredentialID, Model: b.Model, EmbeddingCredentialID: b.EmbeddingCredentialID,
		EmbeddingModel: b.EmbeddingModel, LibraryID: b.LibraryID, Name: b.Name, Lang: b.Lang, Inputs: b.Inputs}
}

func (b installBody) input() marketplace.Input {
	return marketplace.Input{Name: b.Name, Lang: b.Lang, Secret: b.Secret, Username: b.Username, Env: b.Env, Update: b.Update}
}

// useTemplateInside runs the template "use" endpoint for a template of the
// catalog and returns its status and answer, so bundles can use it too.
func (s *Server) useTemplateInside(r *http.Request, orbitID, templateID string, in useBody) (int, map[string]any) {
	b, _ := json.Marshal(in)
	r2 := r.Clone(r.Context())
	r2.Body = io.NopCloser(bytes.NewReader(b))
	r2.ContentLength = int64(len(b))
	r2.URL.RawQuery = ""
	r2.SetPathValue("orbitID", orbitID)
	r2.SetPathValue("id", templateID)
	rec := httptest.NewRecorder()
	s.useTemplate(rec, r2)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out == nil {
		out = map[string]any{}
	}
	return rec.Code, out
}

func bodyErrCode(body map[string]any) string {
	if e, ok := body["error"].(map[string]any); ok {
		if c, ok := e["code"].(string); ok {
			return c
		}
	}
	return "failed"
}

func (s *Server) installMarketplaceEntry(w http.ResponseWriter, r *http.Request) {
	orbitID, id, actor := r.PathValue("orbitID"), r.PathValue("id"), accountID(r)
	role, ok := s.templateRole(w, r, orbitID)
	if !ok {
		return
	}
	if role == identity.RoleViewer {
		s.identityError(w, r, identity.ErrForbidden)
		return
	}
	var in installBody
	if err := decodeJSON(r, &in); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	it, err := s.d.Market.Find(r.Context(), orbitID, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "the catalog could not be loaded")
		return
	}
	if it == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such entry")
		return
	}
	res := map[string]any{"entry": it.ID, "kind": it.Kind, "version": it.Version}
	status := http.StatusCreated
	switch {
	case marketplace.IsConnector(it.Kind):
		out, err := s.d.Market.InstallConnector(r.Context(), orbitID, actor, *it, in.input())
		if err != nil {
			s.marketError(w, r, err)
			return
		}
		s.publishOrbit(orbitID, "connector.updated", map[string]string{"id": out.Connector.ID})
		res["status"], res["connector"], res["installed"] = out.Status, out.Connector, out.Install
		if out.Status == "updated" {
			status = http.StatusOK
		}
	case it.Kind == marketplace.KindTemplate:
		code, body := s.useTemplateInside(r, orbitID, it.ID, in.use())
		if code/100 != 2 {
			writeJSON(w, code, body)
			return
		}
		res["status"], res["template"] = "installed", body
	case it.Kind == marketplace.KindBundle:
		res["status"], res["items"] = s.installBundle(r, orbitID, actor, *it, in)
	}
	s.audit(r, orbitID, "marketplace.install", it.ID, map[string]any{"kind": it.Kind, "version": it.Version, "status": res["status"]})
	writeJSON(w, status, res)
}

// installBundle installs the entries of a bundle one by one. An entry that
// needs input (a key) is left for the person to install on its own; an entry
// already installed is skipped. The bundle counts as installed when all its
// entries are.
func (s *Server) installBundle(r *http.Request, orbitID, actor string, b marketplace.Item, in installBody) (string, []map[string]any) {
	ctx := r.Context()
	listing, err := s.d.Market.Catalog(ctx, orbitID)
	installs, ierr := s.d.Market.Installs(ctx, orbitID)
	items := []map[string]any{}
	if err != nil || ierr != nil {
		return "failed", items
	}
	byID := map[string]marketplace.Item{}
	for _, x := range listing.Items {
		byID[x.ID] = x
	}
	complete := true
	for _, id := range b.Source.Items {
		row := map[string]any{"id": id}
		items = append(items, row)
		x, ok := byID[id]
		switch {
		case !ok || x.Kind == marketplace.KindBundle:
			row["status"], row["error"] = "failed", "not_found"
		case func() bool { _, got := installs[id]; return got }():
			row["kind"], row["status"] = x.Kind, "already"
		case marketplace.IsConnector(x.Kind):
			row["kind"] = x.Kind
			out, err := s.d.Market.InstallConnector(ctx, orbitID, actor, x, marketplace.Input{Lang: in.Lang})
			var need *marketplace.InputRequired
			switch {
			case errors.As(err, &need):
				row["status"], row["fields"] = "needs_input", need.Fields
			case err != nil:
				row["status"], row["error"] = "failed", bundleErrorCode(err)
			default:
				row["status"], row["connector"] = "installed", out.Connector
				s.publishOrbit(orbitID, "connector.updated", map[string]string{"id": out.Connector.ID})
			}
		default:
			row["kind"] = x.Kind
			code, body := s.useTemplateInside(r, orbitID, x.ID, useBody{Lang: in.Lang})
			if code/100 == 2 {
				row["status"], row["template"] = "installed", body
			} else {
				row["status"], row["error"] = "failed", bodyErrCode(body)
			}
		}
		if st := row["status"]; st != "installed" && st != "already" {
			complete = false
		}
	}
	if !complete {
		return "partial", items
	}
	rec := marketplace.Install{EntryID: b.ID, Kind: b.Kind, Version: b.Version, RefKind: "bundle", RefName: b.Name.For(templateLang(r, in.Lang))}
	if err := s.d.Market.Record(ctx, orbitID, actor, rec); err != nil {
		s.d.Log.Warn("marketplace: bundle not recorded", "err", err)
	}
	return "installed", items
}

func bundleErrorCode(err error) string {
	var f *connector.Failure
	switch {
	case errors.As(err, &f):
		return "connector_" + f.Code
	case errors.Is(err, marketplace.ErrChecksum):
		return "checksum_mismatch"
	case errors.Is(err, marketplace.ErrFetch):
		return "fetch_failed"
	case errors.Is(err, marketplace.ErrTooLarge):
		return "too_large"
	case errors.Is(err, marketplace.ErrOff):
		return "unavailable"
	}
	return "failed"
}

// exportPublication gives the files that publish a template of this orbit
// somewhere else: the template file and an index with one entry pointing at it
// (relative address, sha256 inside). Put both in one folder on any web server
// and add the index address to MERCURY_MARKETPLACE_INDEXES of another Mercury.
//
//	?part=index     the index file only (a download)
//	?part=template  the template file only (a download)
//	(no part)       both, as JSON
func (s *Server) exportPublication(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("id")
	role, ok := s.templateRole(w, r, orbitID)
	if !ok {
		return
	}
	if !blueprint.IsUserID(id) {
		writeError(w, http.StatusNotFound, "not_found", "no such publication")
		return
	}
	t, err := s.d.Catalog.Get(r.Context(), orbitID, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such publication")
		return
	}
	if !s.canDeleteTemplate(r, t, role) {
		s.identityError(w, r, identity.ErrForbidden)
		return
	}
	idx, fileName, file, err := publicationFiles(t)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "the template could not be exported")
		return
	}
	s.audit(r, orbitID, "marketplace.export", t.ID, map[string]any{"version": t.Version})
	disposition := func(name, ctype string, body []byte) {
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		_, _ = w.Write(body)
	}
	switch r.URL.Query().Get("part") {
	case "index":
		disposition("index.json", "application/json", idx)
	case "template":
		disposition(fileName, "application/yaml", file)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"index": json.RawMessage(idx), "file_name": fileName, "file": string(file)})
	}
}

// publicationFiles builds the index and the template file of a publication.
func publicationFiles(t *blueprint.Template) (index []byte, fileName string, file []byte, err error) {
	if file, err = t.File(); err != nil {
		return nil, "", nil, err
	}
	// The file must read back as the template that is shared.
	if _, err = blueprint.ParseTemplate(file, "remote"); err != nil {
		return nil, "", nil, err
	}
	sum := sha256.Sum256(file)
	fileName = t.ID + ".yaml"
	author := "Mercury"
	if t.Author != nil && t.Author.Name != "" {
		author = t.Author.Name
	}
	e := marketplace.TemplateEntry(t, author, strconv.Itoa(max(t.Version, 1)))
	e.Source = marketplace.Source{URL: fileName, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(file)), Needs: t.Needs}
	index, err = json.MarshalIndent(marketplace.Index{Version: marketplace.IndexVersion, Name: author, Entries: []marketplace.Entry{e}}, "", "  ")
	return index, fileName, file, err
}
