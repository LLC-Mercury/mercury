// Package llm talks to model providers over plain HTTP. Three wire formats cover
// almost every provider: OpenAI-compatible (OpenAI, Ollama, DeepSeek, OpenRouter,
// vLLM, LM Studio, many hosted Russian models), Anthropic and Gemini.
//
// No provider SDKs: each adapter is a few hundred lines of net/http plus an SSE
// reader, which keeps the binary small and the memory per stream in kilobytes.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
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
)

// ProviderInfo describes a provider kind for the console.
type ProviderInfo struct {
	Kind           Kind   `json:"kind"`
	Name           string `json:"name"`
	DefaultBaseURL string `json:"default_base_url,omitempty"`
	NeedsBaseURL   bool   `json:"needs_base_url"`
	KeyOptional    bool   `json:"key_optional"`
	KeysURL        string `json:"keys_url,omitempty"`
}

// Catalog lists the supported provider kinds.
var Catalog = []ProviderInfo{
	{Kind: Gemini, Name: "Google Gemini", DefaultBaseURL: "https://generativelanguage.googleapis.com/v1beta", KeysURL: "https://aistudio.google.com/apikey"},
	{Kind: AnyModel, Name: "AnyModel", DefaultBaseURL: "https://anymodel.org/v1", KeysURL: "https://anymodel.org/app/login"},
	{Kind: Apilsin, Name: "апильсин (apils.in)", DefaultBaseURL: "https://apils.in/v1", KeysURL: "https://apils.in/panel/"},
	{Kind: OpenAI, Name: "OpenAI", DefaultBaseURL: "https://api.openai.com/v1", KeysURL: "https://platform.openai.com/api-keys"},
	{Kind: Anthropic, Name: "Anthropic", DefaultBaseURL: "https://api.anthropic.com/v1", KeysURL: "https://console.anthropic.com/settings/keys"},
	{Kind: OpenAICompatible, Name: "OpenAI-compatible (Ollama, DeepSeek, OpenRouter…)", NeedsBaseURL: true, KeyOptional: true},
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

// Message is one chat turn. Role is "user" or "assistant".
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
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
}

// Config is what a stored credential provides.
type Config struct {
	Kind    Kind
	APIKey  string
	BaseURL string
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
	case OpenAI, OpenAICompatible, AnyModel, Apilsin:
		return &openAI{base: base, key: cfg.APIKey, client: client, kind: cfg.Kind}, nil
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
		Error any `json:"error"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.Error != nil {
		switch e := parsed.Error.(type) {
		case string:
			msg = e
		case map[string]any:
			if m, ok := e["message"].(string); ok {
				msg = m
			}
		}
	}
	if len(msg) > 500 {
		msg = msg[:500]
	}
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	return &ProviderError{Status: resp.StatusCode, Message: msg}
}

func postJSON(ctx context.Context, client *http.Client, url string, body any, headers map[string]string) (*http.Response, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(string(b)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, readError(resp)
	}
	return resp, nil
}

func getJSON(ctx context.Context, client *http.Client, url string, headers map[string]string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return readError(resp)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}
