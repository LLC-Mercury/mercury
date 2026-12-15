package studio

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"mercury/internal/identity"
	"mercury/internal/llm"
)

// CompareInput asks the assistant's draft setup to answer with another model.
// Nothing is saved as a conversation: the console keeps each column's history
// and sends it back, so several models can be compared side by side.
type CompareInput struct {
	CredentialID string
	Model        string
	Query        string
	Inputs       map[string]string
	History      []llm.Message
}

const maxCompareHistory = 40

// Compare runs one turn of the draft prompt and settings on the given model.
// Its cost counts toward the orbit's spend like any preview message.
func (s *Service) Compare(ctx context.Context, orbitID, actor, assistantID string, in CompareInput,
	onStart func(conversationID, messageID string) error, onDelta func(string) error) (*ChatResult, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	a, err := s.assistant(ctx, orbitID, assistantID)
	if err != nil {
		return nil, err
	}
	query, err := cleanText("query", in.Query, 1, 20000)
	if err != nil {
		return nil, err
	}
	if in.CredentialID == "" {
		return nil, validation("credential_id", "required", "required")
	}
	model, err := cleanText("model", in.Model, 1, 200)
	if err != nil {
		return nil, err
	}
	inputs := map[string]string{}
	for _, v := range a.Variables {
		val, err := cleanText(v, in.Inputs[v], 0, 2000)
		if err != nil {
			return nil, err
		}
		inputs[v] = val
	}
	hist, err := compareHistory(in.History, a.Config.HistoryTokens)
	if err != nil {
		return nil, err
	}
	if err := s.checkBudget(ctx, orbitID); err != nil {
		return nil, err
	}
	p, err := s.provider(ctx, orbitID, in.CredentialID)
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			return nil, validation("credential_id", "invalid", "no such provider in this orbit")
		}
		return nil, err
	}
	res := &ChatResult{}
	if err := onStart("", ""); err != nil {
		return nil, err
	}

	s.Active.Add(1)
	defer s.Active.Add(-1)
	extra, cites := s.knowledge(ctx, orbitID, a.Config.Knowledge, query, hist)
	res.Citations = cites
	system := render(a.Config.Prompt, inputs) + extra
	started := s.now()
	var answer strings.Builder
	usage, genErr := p.Stream(ctx, llm.Request{
		Model:    model,
		System:   system,
		Messages: append(hist, llm.Message{Role: "user", Content: query}),
		Params:   a.Config.Params,
	}, func(delta string) error {
		answer.WriteString(delta)
		return onDelta(delta)
	})
	res.LatencyMS = s.now().Sub(started).Milliseconds()
	res.Usage = fillUsage(usage, answer.String(), system, query, hist)
	res.Status, genErr = "done", classify(genErr)
	switch {
	case genErr == nil:
	case ctx.Err() != nil:
		res.Status, genErr = "stopped", nil
	default:
		res.Status = "error"
	}

	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	cost, priced := s.costOf(saveCtx, in.CredentialID, model, res.Usage)
	if priced {
		c := dollars(cost)
		res.Cost = &c
	}
	if res.Usage.OutputTokens > 0 || res.Usage.InputTokens > 0 {
		if err := s.db.Tx(saveCtx, func(tx *sql.Tx) error {
			return recordUsage(saveCtx, tx, orbitID, month(s.now()), a.ID, "console", res.Usage, cost, priced)
		}); err != nil {
			return res, err
		}
	}
	return res, genErr
}

// compareHistory checks the turns the console sends back and keeps the latest
// ones that fit the assistant's history budget.
func compareHistory(in []llm.Message, budget int) ([]llm.Message, error) {
	if len(in) > maxCompareHistory {
		in = in[len(in)-maxCompareHistory:]
	}
	for _, m := range in {
		if m.Role != "user" && m.Role != "assistant" {
			return nil, validation("history", "invalid", "role must be user or assistant")
		}
		if len(m.Content) > 80000 {
			return nil, validation("history", "too_long", "too long")
		}
	}
	used, start := 0, len(in)
	for start > 0 && budget > 0 {
		cost := estimateTokens(in[start-1].Content)
		if used+cost > budget {
			break
		}
		used += cost
		start--
	}
	out := in[start:]
	for len(out) > 0 && out[0].Role != "user" { // a turn starts with a question
		out = out[1:]
	}
	return append([]llm.Message(nil), out...), nil
}
