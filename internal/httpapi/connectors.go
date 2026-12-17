package httpapi

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"mercury/internal/connector"
)

func (s *Server) registerConnectors(api routeMux) {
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
	api.HandleFunc("POST "+base+"/{connectorID}/oauth/start", s.authed(s.oauthStart))
	api.HandleFunc("GET "+base+"/stdio-commands", s.authed(s.stdioCommands))
	api.HandleFunc("POST "+base+"/plugin-upload", s.authed(s.uploadPlugin))
	s.registerPlugins(api)
	api.HandleFunc("GET "+oauthCallbackPath, s.limited(s.oauthCallback))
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

const (
	oauthCallbackPath = "/api/v1/connectors/oauth/callback"
	oauthCookie       = "mercury_mcp_oauth"
	oauthCookieTTL    = 10 * time.Minute
)

func (s *Server) stdioCommands(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.d.Connectors.StdioInfo())
}

// oauthStart begins the sign-in of an MCP connector and returns where to send
// the browser. The state also goes into a cookie, so the callback only
// finishes a sign-in that this browser started.
func (s *Server) oauthStart(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("connectorID")
	authURL, state, err := s.d.Connectors.OAuthStart(r.Context(), orbitID, accountID(r), id)
	if err != nil {
		s.connectorError(w, r, err, nil)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: oauthCookie, Value: state, Path: oauthCallbackPath, MaxAge: int(oauthCookieTTL.Seconds()), //nolint:gosec // Secure follows the deployment's TLS setting (plain HTTP only for local development)
		HttpOnly: true, Secure: s.d.Secure, SameSite: http.SameSiteLaxMode}) // Lax: the callback is a cross-site redirect
	s.audit(r, orbitID, "connector.oauth_start", id, nil)
	writeJSON(w, http.StatusOK, map[string]string{"url": authURL})
}

func oauthDone(w http.ResponseWriter, r *http.Request, result, connectorID string) {
	q := url.Values{"oauth": {result}}
	if connectorID != "" {
		q.Set("connector", connectorID)
	}
	http.Redirect(w, r, "/?"+q.Encode(), http.StatusSeeOther)
}

// oauthCallback is where the authorization server sends the browser back.
func (s *Server) oauthCallback(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(oauthCookie)
	http.SetCookie(w, &http.Cookie{Name: oauthCookie, Value: "", Path: oauthCallbackPath, MaxAge: -1, //nolint:gosec // Secure follows the deployment's TLS setting (plain HTTP only for local development)
		HttpOnly: true, Secure: s.d.Secure, SameSite: http.SameSiteLaxMode}) // one try per cookie
	q := r.URL.Query()
	state := q.Get("state")
	if err != nil || state == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(state)) != 1 {
		oauthDone(w, r, "state", "")
		return
	}
	if q.Get("error") != "" {
		oauthDone(w, r, "denied", "")
		return
	}
	code := q.Get("code")
	if code == "" || len(code) > 4096 {
		oauthDone(w, r, "failed", "")
		return
	}
	orbitID, id, err := s.d.Connectors.OAuthCallback(r.Context(), state, code)
	if err != nil {
		s.d.Log.Warn("connector sign-in failed", "connector", id, "err", err)
		oauthDone(w, r, "failed", id)
		return
	}
	s.publishOrbit(orbitID, "connector.updated", map[string]string{"id": id})
	oauthDone(w, r, "ok", id)
}

// pluginUploadLimit bounds a plugin upload's body: the module plus the form.
const pluginUploadLimit = connector.MaxPluginSize + 1<<20

func isPluginUpload(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/orbits/") && strings.HasSuffix(r.URL.Path, "/connectors/plugin-upload")
}

// pluginForm is a plugin upload read from its multipart body.
type pluginForm struct {
	name     string
	wasm     []byte
	manifest []byte
	config   []byte // debug uploads: the plugin's settings as a JSON object
}

// readPluginForm reads the module ("file"), the optional manifest ("manifest",
// a field or a file) and the optional "config" field. It answers the error
// itself and returns false when the body is unusable.
func readPluginForm(w http.ResponseWriter, r *http.Request) (*pluginForm, bool) {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "multipart/form-data" {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "send the plugin as multipart/form-data")
		return nil, false
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart body")
		return nil, false
	}
	var f pluginForm
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the plugin is larger than 20 MB")
			return nil, false
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart body")
			return nil, false
		}
		switch part.FormName() {
		case "file":
			f.name = part.FileName()
			f.wasm, err = io.ReadAll(io.LimitReader(part, connector.MaxPluginSize+1))
		case "manifest":
			f.manifest, err = io.ReadAll(io.LimitReader(part, 256<<10))
		case "config":
			f.config, err = io.ReadAll(io.LimitReader(part, 64<<10))
		}
		_ = part.Close()
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the plugin is larger than 20 MB")
			return nil, false
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart body")
			return nil, false
		}
	}
	if len(f.wasm) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "no file in the request")
		return nil, false
	}
	return &f, true
}

// uploadPlugin stores a plugin module and answers with its hash and manifest.
// The form has the module in "file" and, optionally, a manifest in "manifest"
// (a field or a file); without one the module's own describe function is used.
func (s *Server) uploadPlugin(w http.ResponseWriter, r *http.Request) {
	f, ok := readPluginForm(w, r)
	if !ok {
		return
	}
	orbitID := r.PathValue("orbitID")
	// Refuse before scanning: who may install is the orbit's setting.
	if err := s.d.Connectors.CheckPluginInstall(r.Context(), orbitID, accountID(r)); err != nil {
		s.pluginError(w, r, err)
		return
	}
	if err := s.scanPlugin(r, orbitID, f.name, f.wasm); err != nil {
		if !s.fileScanError(w, err) {
			s.d.Log.Error("file scan failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "internal error")
		}
		return
	}
	up, err := s.d.Connectors.UploadPlugin(r.Context(), orbitID, accountID(r), bytes.NewReader(f.wasm), f.manifest)
	if err != nil {
		s.pluginError(w, r, err)
		return
	}
	s.audit(r, orbitID, "connector.plugin_upload", up.SHA256, map[string]any{"name": up.Manifest.Name, "size": up.Size})
	writeJSON(w, http.StatusCreated, up)
}
