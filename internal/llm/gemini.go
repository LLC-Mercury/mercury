package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type gemini struct {
	base   string
	key    string
	client *http.Client
}

func (p *gemini) headers() map[string]string {
	return map[string]string{"x-goog-api-key": p.key}
}

func (p *gemini) Models(ctx context.Context) ([]Model, error) {
	var out struct {
		Models []struct {
			Name                       string   `json:"name"`
			DisplayName                string   `json:"displayName"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := getJSON(ctx, p.client, p.base+"/models?pageSize=1000", p.headers(), &out); err != nil {
		return nil, err
	}
	models := make([]Model, 0, len(out.Models))
	for _, m := range out.Models {
		if !slices.Contains(m.SupportedGenerationMethods, "generateContent") {
			continue
		}
		models = append(models, Model{ID: strings.TrimPrefix(m.Name, "models/"), Name: m.DisplayName})
	}
	return models, nil
}

type geminiPart struct {
	Text             string          `json:"text,omitempty"`
	Thought          bool            `json:"thought,omitempty"`
	FunctionCall     *geminiCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiResponse `json:"functionResponse,omitempty"`
	ThoughtSignature string          `json:"thoughtSignature,omitempty"`
	InlineData       *geminiInline   `json:"inline_data,omitempty"`
}

type geminiInline struct {
	MIMEType string `json:"mime_type"`
	Data     string `json:"data"`
}

type geminiCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type geminiResponse struct {
	ID       string         `json:"id,omitempty"`
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

func (p *gemini) Stream(ctx context.Context, req Request, onDelta func(string) error) (Usage, error) {
	r, err := p.Chat(ctx, req, onDelta)
	return r.Usage, err
}

// geminiContents renders the conversation. Function results go back in a
// user turn, all results of one step together; calls keep their signatures.
func geminiContents(in []Message) []geminiContent {
	out := make([]geminiContent, 0, len(in))
	for _, m := range in {
		switch m.Role {
		case "tool":
			key := "result"
			if m.IsError {
				key = "error"
			}
			part := geminiPart{FunctionResponse: &geminiResponse{Name: m.ToolName, Response: map[string]any{key: m.Content}}}
			if !strings.HasPrefix(m.ToolCallID, "call_") {
				part.FunctionResponse.ID = m.ToolCallID
			}
			if n := len(out); n > 0 && out[n-1].Role == "user" && out[n-1].Parts[0].FunctionResponse != nil {
				out[n-1].Parts = append(out[n-1].Parts, part)
				continue
			}
			out = append(out, geminiContent{Role: "user", Parts: []geminiPart{part}})
		case "assistant":
			var parts []geminiPart
			if m.Content != "" {
				parts = append(parts, geminiPart{Text: m.Content})
			}
			for _, c := range m.ToolCalls {
				call := &geminiCall{Name: c.Name, Args: c.args()}
				if !strings.HasPrefix(c.ID, "call_") {
					call.ID = c.ID
				}
				parts = append(parts, geminiPart{FunctionCall: call, ThoughtSignature: c.Signature})
			}
			if len(parts) == 0 {
				parts = []geminiPart{{Text: " "}}
			}
			out = append(out, geminiContent{Role: "model", Parts: parts})
		default:
			parts := []geminiPart{{Text: m.Content}}
			for _, im := range m.Images {
				parts = append(parts, geminiPart{InlineData: &geminiInline{MIMEType: im.MIME, Data: base64.StdEncoding.EncodeToString(im.Data)}})
			}
			out = append(out, geminiContent{Role: "user", Parts: parts})
		}
	}
	return out
}

func (p *gemini) Chat(ctx context.Context, req Request, onDelta func(string) error) (Reply, error) {
	body := map[string]any{"contents": geminiContents(req.Messages)}
	if len(req.Tools) > 0 {
		decls := make([]map[string]any, len(req.Tools))
		for i, t := range req.Tools {
			decls[i] = map[string]any{"name": t.Name, "description": t.Description, "parametersJsonSchema": t.schema()}
		}
		body["tools"] = []map[string]any{{"functionDeclarations": decls}}
	}
	if req.System != "" {
		body["systemInstruction"] = geminiContent{Parts: []geminiPart{{Text: req.System}}}
	}
	gen := map[string]any{}
	if req.Params.Temperature != nil {
		gen["temperature"] = *req.Params.Temperature
	}
	if req.Params.TopP != nil {
		gen["topP"] = *req.Params.TopP
	}
	if req.Params.MaxTokens > 0 {
		gen["maxOutputTokens"] = req.Params.MaxTokens
	}
	if len(gen) > 0 {
		body["generationConfig"] = gen
	}
	endpoint := p.base + "/models/" + url.PathEscape(req.Model) + ":streamGenerateContent?alt=sse"
	resp, err := postJSON(ctx, p.client, endpoint, body, p.headers())
	if err != nil {
		return Reply{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	var usage Usage
	var calls []ToolCall
	err = readSSE(resp.Body, func(_, data string) (bool, error) {
		var chunk struct {
			Candidates []struct {
				Content geminiContent `json:"content"`
			} `json:"candidates"`
			UsageMetadata *struct {
				PromptTokenCount     int `json:"promptTokenCount"`
				CandidatesTokenCount int `json:"candidatesTokenCount"`
				ThoughtsTokenCount   int `json:"thoughtsTokenCount"`
			} `json:"usageMetadata"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return false, nil
		}
		if chunk.Error != nil {
			return true, &ProviderError{Status: 502, Message: chunk.Error.Message}
		}
		if u := chunk.UsageMetadata; u != nil {
			// Thinking tokens are billed as output.
			usage = Usage{InputTokens: u.PromptTokenCount, OutputTokens: u.CandidatesTokenCount + u.ThoughtsTokenCount}
		}
		for _, c := range chunk.Candidates {
			for _, part := range c.Content.Parts {
				switch {
				case part.FunctionCall != nil:
					id := part.FunctionCall.ID
					if id == "" {
						id = "call_" + strconv.Itoa(len(calls))
					}
					args := part.FunctionCall.Args
					if len(args) == 0 {
						args = json.RawMessage("{}")
					}
					calls = append(calls, ToolCall{ID: id, Name: part.FunctionCall.Name, Arguments: args, Signature: part.ThoughtSignature})
				case part.Text != "" && !part.Thought:
					if err := onDelta(part.Text); err != nil {
						return true, err
					}
				}
			}
		}
		return false, nil
	})
	return Reply{Usage: usage, ToolCalls: calls}, err
}
