package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mercury/internal/identity"
	"mercury/internal/notify"
)

func (s *Server) registerNotify(api *http.ServeMux) {
	if s.d.Notify == nil {
		return
	}
	// Test sends and chat lookups reach Telegram or the mail server: a
	// small budget per orbit keeps a script from spamming through Mercury.
	s.notifyLimit = newRateLimiter(10, time.Minute, 10)
	const base = "/api/v1/orbits/{orbitID}/channels"
	api.HandleFunc("GET "+base, s.authed(s.getChannels))
	api.HandleFunc("PUT "+base+"/telegram", s.authed(s.connectTelegram))
	api.HandleFunc("DELETE "+base+"/telegram", s.authed(s.disconnectTelegram))
	api.HandleFunc("GET "+base+"/telegram/chats", s.authed(s.telegramChats))
	api.HandleFunc("POST "+base+"/test", s.authed(s.testChannels))
}

// notifyError answers with a channel failure, or falls back to the usual mapping.
func (s *Server) notifyError(w http.ResponseWriter, r *http.Request, err error) {
	var ne *notify.Error
	if errors.As(err, &ne) {
		status := http.StatusUnprocessableEntity
		switch ne.Code {
		case notify.CodeTelegramRateLimited:
			status = http.StatusTooManyRequests
			if ne.RetryAfter > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(max(1, int(ne.RetryAfter.Seconds()))))
			}
		case notify.CodeTelegramUnreachable, notify.CodeEmailUnreachable:
			status = http.StatusBadGateway
		case notify.CodeTelegramNotSet:
			status = http.StatusConflict
		}
		writeError(w, status, ne.Code, ne.Message)
		return
	}
	s.identityError(w, r, err)
}

// notifyAllowed spends one unit of the orbit's notification budget.
func (s *Server) notifyAllowed(w http.ResponseWriter, r *http.Request, what string) bool {
	if s.notifyLimit.allow(what + ":" + r.PathValue("orbitID")) {
		return true
	}
	w.Header().Set("Retry-After", "60")
	writeError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts, try again in a minute")
	return false
}

func (s *Server) getChannels(w http.ResponseWriter, r *http.Request) {
	ch, err := s.d.Notify.Channels(r.Context(), r.PathValue("orbitID"), accountID(r))
	if err != nil {
		s.notifyError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, ch)
}

func (s *Server) connectTelegram(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	if err := s.d.Notify.Require(r.Context(), orbitID, accountID(r), identity.RoleAdmin); err != nil {
		s.notifyError(w, r, err)
		return
	}
	if !s.notifyAllowed(w, r, "telegram") {
		return
	}
	bot, err := s.d.Notify.ConnectTelegram(r.Context(), orbitID, accountID(r), in.Token)
	if err != nil {
		s.notifyError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "channels.updated", map[string]string{"telegram": bot})
	writeJSON(w, http.StatusOK, map[string]any{"configured": true, "bot": bot})
}

func (s *Server) disconnectTelegram(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	if err := s.d.Notify.DisconnectTelegram(r.Context(), orbitID, accountID(r)); err != nil {
		s.notifyError(w, r, err)
		return
	}
	s.publishOrbit(orbitID, "channels.updated", map[string]string{"telegram": ""})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) telegramChats(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	if err := s.d.Notify.Require(r.Context(), orbitID, accountID(r), identity.RoleAdmin); err != nil {
		s.notifyError(w, r, err)
		return
	}
	if !s.notifyAllowed(w, r, "telegram") {
		return
	}
	chats, err := s.d.Notify.Chats(r.Context(), orbitID, accountID(r))
	if err != nil {
		s.notifyError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": chats})
}

// channelResult is one channel's outcome of a test send.
type channelResult struct {
	OK      bool   `json:"ok"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

func (s *Server) resultOf(r *http.Request, err error) *channelResult {
	if err == nil {
		return &channelResult{OK: true}
	}
	var ne *notify.Error
	if errors.As(err, &ne) {
		return &channelResult{Code: ne.Code, Message: ne.Message}
	}
	s.d.Log.Error("notification test failed", "path", redactPath(r.URL.Path), "err", err)
	return &channelResult{Code: "internal", Message: "internal error"}
}

// testChannels sends a test message. The answer is 200 with a result per
// requested channel, even when sending failed.
func (s *Server) testChannels(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email        string `json:"email"`
		TelegramChat string `json:"telegram_chat"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	in.Email, in.TelegramChat = strings.TrimSpace(in.Email), strings.TrimSpace(in.TelegramChat)
	if in.Email == "" && in.TelegramChat == "" {
		s.identityError(w, r, &identity.ValidationError{Field: "email", Reason: "required", Message: "give an email address or a Telegram chat id"})
		return
	}
	orbitID, actor := r.PathValue("orbitID"), accountID(r)
	if err := s.d.Notify.Require(r.Context(), orbitID, actor, identity.RoleAdmin); err != nil {
		s.notifyError(w, r, err)
		return
	}
	if !s.notifyAllowed(w, r, "test") {
		return
	}
	ru := true
	if acc, err := s.d.Identity.Account(r.Context(), actor); err == nil && acc.Locale == "en" {
		ru = false
	}
	m := notify.Message{OrbitID: orbitID, TelegramChat: in.TelegramChat, Link: s.d.PublicURL,
		Subject: "Mercury: проверка уведомлений", Button: "Открыть Mercury",
		Text: "Это тестовое сообщение. Если вы его видите, канал настроен: сюда придут просьбы из процессов, которые ждут решения человека."}
	if !ru {
		m.Subject, m.Button = "Mercury: notification test", "Open Mercury"
		m.Text = "This is a test message. If you can see it, the channel works: flows that wait for a person will ask here."
	}
	if in.Email != "" {
		m.Email = []string{in.Email}
	}
	res, err := s.d.Notify.Test(r.Context(), actor, m)
	if err != nil {
		s.notifyError(w, r, err)
		return
	}
	out := map[string]*channelResult{}
	if in.Email != "" {
		out["email"] = s.resultOf(r, res.Email)
	}
	if in.TelegramChat != "" {
		out["telegram"] = s.resultOf(r, res.Telegram)
	}
	writeJSON(w, http.StatusOK, out)
}
