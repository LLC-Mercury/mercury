package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
)

type anthropic struct {
	base   string
	key    string
	client *http.Client
}

const anthropicVersion = "2023-06-01"

func (p *anthropic) headers() map[string]string {
	return map[string]string{"x-api-key": p.key, "anthropic-version": anthropicVersion}
}

func (p *anthropic) Models(ctx context.Context) ([]Model, error) {
	var out struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	if err := getJSON(ctx, p.client, p.base+"/models?limit=1000", p.headers(), &out); err != nil {
		return nil, err
	}
	models := make([]Model, 0, len(out.Data))
	for _, m := range out.Data {
		models = append(models, Model{ID: m.ID, Name: m.DisplayName})
	}
	return models, nil
}

func (p *anthropic) Stream(ctx context.Context, req Request, onDelta func(string) error) (Usage, error) {
	r, err := p.Chat(ctx, req, onDelta)
	return r.Usage, err
}

// anthropicMessages renders the conversation as content blocks. Tool results
// go back in a user turn; consecutive results share one turn, as the API requires.
func anthropicMessages(in []Message) []map[string]any {
	out := make([]map[string]any, 0, len(in))
	for _, m := range in {
		switch {
		case m.Role == "tool":
			block := map[string]any{"type": "tool_result", "tool_use_id": m.ToolCallID, "content": m.Content}
			if m.IsError {
				block["is_error"] = true
			}
			if n := len(out); n > 0 && out[n-1]["role"] == "user" {
				if blocks, ok := out[n-1]["content"].([]map[string]any); ok {
					out[n-1]["content"] = append(blocks, block)
					continue
				}
			}
			out = append(out, map[string]any{"role": "user", "content": []map[string]any{block}})
		case m.Role == "assistant" && len(m.ToolCalls) > 0:
			var blocks []map[string]any
			if m.Content != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
			}
			for _, c := range m.ToolCalls {
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": c.ID, "name": c.Name, "input": c.args()})
			}
			out = append(out, map[string]any{"role": "assistant", "content": blocks})
		case len(m.Images) > 0:
			var blocks []map[string]any
			for _, im := range m.Images {
				blocks = append(blocks, map[string]any{"type": "image",
					"source": map[string]string{"type": "base64", "media_type": im.MIME, "data": base64.StdEncoding.EncodeToString(im.Data)}})
			}
			blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
			out = append(out, map[string]any{"role": m.Role, "content": blocks})
		default:
			out = append(out, map[string]any{"role": m.Role, "content": m.Content})
		}
	}
	return out
}

func (p *anthropic) Chat(ctx context.Context, req Request, onDelta func(string) error) (Reply, error) {
	maxTokens := req.Params.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 4096 // required by the API
	}
	body := map[string]any{
		"model":      req.Model,
		"max_tokens": maxTokens,
		"messages":   anthropicMessages(req.Messages),
		"stream":     true,
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, len(req.Tools))
		for i, t := range req.Tools {
			tools[i] = map[string]any{"name": t.Name, "description": t.Description, "input_schema": t.schema()}
		}
		body["tools"] = tools
	}
	if req.System != "" {
		body["system"] = req.System
	}
	if req.Params.Temperature != nil {
		body["temperature"] = *req.Params.Temperature
	}
	if req.Params.TopP != nil {
		body["top_p"] = *req.Params.TopP
	}
	resp, err := postJSON(ctx, p.client, p.base+"/messages", body, p.headers())
	if err != nil {
		return Reply{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	var usage Usage
	var calls callBuilder
	blockCall := map[int]int{} // content block index -> call index
	err = readSSE(resp.Body, func(event, data string) (bool, error) {
		var ev struct {
			Type         string `json:"type"`
			Index        int    `json:"index"`
			ContentBlock struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"content_block"`
			Message struct {
				Usage struct {
					InputTokens  int `json:"input_tokens"`
					OutputTokens int `json:"output_tokens"`
				} `json:"usage"`
			} `json:"message"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
			Usage struct {
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return false, nil
		}
		switch ev.Type {
		case "message_start":
			usage.InputTokens = ev.Message.Usage.InputTokens
			usage.OutputTokens = ev.Message.Usage.OutputTokens
		case "content_block_start":
			if ev.ContentBlock.Type == "tool_use" {
				i := len(calls.calls)
				blockCall[ev.Index] = i
				c := calls.at(i)
				c.ID, c.Name = ev.ContentBlock.ID, ev.ContentBlock.Name
			}
		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text != "" {
					if err := onDelta(ev.Delta.Text); err != nil {
						return true, err
					}
				}
			case "input_json_delta":
				if i, ok := blockCall[ev.Index]; ok {
					calls.addArgs(i, ev.Delta.PartialJSON)
				}
			}
		case "message_delta":
			if ev.Usage.OutputTokens > 0 {
				usage.OutputTokens = ev.Usage.OutputTokens
			}
		case "message_stop":
			return true, nil
		case "error":
			return true, &ProviderError{Status: 502, Message: ev.Error.Message}
		}
		return false, nil
	})
	return Reply{Usage: usage, ToolCalls: calls.done()}, err
}
