package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

// Moderator classifies a text as acceptable or not. It speaks the OpenAI
// /moderations format, which OpenAI and many compatible servers offer.
type Moderator interface {
	// Moderate reports whether text was flagged and, when it was, which
	// categories flagged it (sorted, comma-joined).
	Moderate(ctx context.Context, model, text string) (flagged bool, reason string, err error)
}

// ErrNoModeration means the provider has no moderation endpoint.
var ErrNoModeration = errors.New("provider has no moderation endpoint")

// ModeratorOf returns p's moderator, or ErrNoModeration. Anthropic and Gemini
// have no /moderations endpoint.
func ModeratorOf(p Provider) (Moderator, error) {
	if o, ok := p.(*openAI); ok {
		switch o.kind {
		case OpenAI, OpenAICompatible, AnyModel, Apilsin:
			return o, nil
		}
		return nil, ErrNoModeration
	}
	if m, ok := p.(Moderator); ok {
		return m, nil
	}
	return nil, ErrNoModeration
}

// ModerationModels suggests moderation models per provider kind.
var ModerationModels = map[Kind][]string{
	OpenAI:           {"omni-moderation-latest", "text-moderation-latest"},
	OpenAICompatible: {"omni-moderation-latest"},
}

// CanModerate tells whether a provider kind may offer /moderations.
func CanModerate(k Kind) bool {
	switch k {
	case OpenAI, OpenAICompatible, AnyModel, Apilsin:
		return true
	}
	return false
}

func (p *openAI) Moderate(ctx context.Context, model, text string) (bool, string, error) {
	body := map[string]any{"input": text}
	if model != "" {
		body["model"] = model
	}
	b, err := json.Marshal(body)
	if err != nil {
		return false, "", err
	}
	var res struct {
		Results []struct {
			Flagged    bool            `json:"flagged"`
			Categories map[string]bool `json:"categories"`
		} `json:"results"`
	}
	err = p.call(ctx, func(h map[string]string) error {
		resp, err := send(ctx, p.client, func() (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base+"/moderations", bytes.NewReader(b))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json")
			for k, v := range h {
				req.Header.Set(k, v)
			}
			return req, nil
		})
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&res); err != nil {
			return fmt.Errorf("unreadable moderation response: %w", err)
		}
		return nil
	})
	if err != nil {
		return false, "", err
	}
	if len(res.Results) == 0 {
		return false, "", errors.New("the moderation response has no results")
	}
	r := res.Results[0]
	var cats []string
	for k, v := range r.Categories {
		if v {
			cats = append(cats, k)
		}
	}
	sort.Strings(cats)
	return r.Flagged, strings.Join(cats, ", "), nil
}
