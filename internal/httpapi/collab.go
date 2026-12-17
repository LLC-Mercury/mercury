package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mercury/internal/collab"
	"mercury/internal/identity"
)

// collabHeader carries the sender's collab session on a draft save, so the room
// can tell its own save from a write made somewhere else.
const collabHeader = "X-Collab-Session"

// maxCollabBody bounds one POST: a seed or compacted state of 2 MB in base64.
const maxCollabBody = 3 << 20

func (s *Server) collabRoutes(api routeMux) {
	path := "/api/v1/orbits/{orbitID}/flows/{flowID}/collab"
	api.HandleFunc("GET "+path, s.authed(s.collabStream))
	api.HandleFunc("POST "+path, s.authed(s.collabPost))
}

// collabAccess checks membership and returns whether the caller may edit.
func (s *Server) collabAccess(w http.ResponseWriter, r *http.Request) (canEdit, ok bool) {
	role, err := s.d.Identity.Role(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return false, false
	}
	return role != identity.RoleViewer, true
}

// collabStream is the room's way down: Server-Sent Events. The first event is
// "hello" (who is here, the stored updates, whether this tab must send the base);
// then update, aware, join, leave, saved and external as they happen.
func (s *Server) collabStream(w http.ResponseWriter, r *http.Request) {
	orbitID, flowID := r.PathValue("orbitID"), r.PathValue("flowID")
	canEdit, ok := s.collabAccess(w, r)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "streaming unsupported")
		return
	}
	// The flow must exist in this orbit (and the caller may read it).
	if _, err := s.d.Flows.Get(r.Context(), orbitID, accountID(r), flowID); err != nil {
		s.flowError(w, r, err)
		return
	}
	rev, _ := strconv.Atoi(r.URL.Query().Get("rev"))
	name := "?"
	if acc, err := s.d.Identity.Account(r.Context(), accountID(r)); err == nil {
		name = strings.TrimSpace(acc.Name)
		if name == "" {
			name, _, _ = strings.Cut(acc.Email, "@")
		}
	}
	j, err := s.collab.Join(flowID, accountID(r), name, canEdit, rev)
	if errors.Is(err, collab.ErrRoomFull) {
		writeError(w, http.StatusTooManyRequests, "collab_room_full", "too many people have this flow open")
		return
	}
	if err != nil {
		s.d.Log.Error("collab join failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	defer j.Sub.Close()
	defer s.collab.Leave(flowID, j.Hello.Session)

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	hello, _ := json.Marshal(j.Hello)
	_, _ = fmt.Fprintf(w, "retry: 2000\nevent: hello\ndata: %s\n\n", hello)
	flusher.Flush()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if !s.stillAuthed(r) {
				return
			}
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case ev, ok := <-j.Sub.C:
			if !ok {
				return // too slow; the client reconnects and gets the whole state again
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, ev.Data)
			flusher.Flush()
		}
	}
}

type collabIn struct {
	Session string          `json:"session"`
	Kind    string          `json:"kind"` // update, compact, aware
	Data    string          `json:"data"` // base64 Yjs update, for update and compact
	Seed    bool            `json:"seed"`
	Covers  uint64          `json:"covers"`
	Aware   json.RawMessage `json:"aware"`
}

// collabPost is the way up: Yjs updates and presence. Viewers may only send presence.
func (s *Server) collabPost(w http.ResponseWriter, r *http.Request) {
	flowID := r.PathValue("flowID")
	canEdit, ok := s.collabAccess(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxCollabBody)
	var in collabIn
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if !s.collabLimit.allow("collab:" + in.Session) {
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many collab messages, slow down")
		return
	}
	var err error
	switch in.Kind {
	case "aware":
		err = s.collab.Aware(flowID, in.Session, accountID(r), in.Aware)
	case "update", "compact":
		var data []byte
		if data, err = base64.StdEncoding.DecodeString(in.Data); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "data is not base64")
			return
		}
		var seq uint64
		seq, err = s.collab.Apply(flowID, in.Session, accountID(r), canEdit, collab.Post{Kind: in.Kind, Data: data, Seed: in.Seed, Covers: in.Covers})
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]uint64{"seq": seq})
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "unknown kind")
		return
	}
	if err != nil {
		s.collabError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) collabError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, collab.ErrNoSession):
		writeError(w, http.StatusGone, "collab_gone", "this session is over; reconnect")
	case errors.Is(err, collab.ErrReadOnly):
		writeError(w, http.StatusForbidden, "forbidden", "viewers cannot change the flow")
	case errors.Is(err, collab.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "collab_too_large", "the message is too large")
	case errors.Is(err, collab.ErrEmpty):
		writeError(w, http.StatusBadRequest, "bad_request", "empty update")
	case errors.Is(err, collab.ErrNotSeeded), errors.Is(err, collab.ErrAlreadySeeded), errors.Is(err, collab.ErrBadCompaction):
		writeError(w, http.StatusConflict, "collab_state", err.Error())
	case errors.Is(err, collab.ErrHistoryFull):
		writeError(w, http.StatusConflict, "collab_compact", "compact the room's state first")
	default:
		s.d.Log.Error("collab failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
	}
}

// collabSaved tells the flow's room that its draft was written.
func (s *Server) collabSaved(r *http.Request, flowID string, revision int) {
	s.collab.Saved(flowID, r.Header.Get(collabHeader), accountID(r), revision)
}
