package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"mercury/internal/blueprint"
	"mercury/internal/flow"
)

// Snippets are saved groups of flow nodes an orbit can insert into any of its
// flows. They follow the flows' permissions (area "flows"). Secrets are
// removed when a snippet is stored, the same way a blueprint export does it;
// the exported file also drops the ids of the orbit's providers, knowledge
// bases and connectors, which mean nothing in another orbit.

const snippetFormat = 1

func (s *Server) snippetRoutes(api routeMux) {
	base := "/api/v1/orbits/{orbitID}/snippets"
	one := base + "/{snippetID}"
	api.HandleFunc("GET "+base, s.authed(s.listSnippets))
	api.HandleFunc("POST "+base, s.authed(s.createSnippet))
	api.HandleFunc("POST "+base+"/import", s.authed(s.importSnippet))
	api.HandleFunc("GET "+one, s.authed(s.getSnippet))
	api.HandleFunc("PATCH "+one, s.authed(s.updateSnippet))
	api.HandleFunc("DELETE "+one, s.authed(s.deleteSnippet))
	api.HandleFunc("POST "+one+"/duplicate", s.authed(s.duplicateSnippet))
	api.HandleFunc("GET "+one+"/export", s.authed(s.exportSnippet))
}

// scrubNodes strips secrets from every node's settings.
func scrubNodes(nodes []flow.Node) []flow.Node {
	out := make([]flow.Node, len(nodes))
	for i, n := range nodes {
		out[i] = n
		if len(n.Data) == 0 {
			continue
		}
		var v any
		if json.Unmarshal(n.Data, &v) != nil {
			continue
		}
		if b, err := json.Marshal(blueprint.Scrub(v)); err == nil {
			out[i].Data = b
		}
	}
	return out
}

// orbitBound are settings that name something of one orbit.
func orbitBound(key string) bool {
	switch key {
	case "credential_id", "fallback_credential_id", "connector", "libraries":
		return true
	}
	return false
}

func stripOrbitIDs(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if orbitBound(k) {
				if _, isList := val.([]any); isList {
					x[k] = []any{}
				} else if _, isStr := val.(string); isStr {
					x[k] = ""
				}
				continue
			}
			x[k] = stripOrbitIDs(val)
		}
	case []any:
		for i := range x {
			x[i] = stripOrbitIDs(x[i])
		}
	}
	return v
}

func (s *Server) listSnippets(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Flows.Snippets(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) getSnippet(w http.ResponseWriter, r *http.Request) {
	sn, err := s.d.Flows.Snippet(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("snippetID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sn)
}

func (s *Server) saveSnippet(w http.ResponseWriter, r *http.Request, in flow.SnippetCreate) {
	orbitID := r.PathValue("orbitID")
	in.Nodes = scrubNodes(in.Nodes)
	sn, err := s.d.Flows.CreateSnippet(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	s.audit(r, orbitID, "snippet.create", sn.ID, map[string]any{"name": sn.Name})
	writeJSON(w, http.StatusCreated, sn)
}

func (s *Server) createSnippet(w http.ResponseWriter, r *http.Request) {
	var in flow.SnippetCreate
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	s.saveSnippet(w, r, in)
}

// snippetFile is the exported file.
type snippetFile struct {
	Format      int                 `json:"mercury_snippet"`
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Icon        string              `json:"icon,omitempty"`
	Nodes       []flow.Node         `json:"nodes"`
	Edges       []flow.Edge         `json:"edges"`
	Inputs      []flow.SnippetInput `json:"inputs,omitempty"`
}

func (s *Server) importSnippet(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
	if err != nil || len(raw) > 1<<20 {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the snippet file is larger than 1 MB")
		return
	}
	var f snippetFile
	if err := json.Unmarshal(raw, &f); err != nil || f.Format != snippetFormat {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]apiError{"error": {Code: "validation", Field: "file", Message: "this is not a Mercury snippet file"}})
		return
	}
	s.saveSnippet(w, r, flow.SnippetCreate{Name: f.Name, Description: f.Description, Icon: f.Icon, Nodes: f.Nodes, Edges: f.Edges, Inputs: f.Inputs})
}

func (s *Server) exportSnippet(w http.ResponseWriter, r *http.Request) {
	sn, err := s.d.Flows.Snippet(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("snippetID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	nodes := scrubNodes(sn.Nodes)
	for i, n := range nodes {
		var v any
		if json.Unmarshal(n.Data, &v) == nil {
			if b, err := json.Marshal(stripOrbitIDs(v)); err == nil {
				nodes[i].Data = b
			}
		}
	}
	f := snippetFile{Format: snippetFormat, Name: sn.Name, Description: sn.Description, Icon: sn.Icon, Nodes: nodes, Edges: sn.Edges, Inputs: sn.Inputs}
	name := strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r < 32 || r == '/' {
			return '_'
		}
		return r
	}, sn.Name)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="snippet.json"; filename*=UTF-8''`+url.PathEscape(name)+".snippet.json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(f)
}

func (s *Server) updateSnippet(w http.ResponseWriter, r *http.Request) {
	var in flow.SnippetPatch
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	sn, err := s.d.Flows.UpdateSnippet(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("snippetID"), in)
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sn)
}

func (s *Server) duplicateSnippet(w http.ResponseWriter, r *http.Request) {
	sn, err := s.d.Flows.DuplicateSnippet(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("snippetID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	s.audit(r, r.PathValue("orbitID"), "snippet.create", sn.ID, map[string]any{"name": sn.Name})
	writeJSON(w, http.StatusCreated, sn)
}

func (s *Server) deleteSnippet(w http.ResponseWriter, r *http.Request) {
	if err := s.d.Flows.DeleteSnippet(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("snippetID")); err != nil {
		s.flowError(w, r, err)
		return
	}
	s.audit(r, r.PathValue("orbitID"), "snippet.delete", r.PathValue("snippetID"), nil)
	w.WriteHeader(http.StatusNoContent)
}
