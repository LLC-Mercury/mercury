// Package llm talks to model providers over plain HTTP. Three wire formats cover
// almost every provider: OpenAI-compatible (OpenAI, Ollama, DeepSeek, OpenRouter,
// vLLM, LM Studio, YandexGPT, GigaChat and the aggregators), Anthropic and Gemini.
//
// No provider SDKs: each adapter is a few hundred lines of net/http plus an SSE
// reader, which keeps the binary small and the memory per stream in kilobytes.
package llm

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"mercury/internal/egress"
)

// Kind identifies a wire format / provider family.
type Kind string

const (
	OpenAI           Kind = "openai"
	OpenAICompatible Kind = "openai_compatible"
	Anthropic        Kind = "anthropic"
	Gemini           Kind = "gemini"
	// Aggregators that resell many model families behind one OpenAI-compatible
	// API, paid in rubles without a foreign card.
	AnyModel Kind = "anymodel"
	Apilsin  Kind = "apilsin"
	// Russian clouds with their own sign-in schemes.
	YandexGPT Kind = "yandex"
	GigaChat  Kind = "gigachat"
)

// Capabilities a provider key can give. Only chat is used today; the rest are
// shown so people know what one key will cover as Mercury grows.
const (
	CapChat         = "chat"
	CapEmbeddings   = "embeddings"
	CapVision       = "vision"
	CapSpeechToText = "speech_to_text"
	CapTextToSpeech = "text_to_speech"
)

// OptionSpec is a non-secret setting a provider needs besides the key,
// such as the Yandex Cloud folder or the GigaChat access scope.
type OptionSpec struct {
	Key      string   `json:"key"`
	Required bool     `json:"required"`
	Choices  []string `json:"choices,omitempty"`
	Default  string   `json:"default,omitempty"`
}

// ProviderInfo describes a provider kind for the console.
type ProviderInfo struct {
	Kind           Kind         `json:"kind"`
	Name           string       `json:"name"`
	DefaultBaseURL string       `json:"default_base_url,omitempty"`
	NeedsBaseURL   bool         `json:"needs_base_url"`
	KeyOptional    bool         `json:"key_optional"`
	KeysURL        string       `json:"keys_url,omitempty"`
	Options        []OptionSpec `json:"options,omitempty"`
	Capabilities   []string     `json:"capabilities"`
	// EmbeddingModels suggests embedding models, the usual choice first.
	EmbeddingModels []string `json:"embedding_models,omitempty"`
	// Rerank is set when the provider's API has a /rerank endpoint;
	// RerankModels suggests models for it (see rerank.go).
	Rerank       bool     `json:"rerank,omitempty"`
	RerankModels []string `json:"rerank_models,omitempty"`
}

// Catalog lists the supported provider kinds.
var Catalog = []ProviderInfo{
	{Kind: Gemini, Name: "Google Gemini", DefaultBaseURL: "https://generativelanguage.googleapis.com/v1beta", KeysURL: "https://aistudio.google.com/apikey",
		Capabilities: []string{CapChat, CapEmbeddings, CapVision, CapSpeechToText}},
	{Kind: YandexGPT, Name: "YandexGPT", DefaultBaseURL: "https://ai.api.cloud.yandex.net/v1", KeysURL: "https://console.yandex.cloud/",
		Options:      []OptionSpec{{Key: "folder_id", Required: true}},
		Capabilities: []string{CapChat, CapEmbeddings}},
	{Kind: GigaChat, Name: "GigaChat", DefaultBaseURL: "https://api.giga.chat/v1", KeysURL: "https://developers.sber.ru/studio/",
		Options:      []OptionSpec{{Key: "scope", Required: true, Choices: []string{"GIGACHAT_API_PERS", "GIGACHAT_API_B2B", "GIGACHAT_API_CORP"}, Default: "GIGACHAT_API_PERS"}},
		Capabilities: []string{CapChat, CapEmbeddings}},
	{Kind: AnyModel, Name: "AnyModel", DefaultBaseURL: "https://anymodel.org/v1", KeysURL: "https://anymodel.org/app/login",
		Capabilities: []string{CapChat, CapVision}},
	{Kind: Apilsin, Name: "апильсин (apils.in)", DefaultBaseURL: "https://apils.in/v1", KeysURL: "https://apils.in/panel/",
		Capabilities: []string{CapChat, CapEmbeddings, CapVision}},
	{Kind: OpenAI, Name: "OpenAI", DefaultBaseURL: "https://api.openai.com/v1", KeysURL: "https://platform.openai.com/api-keys",
		Capabilities: []string{CapChat, CapEmbeddings, CapVision, CapSpeechToText, CapTextToSpeech}},
	{Kind: Anthropic, Name: "Anthropic", DefaultBaseURL: "https://api.anthropic.com/v1", KeysURL: "https://console.anthropic.com/settings/keys",
		Capabilities: []string{CapChat, CapVision}},
	{Kind: OpenAICompatible, Name: "OpenAI-compatible (Ollama, DeepSeek, OpenRouter…)", NeedsBaseURL: true, KeyOptional: true,
		Capabilities: []string{CapChat, CapEmbeddings}},
}

// Info returns catalog data for kind.
func Info(kind Kind) (ProviderInfo, bool) {
	for _, p := range Catalog {
		if p.Kind == kind {
			return p, true
		}
	}
	return ProviderInfo{}, false
}

// Image is a picture sent with a user turn to a model that can see.
// MIME is image/png, image/jpeg, image/webp or image/gif.
type Image struct {
	MIME string
	Data []byte
}

// Message is one chat turn. Role is "user", "assistant" or "tool".
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// Images ride with a user turn. They are never serialised: a stored or
	// logged conversation does not carry picture bytes.
	Images []Image `json:"-"`
	// ToolCalls are the tools an assistant turn asked for.
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// A tool turn carries one result: the call it answers, the tool's name
	// (Gemini matches results by name) and whether the tool failed.
	ToolCallID string `json:"tool_call_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	IsError    bool   `json:"is_error,omitempty"`
}

// Params are generation settings; nil means "provider default".
type Params struct {
	Temperature *float64 `json:"temperature,omitempty"`
	TopP        *float64 `json:"top_p,omitempty"`
	MaxTokens   int      `json:"max_tokens,omitempty"`
}

// Request is a chat completion request.
type Request struct {
	Model    string
	System   string
	Messages []Message
	Params   Params
	// Tools the model may call; the reply then may carry ToolCalls instead of an answer.
	Tools []Tool
}

// Usage is what the provider reports; it is the source of truth for billing.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// Model is one model offered by a provider.
type Model struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Price is set when the provider publishes its prices in the model list.
	Price *Price `json:"price,omitempty"`
}

// Price is a model's price in US dollars per million tokens.
type Price struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
}

// Provider is one configured provider account.
type Provider interface {
	// Models lists available chat models; it doubles as the key check.
	Models(ctx context.Context) ([]Model, error)
	// Stream generates a reply, calling onDelta for each text fragment as it arrives.
	Stream(ctx context.Context, req Request, onDelta func(string) error) (Usage, error)
	// Chat is Stream that also reports the tools the model asked for.
	Chat(ctx context.Context, req Request, onDelta func(string) error) (Reply, error)
}

// Config is what a stored credential provides.
type Config struct {
	Kind    Kind
	APIKey  string
	BaseURL string
	// Options holds the provider's extra settings (see ProviderInfo.Options).
	Options map[string]string
}

// New builds a provider. client must be the egress client.
func New(cfg Config, client *http.Client) (Provider, error) {
	info, ok := Info(cfg.Kind)
	if !ok {
		return nil, fmt.Errorf("unknown provider %q", cfg.Kind)
	}
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = info.DefaultBaseURL
	}
	if base == "" {
		return nil, errors.New("base URL is required")
	}
	switch cfg.Kind {
	case OpenAI, OpenAICompatible, AnyModel, Apilsin, YandexGPT, GigaChat:
		for _, o := range info.Options {
			if o.Required && strings.TrimSpace(cfg.Options[o.Key]) == "" {
				return nil, fmt.Errorf("option %s is required", o.Key)
			}
		}
		return &openAI{base: base, key: strings.TrimSpace(cfg.APIKey), client: client, kind: cfg.Kind, opts: cfg.Options}, nil
	case Anthropic:
		return &anthropic{base: base, key: cfg.APIKey, client: client}, nil
	case Gemini:
		return &gemini{base: base, key: cfg.APIKey, client: client}, nil
	}
	return nil, fmt.Errorf("unknown provider %q", cfg.Kind)
}

// ProviderError is an error reported by the provider (bad key, quota, unknown model).
type ProviderError struct {
	Status  int
	Message string
}

func (e *ProviderError) Error() string {
	return fmt.Sprintf("provider returned %d: %s", e.Status, e.Message)
}

// Unauthorized reports whether the key was rejected.
func (e *ProviderError) Unauthorized() bool { return e.Status == 401 || e.Status == 403 }

// readError turns a non-2xx response into a ProviderError with the provider's own message.
func readError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	msg := strings.TrimSpace(string(body))
	var parsed struct {
		Error   any    `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &parsed) == nil {
		switch e := parsed.Error.(type) {
		case string:
			msg = e
		case map[string]any:
			if m, ok := e["message"].(string); ok {
				msg = m
			}
		default:
			if parsed.Message != "" {
				msg = parsed.Message
			}
		}
	}
	msg = cutBytes(msg, 500)
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	return &ProviderError{Status: resp.StatusCode, Message: msg}
}

// cutBytes keeps at most n bytes of s without splitting a character, so a
// cut Russian message stays valid UTF-8.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

const userAgent = "Mercury"

// Waits between attempts when a provider is briefly overloaded or the network
// hiccups. Variables so tests can run without sleeping.
var (
	retryDelays   = []time.Duration{600 * time.Millisecond, 2 * time.Second}
	maxRetryAfter = 8 * time.Second
	// streamIdle is how long a stream may stay silent before we give up on it.
	streamIdle = 2 * time.Minute
)

// ErrStalled means the provider stopped sending data in the middle of an answer.
var ErrStalled = errors.New("the provider stopped sending data")

// send performs a request, retrying overload responses and connection failures
// before any data has arrived. Bad keys, missing funds and bad requests are not retried.
func send(ctx context.Context, client *http.Client, build func() (*http.Request, error)) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		req, err := build()
		if err != nil {
			return nil, err
		}
		if req.Header.Get("User-Agent") == "" {
			req.Header.Set("User-Agent", userAgent)
		}
		resp, err := client.Do(req)
		if err == nil && resp.StatusCode/100 == 2 {
			return resp, nil
		}
		var wait time.Duration
		if err == nil {
			perr := readError(resp)
			_ = resp.Body.Close()
			if !retryableStatus(resp.StatusCode) || attempt >= len(retryDelays) {
				return nil, perr
			}
			wait = retryAfter(resp.Header.Get("Retry-After"))
		} else if !transient(ctx, err) || attempt >= len(retryDelays) {
			return nil, err
		}
		wait = max(wait, retryDelays[attempt])
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

func retryableStatus(code int) bool {
	switch code {
	case 408, 429, 500, 502, 503, 504, 529:
		return true
	}
	return false
}

func retryAfter(h string) time.Duration {
	secs, err := strconv.Atoi(strings.TrimSpace(h))
	if err != nil || secs <= 0 {
		return 0
	}
	return min(time.Duration(secs)*time.Second, maxRetryAfter)
}

// transient reports network failures worth another try: not cancellations,
// not blocked addresses and not certificate problems, which will not fix themselves.
func transient(ctx context.Context, err error) bool {
	if ctx.Err() != nil || egress.IsBlocked(err) {
		return false
	}
	var cert *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	if errors.As(err, &cert) || errors.As(err, &unknown) {
		return false
	}
	var netErr net.Error
	return errors.As(err, &netErr) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

// idleBody closes a stream that has been silent for too long, so a provider
// that hangs mid-answer does not hold the request open forever.
type idleBody struct {
	io.ReadCloser
	idle    time.Duration
	timer   *time.Timer
	stalled atomic.Bool
}

func watchIdle(rc io.ReadCloser, idle time.Duration) *idleBody {
	b := &idleBody{ReadCloser: rc, idle: idle}
	b.timer = time.AfterFunc(idle, func() {
		b.stalled.Store(true)
		_ = rc.Close()
	})
	return b
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.stalled.Load() {
		return n, ErrStalled
	}
	b.timer.Reset(b.idle)
	return n, err
}

func (b *idleBody) Close() error {
	b.timer.Stop()
	return b.ReadCloser.Close()
}

func postJSON(ctx context.Context, client *http.Client, url string, body any, headers map[string]string) (*http.Response, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	resp, err := send(ctx, client, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	resp.Body = watchIdle(resp.Body, streamIdle)
	return resp, nil
}

func getJSON(ctx context.Context, client *http.Client, url string, headers map[string]string, out any) error {
	resp, err := send(ctx, client, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		return req, nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}

// IsLocal reports whether a provider address is on this machine or in the
// local network, so prompts sent there never leave it. Used by "local only" mode.
func IsLocal(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
	}
	if host == "localhost" || !strings.Contains(host, ".") { // a container name such as "ollama"
		return true
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".lan", ".home.arpa"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}
