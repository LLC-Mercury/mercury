package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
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
	Text string `json:"text"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

func (p *gemini) Stream(ctx context.Context, req Request, onDelta func(string) error) (Usage, error) {
	contents := make([]geminiContent, 0, len(req.Messages))
	for _, m := range req.Messages {
		role := "user"
		if m.Role == "assistant" {
			role = "model"
		}
		contents = append(contents, geminiContent{Role: role, Parts: []geminiPart{{Text: m.Content}}})
	}
	body := map[string]any{"contents": contents}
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
		return Usage{}, err
	}
	defer resp.Body.Close()

	var usage Usage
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
				if part.Text != "" {
					if err := onDelta(part.Text); err != nil {
						return true, err
					}
				}
			}
		}
		return false, nil
	})
	return usage, err
}
