package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"mercury/internal/egress"
)

// DefaultTelegramURL is the Bot API base.
const DefaultTelegramURL = "https://api.telegram.org"

var (
	tokenRe = regexp.MustCompile(`^[0-9]{3,20}:[A-Za-z0-9_-]{20,100}$`)
	chatRe  = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z][A-Za-z0-9_]{3,31})$`)
)

func validToken(t string) bool { return tokenRe.MatchString(t) }

// ValidChat reports whether s looks like a Telegram chat id or @channel.
func ValidChat(s string) bool { return chatRe.MatchString(strings.TrimSpace(s)) }

// tgResponse is the Bot API envelope.
type tgResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

// call posts a Bot API method. Errors never contain the token: the URL
// carries it, so transport errors are unwrapped from *url.Error.
func (s *Service) call(ctx context.Context, token, method string, body any, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.telegram+"/bot"+token+"/"+method, bytes.NewReader(b))
	if err != nil {
		return telegramErr(CodeTelegramError, "bad Bot API address")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		if egress.IsBlocked(err) {
			return telegramErr(CodeTelegramUnreachable, "the Bot API address is in a private network and outbound calls there are not allowed")
		}
		if ctx.Err() != nil {
			return telegramErr(CodeTelegramUnreachable, "Telegram did not answer in time")
		}
		return telegramErr(CodeTelegramUnreachable, "cannot reach Telegram: %v", unwrapNet(err))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return telegramErr(CodeTelegramUnreachable, "the answer from Telegram broke off")
	}
	var r tgResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return telegramErr(CodeTelegramError, "Telegram answered %d with something that is not the Bot API", resp.StatusCode)
	}
	if !r.OK {
		return tgFailure(method, r, resp.StatusCode)
	}
	if out != nil {
		if err := json.Unmarshal(r.Result, out); err != nil {
			return telegramErr(CodeTelegramError, "unexpected answer from Telegram to %s", method)
		}
	}
	return nil
}

// tgFailure turns a Bot API error into a sentence with what to do.
func tgFailure(method string, r tgResponse, status int) error {
	code := r.ErrorCode
	if code == 0 {
		code = status
	}
	desc := oneLine(r.Description)
	low := strings.ToLower(desc)
	switch {
	case code == 401 || code == 404:
		return telegramErr(CodeTelegramBadToken, "Telegram does not accept the bot token: it is wrong or was revoked. Get a new one from @BotFather")
	case code == 400 && strings.Contains(low, "chat not found"):
		return telegramErr(CodeTelegramChat, "chat not found: the person must open the bot in Telegram and send /start (for a group, add the bot to it), then use the chat id from «Найти чат»")
	case code == 403:
		e := telegramErr(CodeTelegramBlocked, "the bot cannot write to this chat: the person blocked it or the bot was removed from the group")
		if desc != "" {
			e.Message += " (" + desc + ")"
		}
		return e
	case code == 429:
		wait := r.Parameters.RetryAfter
		if wait <= 0 {
			wait = 30
		}
		e := telegramErr(CodeTelegramRateLimited, "Telegram asks to slow down: retry in %d s", wait)
		e.RetryAfter = time.Duration(wait) * time.Second
		return e
	case code == 409:
		return telegramErr(CodeTelegramConflict, "another program receives this bot's updates (a webhook or a running bot), so Mercury cannot list chats. Enter the chat id by hand")
	}
	if desc == "" {
		desc = "error " + strconv.Itoa(code)
	}
	return telegramErr(CodeTelegramError, "Telegram refused: %s", desc)
}

// getMe checks a token and returns the bot's @username.
func (s *Service) getMe(ctx context.Context, token string) (string, error) {
	var me struct {
		IsBot    bool   `json:"is_bot"`
		Username string `json:"username"`
	}
	if err := s.call(ctx, token, "getMe", struct{}{}, &me); err != nil {
		return "", err
	}
	if !me.IsBot || me.Username == "" {
		return "", telegramErr(CodeTelegramBadToken, "this token does not belong to a bot")
	}
	return "@" + me.Username, nil
}

func (s *Service) sendTelegram(ctx context.Context, m Message) error {
	if err := clean("telegram", &m); err != nil {
		return err
	}
	chat := strings.TrimSpace(m.TelegramChat)
	if !ValidChat(chat) {
		return telegramErr(CodeInvalid, "a chat id is a number like 123456789 or -1001234567890, or @channel")
	}
	token, err := s.botToken(ctx, m.OrbitID)
	if err != nil {
		return err
	}
	if token == "" {
		return telegramErr(CodeTelegramNotSet, "this orbit has no Telegram bot; connect one in the orbit's notification settings")
	}
	button := strings.HasPrefix(m.Link, "https://")
	body := map[string]any{
		"chat_id":                  chat,
		"text":                     telegramText(m, button),
		"disable_web_page_preview": true,
		"link_preview_options":     map[string]bool{"is_disabled": true},
	}
	if button {
		body["reply_markup"] = map[string]any{
			"inline_keyboard": [][]map[string]string{{{"text": m.Button, "url": m.Link}}},
		}
	}
	return s.call(ctx, token, "sendMessage", body, nil)
}

// telegramText lays out the message as plain text (no parse mode, so
// nothing needs escaping) within Telegram's 4096 characters. Only the body
// is shortened: the subject, the link and the footer always fit.
func telegramText(m Message, button bool) string {
	head := ""
	if m.Subject != "" {
		head = m.Subject + "\n\n"
	}
	tail := ""
	if m.Link != "" && !button {
		tail = m.Link + "\n\n"
	}
	tail += footer
	room := telegramMax - utf16Len(head) - utf16Len(tail) - 2
	text := m.Text
	if utf16Len(text) > room {
		text = cutUTF16(text, room-1) + "…"
	}
	if text != "" {
		text += "\n\n"
	}
	return head + text + tail
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// cutUTF16 keeps whole runes that fit in n UTF-16 units.
func cutUTF16(s string, n int) string {
	if n <= 0 {
		return ""
	}
	used := 0
	for i, r := range s {
		w := utf16.RuneLen(r)
		if used+w > n {
			return strings.TrimRight(s[:i], " \n")
		}
		used += w
	}
	return s
}

// Chat is someone who wrote to the bot, or a group or channel it is in.
type Chat struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Type     string `json:"type"` // private, group, supergroup, channel
	Username string `json:"username,omitempty"`
}

// RecentChats lists chats from the bot's pending updates, newest first. It
// calls getUpdates without an offset, so nothing is marked as read and
// later calls see the same updates (Telegram keeps them for 24 hours). It
// does not pass allowed_updates either: that setting would stick to the bot.
func (s *Service) RecentChats(ctx context.Context, orbitID string) ([]Chat, error) {
	token, err := s.botToken(ctx, orbitID)
	if err != nil {
		return nil, err
	}
	if token == "" {
		return nil, telegramErr(CodeTelegramNotSet, "this orbit has no Telegram bot")
	}
	type tgChat struct {
		ID        int64  `json:"id"`
		Type      string `json:"type"`
		Title     string `json:"title"`
		Username  string `json:"username"`
		FirstName string `json:"first_name"`
		LastName  string `json:"last_name"`
	}
	type withChat struct {
		Chat *tgChat `json:"chat"`
	}
	var updates []struct {
		Message       *withChat `json:"message"`
		EditedMessage *withChat `json:"edited_message"`
		ChannelPost   *withChat `json:"channel_post"`
		MyChatMember  *withChat `json:"my_chat_member"`
		Callback      *struct {
			Message *withChat `json:"message"`
		} `json:"callback_query"`
	}
	if err := s.call(ctx, token, "getUpdates", map[string]int{"limit": 50, "timeout": 0}, &updates); err != nil {
		return nil, err
	}
	out := []Chat{}
	seen := map[int64]bool{}
	for i := len(updates) - 1; i >= 0; i-- {
		u := updates[i]
		var c *tgChat
		for _, w := range []*withChat{u.Message, u.EditedMessage, u.ChannelPost, u.MyChatMember} {
			if w != nil && w.Chat != nil {
				c = w.Chat
				break
			}
		}
		if c == nil && u.Callback != nil && u.Callback.Message != nil {
			c = u.Callback.Message.Chat
		}
		if c == nil || seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		title := c.Title
		if title == "" {
			title = strings.TrimSpace(c.FirstName + " " + c.LastName)
		}
		if title == "" && c.Username != "" {
			title = "@" + c.Username
		}
		if !utf8.ValidString(title) {
			title = ""
		}
		out = append(out, Chat{ID: strconv.FormatInt(c.ID, 10), Title: cutRunes(title, 100), Type: c.Type, Username: c.Username})
	}
	return out, nil
}
