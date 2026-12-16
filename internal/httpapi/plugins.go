package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"mercury/internal/connector"
)

// Plugin permissions, debugging and endpoints.
//
//   - /plugin-settings: who may install plugins and who may use debugging.
//   - /plugins/debug: debug keys, debug plugins and their calls (admins).
//     POST /api/v1/plugin-debug/upload is how mercuryctl sends a build: no
//     session, the debug key in the Authorization header is the credential.
//   - /plugins/endpoints: enabling the endpoints plugins declare (admins).
//     /x/{token}/... is where outside services call them: no session, the
//     token in the address is the credential.

const debugUploadPath = "/api/v1/plugin-debug/upload"

func (s *Server) registerPlugins(api routeMux) {
	if s.d.Connectors == nil {
		return
	}
	const o = "/api/v1/orbits/{orbitID}"
	api.HandleFunc("GET "+o+"/plugin-settings", s.authed(s.getPluginSettings))
	api.HandleFunc("PUT "+o+"/plugin-settings", s.authed(s.putPluginSettings))
	api.HandleFunc("GET "+o+"/plugins/debug", s.authed(s.getPluginDebug))
	api.HandleFunc("POST "+o+"/plugins/debug/keys", s.authed(s.createDebugKey))
	api.HandleFunc("DELETE "+o+"/plugins/debug/keys/{keyID}", s.authed(s.revokeDebugKey))
	api.HandleFunc("GET "+o+"/plugins/debug/plugins/{connectorID}/calls", s.authed(s.debugCalls))
	api.HandleFunc("GET "+o+"/plugins/endpoints", s.authed(s.listPluginEndpoints))
	api.HandleFunc("GET "+o+"/plugins/endpoints/calls", s.authed(s.pluginEndpointCalls))
	api.HandleFunc("POST "+o+"/plugins/endpoints/{connectorID}/{name}/enable", s.authed(s.endpointAction("enable")))
	api.HandleFunc("POST "+o+"/plugins/endpoints/{connectorID}/{name}/disable", s.authed(s.endpointAction("disable")))
	api.HandleFunc("POST "+o+"/plugins/endpoints/{connectorID}/{name}/rotate", s.authed(s.endpointAction("rotate")))
}

// registerPluginPublic adds the two routes that carry no session.
func (s *Server) registerPluginPublic(root *http.ServeMux) {
	if s.d.Connectors == nil {
		return
	}
	root.HandleFunc("POST "+debugUploadPath, s.debugUpload(newRateLimiter(30, time.Minute, 10)))
	// Each endpoint may be called about once a second, with bursts of 20 (as webhooks).
	h := s.serveEndpoint(newRateLimiter(60, time.Minute, 20))
	root.HandleFunc("/x/{token}", h)
	root.HandleFunc("/x/{token}/{rest...}", h)
}

// pluginError maps what the plugin services return; the rest is a connector error.
func (s *Server) pluginError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, connector.ErrDebugOff):
		writeError(w, http.StatusForbidden, "debug_off", "plugin debugging is turned off for this orbit: an owner turns it on in the plugin permissions")
	case errors.Is(err, connector.ErrTooManyDebugKeys):
		writeError(w, http.StatusConflict, "too_many_debug_keys", "an orbit may have at most 3 active debug keys: revoke one first")
	case errors.Is(err, connector.ErrTooManyDebugPlugins):
		writeError(w, http.StatusConflict, "too_many_debug_plugins", "a debug key may hold at most 5 plugins")
	case errors.Is(err, connector.ErrBadDebugKey):
		writeError(w, http.StatusUnauthorized, "invalid_debug_key", "the debug key is invalid, revoked or expired")
	case errors.Is(err, connector.ErrDebugEndpoint):
		writeError(w, http.StatusConflict, "debug_plugin_endpoint", "a debug plugin cannot expose endpoints")
	default:
		s.connectorError(w, r, err, nil)
	}
}

func (s *Server) getPluginSettings(w http.ResponseWriter, r *http.Request) {
	set, err := s.d.Connectors.PluginSettings(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.pluginError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, set)
}

func (s *Server) putPluginSettings(w http.ResponseWriter, r *http.Request) {
	var in connector.PluginSettings
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	set, err := s.d.Connectors.SetPluginSettings(r.Context(), orbitID, accountID(r), in)
	if err != nil {
		s.pluginError(w, r, err)
		return
	}
	s.audit(r, orbitID, "plugin.settings_update", orbitID, map[string]any{"install_policy": set.InstallPolicy, "debug_policy": set.DebugPolicy})
	writeJSON(w, http.StatusOK, set)
}

// ---- debugging ----

func (s *Server) getPluginDebug(w http.ResponseWriter, r *http.Request) {
	orbitID, actor := r.PathValue("orbitID"), accountID(r)
	set, err := s.d.Connectors.PluginSettings(r.Context(), orbitID, actor)
	if err != nil {
		s.pluginError(w, r, err)
		return
	}
	keys, err := s.d.Connectors.DebugKeys(r.Context(), orbitID, actor)
	if err != nil {
		s.pluginError(w, r, err)
		return
	}
	plugins, err := s.d.Connectors.DebugPlugins(r.Context(), orbitID, actor)
	if err != nil {
		s.pluginError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": set, "keys": keys, "plugins": plugins,
		"limits": map[string]any{"keys": connector.MaxDebugKeys, "max_hours": int(connector.MaxDebugTTL / time.Hour)}})
}

func (s *Server) createDebugKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name  string `json:"name"`
		Hours int    `json:"hours"` // 0 means the longest (7 days)
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	k, secret, err := s.d.Connectors.CreateDebugKey(r.Context(), orbitID, accountID(r), in.Name, time.Duration(in.Hours)*time.Hour)
	if err != nil {
		s.pluginError(w, r, err)
		return
	}
	s.audit(r, orbitID, "plugin.debug_key_create", k.ID, map[string]any{"name": k.Name, "expires_at": k.ExpiresAt.UTC().Format(time.RFC3339)})
	writeJSON(w, http.StatusCreated, map[string]any{"key": k, "secret": secret})
}

func (s *Server) revokeDebugKey(w http.ResponseWriter, r *http.Request) {
	orbitID, id := r.PathValue("orbitID"), r.PathValue("keyID")
	if err := s.d.Connectors.RevokeDebugKey(r.Context(), orbitID, accountID(r), id); err != nil {
		s.pluginError(w, r, err)
		return
	}
	s.audit(r, orbitID, "plugin.debug_key_revoke", id, nil)
	s.publishOrbit(orbitID, "connector.updated", map[string]string{"id": ""})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) debugCalls(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Connectors.DebugCalls(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("connectorID"))
	if err != nil {
		s.pluginError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "log_capture": true})
}

// debugUpload takes a build from mercuryctl. The debug key in the
// Authorization header says which orbit it is for.
func (s *Server) debugUpload(limit *rateLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || secret == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "send the debug key as Authorization: Bearer mdk-...")
			return
		}
		if !s.keyAllowed(limit, r, "dbg:", secret) {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many uploads, try again in a minute")
			return
		}
		key, err := s.d.Connectors.AuthDebugKey(r.Context(), secret)
		if err != nil {
			s.pluginError(w, r, err)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, pluginUploadLimit)
		f, ok := readPluginForm(w, r)
		if !ok {
			return
		}
		var env map[string]string
		if len(bytes.TrimSpace(f.config)) > 0 {
			if err := json.Unmarshal(f.config, &env); err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "config must be a JSON object of strings")
				return
			}
		}
		// The same file scan as any plugin upload.
		if err := s.scanPluginAs(r.Context(), key.OrbitID, "", f.name, f.wasm); err != nil {
			if !s.fileScanError(w, err) {
				s.d.Log.Error("file scan failed", "err", err)
				writeError(w, http.StatusInternalServerError, "internal", "internal error")
			}
			return
		}
		up, err := s.d.Connectors.UploadDebug(r.Context(), key, bytes.NewReader(f.wasm), f.manifest, env)
		if err != nil {
			s.pluginError(w, r, err)
			return
		}
		if err := s.d.Identity.Audit(r.Context(), key.OrbitID, "", "plugin.debug_upload", up.ConnectorID,
			map[string]any{"name": up.Name, "size": up.Size, "key": key.Name, "replaced": up.Replaced}); err != nil {
			s.d.Log.Error("audit write failed", "action", "plugin.debug_upload", "err", err)
		}
		s.publishOrbit(key.OrbitID, "connector.updated", map[string]string{"id": up.ConnectorID})
		writeJSON(w, http.StatusCreated, up)
	}
}

// ---- endpoints ----

type endpointView struct {
	connector.EndpointState
	URL string `json:"url,omitempty"`
}

func (s *Server) endpointURL(r *http.Request, token string) string {
	if token == "" {
		return ""
	}
	base := strings.TrimRight(s.d.PublicURL, "/")
	if base == "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		base = scheme + "://" + r.Host
	}
	return base + "/x/" + token
}

func (s *Server) endpointView(r *http.Request, st connector.EndpointState) endpointView {
	v := endpointView{EndpointState: st}
	v.URL = s.endpointURL(r, st.Token)
	return v
}

func (s *Server) listPluginEndpoints(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Connectors.Endpoints(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.pluginError(w, r, err)
		return
	}
	out := make([]endpointView, len(list))
	for i, st := range list {
		out[i] = s.endpointView(r, st)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out, "limits": map[string]any{
		"body_bytes": connector.MaxEndpointBody, "rate_per_minute": 60}})
}

func (s *Server) pluginEndpointCalls(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.d.Connectors.EndpointCalls(r.Context(), r.PathValue("orbitID"), accountID(r), r.URL.Query().Get("endpoint"), limit)
	if err != nil {
		s.pluginError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) endpointAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		orbitID, actor := r.PathValue("orbitID"), accountID(r)
		cid, name := r.PathValue("connectorID"), r.PathValue("name")
		var st *connector.EndpointState
		var err error
		switch action {
		case "enable":
			st, err = s.d.Connectors.EnableEndpoint(r.Context(), orbitID, actor, cid, name)
		case "disable":
			st, err = s.d.Connectors.DisableEndpoint(r.Context(), orbitID, actor, cid, name)
		default:
			st, err = s.d.Connectors.RotateEndpoint(r.Context(), orbitID, actor, cid, name)
		}
		if err != nil {
			s.pluginError(w, r, err)
			return
		}
		s.audit(r, orbitID, "plugin.endpoint_"+action, st.ID, map[string]any{"connector": st.ConnectorName, "endpoint": st.Name})
		writeJSON(w, http.StatusOK, s.endpointView(r, *st))
	}
}

// serveEndpoint answers /x/{token}/...: it hands the request to the plugin
// and writes back what the plugin answers. Unknown and disabled tokens are
// 404; a plugin that fails is 502, a timeout 504.
func (s *Server) serveEndpoint(limit *rateLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := r.PathValue("token")
		if !s.keyAllowed(limit, r, "x:", token) {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many calls to this endpoint, try again in a minute")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, connector.MaxEndpointBody)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "the body is larger than 1 MB")
				return
			}
			writeError(w, http.StatusBadRequest, "bad_request", "could not read the body")
			return
		}
		headers := make(map[string]string, len(r.Header))
		for k := range r.Header {
			lk := strings.ToLower(k)
			if lk == "cookie" {
				continue
			}
			headers[lk] = r.Header.Get(k)
		}
		rest := "/" + r.PathValue("rest")
		started := time.Now()
		resp, meta, err := s.d.Connectors.Dispatch(r.Context(), token, connector.EndpointRequest{
			Method: r.Method, Path: rest, Query: map[string][]string(url.Values(r.URL.Query())), Headers: headers, Body: body, RemoteIP: s.clientIP(r)})
		var me *connector.MethodError
		var f *connector.Failure
		switch {
		case errors.Is(err, connector.ErrEndpointNotFound):
			writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
			return
		case errors.As(err, &me):
			w.Header().Set("Allow", me.Allow)
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", me.Error())
			return
		case errors.As(err, &f) && f.Code == "plugin_timeout":
			s.logEndpoint(meta, r, http.StatusGatewayTimeout, started)
			writeError(w, http.StatusGatewayTimeout, "plugin_timeout", "the plugin did not answer in time")
			return
		case err != nil:
			if errors.Is(err, context.Canceled) {
				return
			}
			s.d.Log.Warn("plugin endpoint failed", "err", err)
			s.logEndpoint(meta, r, http.StatusBadGateway, started)
			writeError(w, http.StatusBadGateway, "plugin_failed", "the plugin failed to handle the request")
			return
		}
		h := w.Header()
		for k, v := range resp.Headers {
			h.Set(k, v)
		}
		if h.Get("Content-Type") == "" {
			h.Set("Content-Type", "text/plain; charset=utf-8")
		}
		// The answer is the plugin's, on Mercury's address: it may not run scripts here.
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		w.WriteHeader(resp.Status)
		_, _ = w.Write(resp.Body)
		s.logEndpoint(meta, r, resp.Status, started)
	}
}

func (s *Server) logEndpoint(m *connector.EndpointMeta, r *http.Request, status int, started time.Time) {
	if m == nil {
		return
	}
	s.d.Log.Info("plugin endpoint", "orbit", m.OrbitID, "endpoint", m.EndpointID, "name", m.Name, "method", r.Method, "status", status, "ms", time.Since(started).Milliseconds())
}
