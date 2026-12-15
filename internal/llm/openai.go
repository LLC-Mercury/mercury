package llm

import (
	"context"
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
}

// official: api.openai.com uses the developer role and max_completion_tokens;
// compatible servers and aggregators expect system and max_tokens.
func (p *openAI) official() bool { return p.kind == OpenAI }

func (p *openAI) headers() map[string]string {
	if p.key == "" {
		return nil
	}
	return map[string]string{"Authorization": "Bearer " + p.key}
}

func (p *openAI) Models(ctx context.Context) ([]Model, error) {
	// apils.in lists models without a key, so the list alone proves nothing:
	// the balance endpoint is what rejects a bad key.
	if p.kind == Apilsin {
		var balance map[string]any
		if err := getJSON(ctx, p.client, p.base+"/balance", p.headers(), &balance); err != nil {
			return nil, err
		}
	}
	var out struct {
		Data []struct {
			ID              string   `json:"id"`
			Name            string   `json:"name"`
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
	if err := getJSON(ctx, p.client, p.base+"/models", p.headers(), &out); err != nil {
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
	msgs := make([]map[string]string, 0, len(req.Messages)+1)
	if req.System != "" {
		role := "system"
		if p.official() {
			role = "developer"
		}
		msgs = append(msgs, map[string]string{"role": role, "content": req.System})
	}
	for _, m := range req.Messages {
		msgs = append(msgs, map[string]string{"role": m.Role, "content": m.Content})
	}
	body := map[string]any{
		"model":          req.Model,
		"messages":       msgs,
		"stream":         true,
		"stream_options": map[string]bool{"include_usage": true},
	}
	if req.Params.Temperature != nil {
		body["temperature"] = *req.Params.Temperature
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
	resp, err := postJSON(ctx, p.client, p.base+"/chat/completions", body, p.headers())
	if err != nil {
		return Usage{}, err
	}
	defer resp.Body.Close()

	var usage Usage
	err = readSSE(resp.Body, func(_, data string) (bool, error) {
		if data == "[DONE]" {
			return true, nil
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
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
		}
		return false, nil
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		return usage, err
	}
	return usage, err
}
