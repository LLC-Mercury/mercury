package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"mercury/internal/connector"
)

func (s *Server) registerConnectors(api *http.ServeMux) {
	if s.d.Connectors == nil {
		return
	}
	const base = "/api/v1/orbits/{orbitID}/connectors"
	api.HandleFunc("GET "+base, s.authed(s.listConnectors))
	api.HandleFunc("POST "+base, s.authed(s.createConnector))
	api.HandleFunc("POST "+base+"/preview", s.authed(s.previewConnector))
	api.HandleFunc("GET "+base+"/{connectorID}", s.authed(s.getConnector))
	api.HandleFunc("PATCH "+base+"/{connectorID}", s.authed(s.updateConnector))
	api.HandleFunc("DELETE "+base+"/{connectorID}", s.authed(s.deleteConnector))
	api.HandleFunc("POST "+base+"/{connectorID}/refresh", s.authed(s.refreshConnector))
	api.HandleFunc("POST "+base+"/{connectorID}/tools/{tool}/try", s.authed(s.tryTool))
}

// connectorError explains why a connector could not be reached or read.
func (s *Server) connectorError(w http.ResponseWriter, r *http.Request, err error, c *connector.Connector) {
	var f *connector.Failure
	if errors.As(err, &f) {
		body := map[string]any{"error": apiError{Code: "connector_" + f.Code, Message: f.Detail}}
		if c != nil {
			body["data"] = c // a refresh that failed still returns the connector
		}
		writeJSON(w, http.StatusUnprocessableEntity, body)
		return
	}
	s.studioError(w, r, err)
}

func (s *Server) listConnectors(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Connectors.List(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.connectorError(w, r, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) getConnector(w http.ResponseWriter, r *http.Request) {
	c, err := s.d.Connectors.Get(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("connectorID"))
	if err != nil {
		s.connectorError(w, r, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) createConnector(w http.ResponseWriter, r *http.Request) {
	var in connector.Input
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	c, err := s.d.Connectors.Create(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.connectorError(w, r, err, nil)
		return
	}
	if in.Secret != nil && *in.Secret != "" {
		s.audit(r, orbitID, "connector.secret", c.ID, map[string]any{"change": "set"})
	}
	s.publishOrbit(orbitID, "connector.updated", map[string]string{"id": c.ID})
	writeJSON(w, http.StatusCreated, c)
}

// previewConnector shows the tool a flow would give before it is connected.
func (s *Server) previewConnector(w http.ResponseWriter, r *http.Request) {
	var in connector.Input
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	c, err := s.d.Connectors.Preview(r.Context(), r.PathValue("orbitID"), accountID(r), in)
	if err != nil {
		s.connectorError(w, r, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) updateConnector(w http.ResponseWriter, r *http.Request) {
	var in connector.Input
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	c, err := s.d.Connectors.Update(r.Context(), orbitID, accountID(r), r.PathValue("connectorID"), in)
	if err != nil {
		s.connectorError(w, r, err, nil)
		return
	}
	if in.Secret != nil {
		change := "set"
		if *in.Secret == "" {
			change = "remove"
		}
		s.audit(r, orbitID, "connector.secret", c.ID, map[string]any{"change": change})
	}
	s.publishOrbit(orbitID, "connector.updated", map[string]string{"id": c.ID})
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) refreshConnector(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	c, err := s.d.Connectors.Refresh(r.Context(), orbitID, accountID(r), r.PathValue("connectorID"))
	if c != nil {
		s.publishOrbit(orbitID, "connector.updated", map[string]string{"id": c.ID})
	}
	if err != nil {
		s.connectorError(w, r, err, c)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) deleteConnector(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("connectorID")
	if err := s.d.Connectors.Delete(r.Context(), orbitID, accountID(r), id); err != nil {
		s.connectorError(w, r, err, nil)
		return
	}
	s.audit(r, orbitID, "connector.delete", id, nil)
	s.publishOrbit(orbitID, "connector.deleted", map[string]string{"id": id})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) tryTool(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	out, err := s.d.Connectors.Try(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("connectorID"), r.PathValue("tool"), in.Arguments)
	if err != nil {
		s.connectorError(w, r, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
