// Package notify sends short messages to people: email through the
// instance-wide SMTP server and Telegram through a bot each orbit connects.
// Flows use it to call a person in ("a run waits for you, open the form").
//
// The SMTP server comes from the environment (MERCURY_SMTP_*). A Telegram bot
// token is stored per orbit, sealed with the orbit data key, and is never
// returned by the API. Telegram calls go through the egress client.
package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/egress"
	"mercury/internal/identity"
	"mercury/internal/secrets"
	"mercury/internal/store"
)

// Message is one notification. Every channel that is filled in gets it.
type Message struct {
	OrbitID string
	// Email lists recipients (at most MaxRecipients).
	Email []string
	// TelegramChat is a chat id ("123456789", "-100…") or a public
	// channel's "@username".
	TelegramChat string
	Subject      string
	Text         string
	// Link, when set, must be an http or https URL. Telegram shows an https
	// link as a button and an http one in the text.
	Link string
	// Button labels the link; empty means "Открыть".
	Button string
	// Footer ends an email; empty means "— Mercury". Telegram does not use it.
	Footer string
}

// Result tells what happened per channel; nil means sent or not requested.
type Result struct {
	Email    error
	Telegram error
}

// Error is a channel failure with a stable code and a sentence for people.
type Error struct {
	Channel string // "email" or "telegram"
	Code    string // e.g. "telegram_chat_not_found"
	Message string
	// RetryAfter is set when Telegram asks to slow down.
	RetryAfter time.Duration
}

func (e *Error) Error() string { return e.Channel + ": " + e.Message }

// Codes of Error.
const (
	CodeInvalid             = "invalid"              // the message or a recipient is malformed
	CodeEmailNotConfigured  = "email_not_configured" // no MERCURY_SMTP_HOST
	CodeEmailAuth           = "email_auth"           // the SMTP server rejected the login
	CodeEmailRejected       = "email_rejected"       // the SMTP server refused the message or a recipient
	CodeEmailUnreachable    = "email_unreachable"    // cannot connect or TLS failed
	CodeTelegramNotSet      = "telegram_not_configured"
	CodeTelegramBadToken    = "telegram_bad_token"
	CodeTelegramChat        = "telegram_chat_not_found"
	CodeTelegramBlocked     = "telegram_blocked"
	CodeTelegramRateLimited = "telegram_rate_limited"
	CodeTelegramConflict    = "telegram_conflict" // a webhook or another poller owns updates
	CodeTelegramUnreachable = "telegram_unreachable"
	CodeTelegramError       = "telegram_error"
)

func emailErr(code, format string, a ...any) *Error {
	return &Error{Channel: "email", Code: code, Message: fmt.Sprintf(format, a...)}
}

func telegramErr(code, format string, a ...any) *Error {
	return &Error{Channel: "telegram", Code: code, Message: fmt.Sprintf(format, a...)}
}

// Roles tells the caller's role in an orbit.
type Roles interface {
	Role(ctx context.Context, orbitID, accountID string) (string, error)
}

var rank = map[string]int{identity.RoleViewer: 1, identity.RoleEditor: 2, identity.RoleAdmin: 3, identity.RoleOwner: 4}

// Options configure the service.
type Options struct {
	SMTP SMTP
	// Client makes Telegram calls; nil means a strict egress client.
	Client *http.Client
	// TelegramURL is the Bot API base; empty means https://api.telegram.org.
	TelegramURL string
	Log         *slog.Logger
	Now         func() time.Time
}

// Service sends notifications and keeps orbit channel settings.
type Service struct {
	db       *store.DB
	keys     *secrets.Keyring
	roles    Roles
	smtp     SMTP
	client   *http.Client
	telegram string
	log      *slog.Logger
	now      func() time.Time
}

// New builds the service.
func New(db *store.DB, keys *secrets.Keyring, roles Roles, opt Options) *Service {
	if opt.Client == nil {
		opt.Client = egress.NewClient(egress.Options{})
	}
	if opt.TelegramURL == "" {
		opt.TelegramURL = DefaultTelegramURL
	}
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	return &Service{db: db, keys: keys, roles: roles, smtp: opt.SMTP, client: opt.Client,
		telegram: strings.TrimRight(opt.TelegramURL, "/"), log: opt.Log, now: opt.Now}
}

// Require checks that actor has at least role min in the orbit.
func (s *Service) Require(ctx context.Context, orbitID, actor, min string) error {
	role, err := s.roles.Role(ctx, orbitID, actor)
	if err != nil {
		return err
	}
	if rank[role] < rank[min] {
		return identity.ErrForbidden
	}
	return nil
}

// Send delivers m on every channel it names, in parallel. It does not check
// roles: the caller (a flow run) already belongs to the orbit.
func (s *Service) Send(ctx context.Context, m Message) Result {
	var res Result
	var wg sync.WaitGroup
	if len(m.Email) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res.Email = s.sendEmail(ctx, m)
		}()
	}
	if strings.TrimSpace(m.TelegramChat) != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res.Telegram = s.sendTelegram(ctx, m)
		}()
	}
	wg.Wait()
	if res.Email != nil {
		s.log.Warn("notify: email not sent", "orbit", m.OrbitID, "err", res.Email)
	}
	if res.Telegram != nil {
		s.log.Warn("notify: telegram not sent", "orbit", m.OrbitID, "err", res.Telegram)
	}
	return res
}

// Channels is what an orbit can send through. It never holds secrets.
type Channels struct {
	Email    EmailStatus    `json:"email"`
	Telegram TelegramStatus `json:"telegram"`
}

// EmailStatus tells whether the server has SMTP set up.
type EmailStatus struct {
	Configured bool   `json:"configured"`
	From       string `json:"from,omitempty"`
}

// TelegramStatus tells whether the orbit has a bot.
type TelegramStatus struct {
	Configured bool   `json:"configured"`
	Bot        string `json:"bot,omitempty"`
}

// Channels returns the orbit's channel settings; viewers may read them.
func (s *Service) Channels(ctx context.Context, orbitID, actor string) (*Channels, error) {
	if err := s.Require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	out := &Channels{Email: EmailStatus{Configured: s.smtp.Configured()}}
	if out.Email.Configured {
		out.Email.From = s.smtp.From
	}
	var bot string
	var sealed []byte
	err := s.db.R.QueryRowContext(ctx, `SELECT telegram_bot_name, telegram_token_sealed FROM orbit_channels WHERE orbit_id = ?`, orbitID).Scan(&bot, &sealed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if len(sealed) > 0 {
		out.Telegram = TelegramStatus{Configured: true, Bot: bot}
	}
	return out, nil
}

// ConnectTelegram checks token with getMe and stores it for the orbit,
// replacing any earlier bot. It returns the bot's @username.
func (s *Service) ConnectTelegram(ctx context.Context, orbitID, actor, token string) (string, error) {
	if err := s.Require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return "", err
	}
	token = strings.TrimSpace(token)
	if !validToken(token) {
		return "", &identity.ValidationError{Field: "token", Reason: "invalid",
			Message: "a bot token looks like 123456789:AA… — copy it from @BotFather"}
	}
	bot, err := s.getMe(ctx, token)
	if err != nil {
		return "", err
	}
	dek, err := s.dek(ctx, orbitID)
	if err != nil {
		return "", err
	}
	sealed, err := s.keys.Encrypt(dek, []byte(token), tokenAD(orbitID))
	if err != nil {
		return "", err
	}
	ms := s.now().UnixMilli()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO orbit_channels(orbit_id, telegram_token_sealed, telegram_bot_name, updated_by, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(orbit_id) DO UPDATE SET telegram_token_sealed = excluded.telegram_token_sealed,
				telegram_bot_name = excluded.telegram_bot_name, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
			orbitID, sealed, bot, actor, ms); err != nil {
			return err
		}
		return audit(ctx, tx, orbitID, actor, "channels.telegram.connect", bot, ms)
	})
	if err != nil {
		return "", err
	}
	return bot, nil
}

// DisconnectTelegram forgets the orbit's bot.
func (s *Service) DisconnectTelegram(ctx context.Context, orbitID, actor string) error {
	if err := s.Require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return err
	}
	ms := s.now().UnixMilli()
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM orbit_channels WHERE orbit_id = ?`, orbitID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return identity.ErrNotFound
		}
		return audit(ctx, tx, orbitID, actor, "channels.telegram.disconnect", "", ms)
	})
}

// Chats lists chats that wrote to the orbit's bot recently (admins only).
func (s *Service) Chats(ctx context.Context, orbitID, actor string) ([]Chat, error) {
	if err := s.Require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	return s.RecentChats(ctx, orbitID)
}

// Test sends a test message to an address or a chat (admins only).
func (s *Service) Test(ctx context.Context, actor string, m Message) (Result, error) {
	if err := s.Require(ctx, m.OrbitID, actor, identity.RoleAdmin); err != nil {
		return Result{}, err
	}
	return s.Send(ctx, m), nil
}

func (s *Service) dek(ctx context.Context, orbitID string) ([]byte, error) {
	var dek []byte
	err := s.db.R.QueryRowContext(ctx, `SELECT wrapped_dek FROM secrets_keys WHERE orbit_id = ?`, orbitID).Scan(&dek)
	if err != nil {
		return nil, fmt.Errorf("orbit data key: %w", err)
	}
	return dek, nil
}

// tokenAD binds a sealed token to its orbit, so it cannot be copied to another.
func tokenAD(orbitID string) []byte { return []byte("orbit_channels:telegram:" + orbitID) }

// botToken opens the orbit's bot token; "" when there is no bot.
func (s *Service) botToken(ctx context.Context, orbitID string) (string, error) {
	var sealed []byte
	err := s.db.R.QueryRowContext(ctx, `SELECT telegram_token_sealed FROM orbit_channels WHERE orbit_id = ?`, orbitID).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && len(sealed) == 0) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	dek, err := s.dek(ctx, orbitID)
	if err != nil {
		return "", err
	}
	plain, err := s.keys.Decrypt(dek, sealed, tokenAD(orbitID))
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func audit(ctx context.Context, tx *sql.Tx, orbitID, actorID, action, target string, ms int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO audit_log(id, orbit_id, actor_id, action, target, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		uuid.Must(uuid.NewV7()).String(), orbitID, actorID, action, target, ms)
	return err
}

// Limits of message parts.
const (
	MaxRecipients   = 20
	maxSubjectRunes = 200
	maxEmailRunes   = 20000
	maxLinkBytes    = 2048
	telegramMax     = 4096 // UTF-16 code units, as Telegram counts them
	footer          = "— Mercury"
)

// clean checks the parts every channel shares and trims them.
func clean(channel string, m *Message) error {
	bad := func(format string, a ...any) error {
		return &Error{Channel: channel, Code: CodeInvalid, Message: fmt.Sprintf(format, a...)}
	}
	m.Subject = strings.TrimSpace(m.Subject)
	if strings.ContainsAny(m.Subject, "\r\n") {
		return bad("the subject must be one line")
	}
	if !utf8.ValidString(m.Subject) || !utf8.ValidString(m.Text) || !utf8.ValidString(m.Button) {
		return bad("the message is not valid UTF-8")
	}
	m.Subject = cutRunes(m.Subject, maxSubjectRunes)
	m.Text = strings.TrimSpace(strings.ReplaceAll(m.Text, "\r\n", "\n"))
	m.Button = strings.TrimSpace(m.Button)
	if strings.ContainsAny(m.Button, "\r\n") {
		return bad("the button label must be one line")
	}
	if m.Button == "" {
		m.Button = "Открыть"
	}
	m.Button = cutRunes(m.Button, 40)
	m.Footer = cutRunes(strings.TrimSpace(m.Footer), 100)
	if strings.ContainsAny(m.Footer, "\r\n") || !utf8.ValidString(m.Footer) {
		return bad("the footer must be one line of UTF-8")
	}
	m.Link = strings.TrimSpace(m.Link)
	if m.Link != "" {
		if len(m.Link) > maxLinkBytes || strings.ContainsAny(m.Link, "\r\n\t <>\"") ||
			(!strings.HasPrefix(m.Link, "https://") && !strings.HasPrefix(m.Link, "http://")) {
			return bad("the link must be an http or https address")
		}
	}
	if m.Subject == "" && m.Text == "" && m.Link == "" {
		return bad("the message is empty")
	}
	return nil
}

// cutRunes keeps at most n runes, ending with "…" when it cut.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimRightFunc(string(r[:n-1]), func(r rune) bool { return r == ' ' || r == '\n' }) + "…"
}
