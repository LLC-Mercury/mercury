package studio

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"mercury/internal/billing"
	"mercury/internal/identity"
	"mercury/internal/llm"
)

// ErrSpendLimit means the orbit has spent its monthly limit.
var ErrSpendLimit = errors.New("monthly spend limit reached")

// ModelPrice is the price of one model on one connected provider, in US
// dollars per million tokens. Source is "provider", "manual", or "" when the
// model is in use but has no price yet.
type ModelPrice struct {
	CredentialID string   `json:"credential_id"`
	Provider     string   `json:"provider"`
	Model        string   `json:"model"`
	Input        *float64 `json:"input"`
	Output       *float64 `json:"output"`
	Source       string   `json:"source"`
}

func month(t time.Time) string { return t.UTC().Format("2006-01") }

func micros(usd float64) int64 { return int64(math.Round(usd * 1e6)) }

func dollars(m int64) float64 { return float64(m) / 1e6 }

// rememberPrices stores prices the provider published, without touching
// prices someone entered by hand.
func (s *Service) rememberPrices(ctx context.Context, credID string, models []llm.Model) {
	now := s.now().UnixMilli()
	for _, m := range models {
		if m.Price == nil {
			continue
		}
		_, _ = s.db.W.ExecContext(ctx, `INSERT INTO model_prices(credential_id, model, input_per_m, output_per_m, source, updated_at)
			VALUES (?, ?, ?, ?, 'provider', ?)
			ON CONFLICT (credential_id, model) DO UPDATE SET input_per_m = excluded.input_per_m,
				output_per_m = excluded.output_per_m, updated_at = excluded.updated_at
			WHERE model_prices.source = 'provider'`, credID, m.ID, m.Price.Input, m.Price.Output, now)
	}
}

// costOf prices one answer; ok is false when the model has no price.
func (s *Service) costOf(ctx context.Context, credID, model string, u llm.Usage) (int64, bool) {
	var in, out float64
	err := s.db.R.QueryRowContext(ctx, `SELECT input_per_m, output_per_m FROM model_prices WHERE credential_id = ? AND model = ?`,
		credID, model).Scan(&in, &out)
	if err != nil {
		return 0, false
	}
	return int64(math.Round(float64(u.InputTokens)*in + float64(u.OutputTokens)*out)), true
}

// planLimitError is a plan's monthly cap being reached. It counts as a spend
// limit for callers that only know ErrSpendLimit, and carries the details for
// the API's plan_limit answer.
type planLimitError struct{ limit *billing.LimitError }

func (e planLimitError) Error() string   { return e.limit.Error() }
func (e planLimitError) Unwrap() []error { return []error{ErrSpendLimit, e.limit} }

// checkBudget refuses new answers once the month's spend reaches the orbit's
// own limit, or the plan's monthly caps on spend and on answers and runs.
// Answers already streaming finish, so the limit can be passed by their cost.
func (s *Service) checkBudget(ctx context.Context, orbitID string) error {
	if err := billing.CheckMonthly(ctx, s.db.R, orbitID, s.now()); err != nil {
		var le *billing.LimitError
		if errors.As(err, &le) {
			return planLimitError{le}
		}
		return err
	}
	var limit, spent int64
	err := s.db.R.QueryRowContext(ctx, `SELECT b.monthly_limit_micros,
		COALESCE((SELECT SUM(cost_micros) FROM orbit_usage WHERE orbit_id = b.orbit_id AND month = ?), 0)
		FROM orbit_budgets b WHERE b.orbit_id = ?`, month(s.now()), orbitID).Scan(&limit, &spent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if limit > 0 && spent >= limit {
		return ErrSpendLimit
	}
	return nil
}

// recordUsage adds one answer to the month's totals.
func recordUsage(ctx context.Context, tx *sql.Tx, orbitID, mon, assistantID, source string, u llm.Usage, cost int64, priced bool) error {
	unpriced := 0
	if !priced {
		unpriced = 1
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO orbit_usage(orbit_id, month, assistant_id, source, messages, unpriced, tokens_in, tokens_out, cost_micros)
		VALUES (?, ?, ?, ?, 1, ?, ?, ?, ?)
		ON CONFLICT (orbit_id, month, assistant_id, source) DO UPDATE SET
			messages = orbit_usage.messages + 1, unpriced = orbit_usage.unpriced + excluded.unpriced,
			tokens_in = orbit_usage.tokens_in + excluded.tokens_in, tokens_out = orbit_usage.tokens_out + excluded.tokens_out,
			cost_micros = orbit_usage.cost_micros + excluded.cost_micros`,
		orbitID, mon, assistantID, source, unpriced, u.InputTokens, u.OutputTokens, cost)
	return err
}

// ListPrices returns prices for every model the orbit's assistants, pages and flows use, plus
// any price entered by hand.
func (s *Service) ListPrices(ctx context.Context, orbitID, actor string) ([]ModelPrice, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `
		WITH used AS (
			SELECT json_extract(config_json, '$.credential_id') AS cred, json_extract(config_json, '$.model') AS model
				FROM assistants WHERE orbit_id = ?1
			UNION
			SELECT json_extract(v.config_json, '$.credential_id'), json_extract(v.config_json, '$.model')
				FROM assistant_versions v JOIN assistants a ON a.id = v.assistant_id AND a.live_version_id = v.id
				WHERE a.orbit_id = ?1
			UNION
			SELECT json_extract(settings_json, '$.voice.tts.credential_id'), json_extract(settings_json, '$.voice.tts.model')
				FROM sites WHERE orbit_id = ?1
			UNION
			SELECT json_extract(settings_json, '$.voice.stt.credential_id'), json_extract(settings_json, '$.voice.stt.model')
				FROM sites WHERE orbit_id = ?1
			UNION
			-- Flows: every object with a provider and a model, however deep in the graph
			-- (nodes, loop bodies, embedding and rerank settings), in the draft and the live version.
			SELECT json_extract(t.value, '$.credential_id'), json_extract(t.value, '$.model')
				FROM flows f, json_tree(f.graph_json) t
				WHERE f.orbit_id = ?1 AND t.type = 'object'
				AND json_type(t.value, '$.credential_id') = 'text' AND json_type(t.value, '$.model') = 'text'
			UNION
			SELECT json_extract(t.value, '$.credential_id'), json_extract(t.value, '$.model')
				FROM flows f JOIN flow_versions v ON v.id = f.live_version_id, json_tree(v.graph_json) t
				WHERE f.orbit_id = ?1 AND t.type = 'object'
				AND json_type(t.value, '$.credential_id') = 'text' AND json_type(t.value, '$.model') = 'text'
			UNION
			SELECT p.credential_id, p.model FROM model_prices p
				JOIN provider_credentials c ON c.id = p.credential_id
				WHERE c.orbit_id = ?1 AND p.source = 'manual'
		)
		SELECT c.id, c.name, u.model, p.input_per_m, p.output_per_m, COALESCE(p.source, '')
		FROM used u JOIN provider_credentials c ON c.id = u.cred AND c.orbit_id = ?1
		LEFT JOIN model_prices p ON p.credential_id = u.cred AND p.model = u.model
		WHERE u.model <> ''
		ORDER BY c.name, u.model`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ModelPrice{}
	for rows.Next() {
		var p ModelPrice
		var in, outp sql.NullFloat64
		if err := rows.Scan(&p.CredentialID, &p.Provider, &p.Model, &in, &outp, &p.Source); err != nil {
			return nil, err
		}
		if in.Valid {
			p.Input, p.Output = &in.Float64, &outp.Float64
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetPrice enters a price by hand. With nil prices it removes the hand-entered
// price; the provider's own price comes back with the next model list.
func (s *Service) SetPrice(ctx context.Context, orbitID, actor, credID, model string, input, output *float64) error {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return err
	}
	if _, err := s.credential(ctx, orbitID, credID); err != nil {
		return err
	}
	model, err := cleanText("model", model, 1, 200)
	if err != nil {
		return err
	}
	if input == nil || output == nil {
		_, err := s.db.W.ExecContext(ctx, `DELETE FROM model_prices WHERE credential_id = ? AND model = ? AND source = 'manual'`, credID, model)
		s.models.Delete(credID)
		return err
	}
	for field, v := range map[string]float64{"input": *input, "output": *output} {
		if v < 0 || v > 10000 || math.IsNaN(v) {
			return validation(field, "invalid", "price must be between 0 and 10000 dollars per million tokens")
		}
	}
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO model_prices(credential_id, model, input_per_m, output_per_m, source, updated_at)
		VALUES (?, ?, ?, ?, 'manual', ?)
		ON CONFLICT (credential_id, model) DO UPDATE SET input_per_m = excluded.input_per_m,
			output_per_m = excluded.output_per_m, source = 'manual', updated_at = excluded.updated_at`,
		credID, model, *input, *output, s.now().UnixMilli())
	return err
}

// Usage is an orbit's spend for one month.
type Usage struct {
	Month    string          `json:"month"`
	Limit    *float64        `json:"limit"`
	Total    UsageLine       `json:"total"`
	ByApp    []AssistantLine `json:"by_assistant"`
	Currency string          `json:"currency"`
}

// UsageLine is a sum of answers.
type UsageLine struct {
	Messages  int     `json:"messages"`
	Unpriced  int     `json:"unpriced"`
	TokensIn  int64   `json:"tokens_in"`
	TokensOut int64   `json:"tokens_out"`
	Cost      float64 `json:"cost"`
}

// AssistantLine is one assistant's share, split by where people talked to it.
type AssistantLine struct {
	AssistantID string               `json:"assistant_id"`
	Name        string               `json:"name"` // empty when the assistant was deleted
	Total       UsageLine            `json:"total"`
	BySource    map[string]UsageLine `json:"by_source"`
}

// GetUsage reports spend for a month ("2026-12"); empty means the current one.
func (s *Service) GetUsage(ctx context.Context, orbitID, actor, mon string) (*Usage, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if mon == "" {
		mon = month(s.now())
	} else if _, err := time.Parse("2006-01", mon); err != nil {
		return nil, validation("month", "invalid", "use YYYY-MM")
	}
	u := &Usage{Month: mon, ByApp: []AssistantLine{}, Currency: "USD"}
	var limit int64
	err := s.db.R.QueryRowContext(ctx, `SELECT monthly_limit_micros FROM orbit_budgets WHERE orbit_id = ?`, orbitID).Scan(&limit)
	if err == nil && limit > 0 {
		l := dollars(limit)
		u.Limit = &l
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT u.assistant_id, COALESCE(a.name, l.name, f.name, ''), u.source, u.messages, u.unpriced, u.tokens_in, u.tokens_out, u.cost_micros
		FROM orbit_usage u LEFT JOIN assistants a ON a.id = u.assistant_id LEFT JOIN libraries l ON l.id = u.assistant_id
		LEFT JOIN flows f ON f.id = u.assistant_id
		WHERE u.orbit_id = ? AND u.month = ? ORDER BY u.cost_micros DESC`, orbitID, mon)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	index := map[string]int{}
	for rows.Next() {
		var id, name, source string
		var l UsageLine
		var cost int64
		if err := rows.Scan(&id, &name, &source, &l.Messages, &l.Unpriced, &l.TokensIn, &l.TokensOut, &cost); err != nil {
			return nil, err
		}
		l.Cost = dollars(cost)
		i, ok := index[id]
		if !ok {
			i = len(u.ByApp)
			index[id] = i
			u.ByApp = append(u.ByApp, AssistantLine{AssistantID: id, Name: name, BySource: map[string]UsageLine{}})
		}
		u.ByApp[i].BySource[source] = l
		u.ByApp[i].Total = u.ByApp[i].Total.add(l)
		u.Total = u.Total.add(l)
	}
	return u, rows.Err()
}

func (a UsageLine) add(b UsageLine) UsageLine {
	return UsageLine{a.Messages + b.Messages, a.Unpriced + b.Unpriced, a.TokensIn + b.TokensIn, a.TokensOut + b.TokensOut,
		dollars(micros(a.Cost) + micros(b.Cost))}
}

// SetBudget sets the orbit's monthly spend limit in US dollars; 0 removes it.
func (s *Service) SetBudget(ctx context.Context, orbitID, actor string, limit float64) error {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return err
	}
	if limit < 0 || limit > 1e7 || math.IsNaN(limit) {
		return validation("limit", "invalid", "limit must be between 0 and 10 000 000 dollars")
	}
	if limit == 0 {
		_, err := s.db.W.ExecContext(ctx, `DELETE FROM orbit_budgets WHERE orbit_id = ?`, orbitID)
		return err
	}
	_, err := s.db.W.ExecContext(ctx, `INSERT INTO orbit_budgets(orbit_id, monthly_limit_micros, updated_by, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (orbit_id) DO UPDATE SET monthly_limit_micros = excluded.monthly_limit_micros,
			updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		orbitID, micros(limit), actor, s.now().UnixMilli())
	return err
}
