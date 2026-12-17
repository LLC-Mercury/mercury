package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

type openAI struct {
	base   string
	key    string
	client *http.Client
	kind   Kind
	opts   map[string]string
}

// official: api.openai.com uses the developer role and max_completion_tokens;
// compatible servers and aggregators expect system and max_tokens.
func (p *openAI) official() bool { return p.kind == OpenAI }

// headers signs a request. fresh asks GigaChat for a new token even if the cached one looks valid.
func (p *openAI) headers(ctx context.Context, fresh bool) (map[string]string, error) {
	switch p.kind {
	case YandexGPT:
		return yandexHeaders(p.key, p.opts["folder_id"]), nil
	case GigaChat:
		tok, err := gigaToken(ctx, p.client, p.key, p.opts["scope"], fresh)
		if err != nil {
			return nil, err
		}
		return map[string]string{"Authorization": "Bearer " + tok}, nil
	}
	if p.key == "" {
		return nil, nil
	}
	return map[string]string{"Authorization": "Bearer " + p.key}, nil
}

// call runs fn with signed headers. A GigaChat token can be revoked before it
// expires; then it is renewed once and the call repeated.
func (p *openAI) call(ctx context.Context, fn func(h map[string]string) error) error {
	h, err := p.headers(ctx, false)
	if err != nil {
		return err
	}
	err = fn(h)
	var pe *ProviderError
	if p.kind == GigaChat && errors.As(err, &pe) && pe.Status == 401 {
		if h, err = p.headers(ctx, true); err != nil {
			return err
		}
		return fn(h)
	}
	return err
}

// model turns the name people pick into what the provider expects.
func (p *openAI) model(id string) string {
	if p.kind == YandexGPT && !strings.Contains(id, "://") {
		return "gpt://" + strings.TrimSpace(p.opts["folder_id"]) + "/" + id
	}
	return id
}

func (p *openAI) Models(ctx context.Context) ([]Model, error) {
	if p.kind == YandexGPT {
		return p.yandexModels(ctx)
	}
	// apils.in lists models without a key, so the list alone proves nothing:
	// the balance endpoint is what rejects a bad key.
	if p.kind == Apilsin {
		var balance map[string]any
		h, _ := p.headers(ctx, false)
		if err := getJSON(ctx, p.client, p.base+"/balance", h, &balance); err != nil {
			return nil, err
		}
	}
	var out struct {
		Data []struct {
			ID              string   `json:"id"`
			Name            string   `json:"name"`
			Type            string   `json:"type"` // GigaChat: chat, embedder, aicheck
			AliasOf         string   `json:"alias_of"`
			PricePerRequest *float64 `json:"price_per_request"`
			// apils.in: USD per million tokens.
			Currency   string   `json:"currency"`
			InputPerM  *float64 `json:"input_price_per_million_tokens"`
			OutputPerM *float64 `json:"output_price_per_million_tokens"`
			// OpenRouter and its clones: USD per token, as strings.
			Pricing *struct {
				Prompt     string `json:"prompt"`
				Completion string `json:"completion"`
			} `json:"pricing"`
		} `json:"data"`
	}
	if err := p.call(ctx, func(h map[string]string) error {
		return getJSON(ctx, p.client, p.base+"/models", h, &out)
	}); err != nil {
		return nil, err
	}
	models := make([]Model, 0, len(out.Data))
	for _, m := range out.Data {
		switch {
		case p.official() && !isOpenAIChatModel(m.ID):
			continue
		case m.AliasOf != "": // the same model under a second name
			continue
		case m.PricePerRequest != nil: // images, speech, video: billed per request, not chat
			continue
		case m.Type != "" && m.Type != "chat":
			continue
		case (p.kind == AnyModel || p.kind == Apilsin) && !isChatID(m.ID):
			continue
		}
		model := Model{ID: m.ID, Name: m.Name}
		switch {
		case m.InputPerM != nil && m.OutputPerM != nil && (m.Currency == "" || strings.EqualFold(m.Currency, "USD")):
			model.Price = &Price{Input: *m.InputPerM, Output: *m.OutputPerM}
		case m.Pricing != nil:
			in, err1 := strconv.ParseFloat(m.Pricing.Prompt, 64)
			out, err2 := strconv.ParseFloat(m.Pricing.Completion, 64)
			if err1 == nil && err2 == nil && in >= 0 && out >= 0 {
				model.Price = &Price{Input: in * 1e6, Output: out * 1e6}
			}
		}
		models = append(models, model)
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models, nil
}

// isChatID drops models whose names say they are not for chat.
func isChatID(id string) bool {
	id = strings.ToLower(id)
	for _, skip := range []string{"embedding", "whisper", "tts", "dall-e", "image", "moderation", "transcribe", "rerank", "veo", "sora"} {
		if strings.Contains(id, skip) {
			return false
		}
	}
	return true
}

// isOpenAIChatModel drops embeddings, audio, image and moderation models from OpenAI's list.
func isOpenAIChatModel(id string) bool {
	for _, skip := range []string{"embedding", "whisper", "tts", "dall-e", "image", "moderation", "audio", "realtime", "transcribe", "search"} {
		if strings.Contains(id, skip) {
			return false
		}
	}
	return strings.HasPrefix(id, "gpt") || strings.HasPrefix(id, "o") || strings.HasPrefix(id, "chatgpt")
}

func (p *openAI) Stream(ctx context.Context, req Request, onDelta func(string) error) (Usage, error) {
	r, err := p.Chat(ctx, req, onDelta)
	return r.Usage, err
}

// openAIMessages renders the conversation in the chat completions format.
func openAIMessages(system, systemRole string, in []Message) []map[string]any {
	msgs := make([]map[string]any, 0, len(in)+1)
	if system != "" {
		msgs = append(msgs, map[string]any{"role": systemRole, "content": system})
	}
	for _, m := range in {
		switch {
		case m.Role == "tool":
			msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": m.ToolCallID, "content": m.Content})
		case m.Role == "assistant" && len(m.ToolCalls) > 0:
			calls := make([]map[string]any, len(m.ToolCalls))
			for i, c := range m.ToolCalls {
				calls[i] = map[string]any{"id": c.ID, "type": "function",
					"function": map[string]string{"name": c.Name, "arguments": string(c.args())}}
			}
			msg := map[string]any{"role": "assistant", "content": nil, "tool_calls": calls}
			if m.Content != "" {
				msg["content"] = m.Content
			}
			msgs = append(msgs, msg)
		case len(m.Images) > 0:
			parts := []map[string]any{{"type": "text", "text": m.Content}}
			for _, im := range m.Images {
				parts = append(parts, map[string]any{"type": "image_url",
					"image_url": map[string]string{"url": "data:" + im.MIME + ";base64," + base64.StdEncoding.EncodeToString(im.Data)}})
			}
			msgs = append(msgs, map[string]any{"role": m.Role, "content": parts})
		default:
			msgs = append(msgs, map[string]any{"role": m.Role, "content": m.Content})
		}
	}
	return msgs
}

func (p *openAI) Chat(ctx context.Context, req Request, onDelta func(string) error) (Reply, error) {
	systemRole := "system"
	if p.official() {
		systemRole = "developer"
	}
	body := map[string]any{
		"model":    p.model(req.Model),
		"messages": openAIMessages(req.System, systemRole, req.Messages),
		"stream":   true,
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, len(req.Tools))
		for i, t := range req.Tools {
			tools[i] = map[string]any{"type": "function", "function": map[string]any{
				"name": t.Name, "description": t.Description, "parameters": t.schema()}}
		}
		body["tools"] = tools
	}
	// Ask for token counts in the stream. GigaChat rejects unknown fields, so it is not asked.
	if p.kind != GigaChat {
		body["stream_options"] = map[string]bool{"include_usage": true}
	}
	if t := req.Params.Temperature; t != nil {
		if p.kind == GigaChat && *t <= 0 {
			body["temperature"] = 0.01 // GigaChat requires temperature above zero
		} else {
			body["temperature"] = *t
		}
	}
	if req.Params.TopP != nil {
		body["top_p"] = *req.Params.TopP
	}
	if req.Params.MaxTokens > 0 {
		if p.official() {
			body["max_completion_tokens"] = req.Params.MaxTokens
		} else {
			body["max_tokens"] = req.Params.MaxTokens
		}
	}
	var resp *http.Response
	err := p.call(ctx, func(h map[string]string) error {
		var err error
		resp, err = postJSON(ctx, p.client, p.base+"/chat/completions", body, h) //nolint:bodyclose // the body is closed by the caller once p.call returns
		var pe *ProviderError
		// Some compatible servers refuse stream_options; ask again without it.
		if errors.As(err, &pe) && (pe.Status == 400 || pe.Status == 422) && strings.Contains(pe.Message, "stream_options") {
			delete(body, "stream_options")
			resp, err = postJSON(ctx, p.client, p.base+"/chat/completions", body, h) //nolint:bodyclose // the body is closed by the caller once p.call returns
		}
		return err
	})
	if err != nil {
		return Reply{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	var usage Usage
	var calls callBuilder
	err = readSSE(resp.Body, func(_, data string) (bool, error) {
		if data == "[DONE]" {
			return true, nil
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    *int   `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
			} `json:"usage"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return false, nil // tolerate unknown keep-alive payloads
		}
		if chunk.Error != nil {
			return true, &ProviderError{Status: 502, Message: chunk.Error.Message}
		}
		if chunk.Usage != nil {
			usage = Usage{InputTokens: chunk.Usage.PromptTokens, OutputTokens: chunk.Usage.CompletionTokens}
		}
		for _, c := range chunk.Choices {
			if c.Delta.Content != "" {
				if err := onDelta(c.Delta.Content); err != nil {
					return true, err
				}
			}
			for _, tc := range c.Delta.ToolCalls {
				// The index ties the pieces of one call together; servers
				// that omit it send each call whole, so a new ID starts a call.
				i := len(calls.calls) - 1
				switch {
				case tc.Index != nil:
					i = *tc.Index
				case tc.ID != "" || i < 0:
					i++
				}
				call := calls.at(i)
				if tc.ID != "" {
					call.ID = tc.ID
				}
				if tc.Function.Name != "" {
					call.Name = tc.Function.Name
				}
				calls.addArgs(i, tc.Function.Arguments)
			}
		}
		return false, nil
	})
	return Reply{Usage: usage, ToolCalls: calls.done()}, err
}
