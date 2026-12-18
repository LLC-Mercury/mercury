package studio

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"mercury/internal/identity"
	"mercury/internal/llm"
	"mercury/internal/moderation"
	"mercury/internal/varspec"
)

const primaryReplyWait = 6 * time.Second

var errPrimaryReplyTimeout = errors.New("primary model did not start replying in time")

// streamWithReplyWait limits the wait for the first text, while allowing the
// provider to finish a reply it has already started.
func streamWithReplyWait(ctx context.Context, p llm.Provider, req llm.Request, wait time.Duration, onDelta func(string) error) (llm.Usage, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var first sync.Once
	timer := time.AfterFunc(wait, func() { first.Do(func() { cancel(errPrimaryReplyTimeout) }) })
	stopWaiting := func() { first.Do(func() { timer.Stop() }) }
	defer stopWaiting()

	var leading strings.Builder
	var started bool
	usage, err := p.Stream(ctx, req, func(delta string) error {
		if !started && strings.TrimSpace(delta) == "" {
			leading.WriteString(delta)
			return ctx.Err()
		}
		stopWaiting()
		if err := ctx.Err(); err != nil {
			return err
		}
		if !started {
			delta = leading.String() + delta
			started = true
		}
		return onDelta(delta)
	})
	if !started {
		stopWaiting()
		if cause := context.Cause(ctx); cause != nil {
			return usage, cause
		}
		if err == nil {
			err = errors.New("provider returned no reply text")
		}
	}
	return usage, err
}

// Conversation is one chat thread with an assistant.
type Conversation struct {
	ID        string            `json:"id"`
	Title     string            `json:"title"`
	Inputs    map[string]string `json:"inputs"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
}

// Message is a question with its answer.
type Message struct {
	ID        string `json:"id"`
	Query     string `json:"query"`
	Answer    string `json:"answer"`
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
	Model     string `json:"model"`
	TokensIn  int    `json:"tokens_in"`
	TokensOut int    `json:"tokens_out"`
	LatencyMS int64  `json:"latency_ms"`
	// Cost in US dollars; nil when the model had no price.
	Cost      *float64   `json:"cost"`
	Citations []Citation `json:"citations,omitempty"`
	// Steps are what an agent did before answering.
	Steps []Step `json:"steps,omitempty"`
	// Annotated is set when a ready answer was given instead of the model's.
	Annotated bool `json:"annotated,omitempty"`
	// Rating is the end user's like (1) or dislike (-1), if any.
	Rating    int       `json:"rating,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ChatInput is one turn sent by a person.
type ChatInput struct {
	ConversationID string
	Query          string
	Inputs         map[string]string
	// VariationOf is the message whose answer a text generator is asked to
	// write another version of ("more like this").
	VariationOf string
	// OnStep receives an agent's steps as they happen: a thought (the text
	// streamed since the last step was not the answer), or a tool call,
	// first as running and again, with the same ID, when it finishes.
	OnStep func(Step) error
}

// ChatResult describes the finished turn.
type ChatResult struct {
	ConversationID string    `json:"conversation_id"`
	MessageID      string    `json:"message_id"`
	Status         string    `json:"status"`
	Answer         string    `json:"answer,omitempty"`
	Usage          llm.Usage `json:"usage"`
	Cost           *float64  `json:"cost"`
	LatencyMS      int64     `json:"latency_ms"`
	// Model is the model that answered; Fallback is set when it was the fallback one.
	Model    string `json:"model,omitempty"`
	Fallback bool   `json:"fallback,omitempty"`
	// Citations are the library passages the answer was given with.
	Citations []Citation `json:"citations,omitempty"`
	Steps     []Step     `json:"steps,omitempty"`
	Annotated bool       `json:"annotated,omitempty"`
	// Moderated is "input" when the question was refused and "output" when the
	// answer was replaced by the app's preset reply (see package moderation).
	Moderated string `json:"moderated,omitempty"`
}

// owner says whose conversations these are: a console account, or an end user
// of a published assistant ("v:<visitor>" on the public link, "api:<user>" via the API).
type owner struct {
	accountID string
	endUser   string
	source    string // console | web | api
}

func (o owner) filter() (string, string) {
	if o.accountID != "" {
		return "account_id = ?", o.accountID
	}
	return "end_user = ?", o.endUser
}

// runtime is what a turn needs to know about the assistant.
type runtime struct {
	orbitID     string
	assistantID string
	config      Config
	specs       []varspec.Spec
	// skills and files are what an agent carries into the turn (see loadExtras).
	skills []*Skill
	files  []fileText
}

// ListConversations returns the actor's own console conversations with an assistant.
func (s *Service) ListConversations(ctx context.Context, orbitID, actor, assistantID string) ([]Conversation, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.assistant(ctx, orbitID, assistantID); err != nil {
		return nil, err
	}
	return s.listConversations(ctx, assistantID, owner{accountID: actor})
}

func (s *Service) listConversations(ctx context.Context, assistantID string, o owner) ([]Conversation, error) {
	cond, arg := o.filter()
	//nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, title, inputs_json, created_at, updated_at FROM conversations
		WHERE assistant_id = ? AND `+cond+` ORDER BY updated_at DESC LIMIT 100`, assistantID, arg)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Conversation{}
	for rows.Next() {
		var c Conversation
		var inputs string
		var created, updated int64
		if err := rows.Scan(&c.ID, &c.Title, &inputs, &created, &updated); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(inputs), &c.Inputs)
		c.CreatedAt, c.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
		out = append(out, c)
	}
	return out, rows.Err()
}

// conversation loads a conversation of o under the given assistant.
func (s *Service) conversation(ctx context.Context, assistantID string, o owner, id string) (*Conversation, error) {
	var c Conversation
	var inputs string
	var created, updated int64
	cond, arg := o.filter()
	err := s.db.R.QueryRowContext(ctx, `SELECT id, title, inputs_json, created_at, updated_at FROM conversations
		WHERE id = ? AND assistant_id = ? AND `+cond, id, assistantID, arg).
		Scan(&c.ID, &c.Title, &inputs, &created, &updated)
	if err != nil {
		return nil, notFound(err)
	}
	_ = json.Unmarshal([]byte(inputs), &c.Inputs)
	c.CreatedAt, c.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return &c, nil
}

// Messages returns one of the actor's console conversations, oldest first.
func (s *Service) Messages(ctx context.Context, orbitID, actor, assistantID, convID string) ([]Message, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.assistant(ctx, orbitID, assistantID); err != nil {
		return nil, err
	}
	return s.messages(ctx, assistantID, owner{accountID: actor}, convID)
}

func (s *Service) messages(ctx context.Context, assistantID string, o owner, convID string) ([]Message, error) {
	if _, err := s.conversation(ctx, assistantID, o, convID); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT m.id, m.query, m.answer, m.status, m.error, m.model, m.tokens_in, m.tokens_out, m.latency_ms, m.cost_micros,
		m.citations_json, m.steps_json, m.annotation_id IS NOT NULL, COALESCE(f.rating, 0), m.created_at
		FROM messages m LEFT JOIN feedback f ON f.target_id = m.id WHERE m.conversation_id = ? ORDER BY m.created_at LIMIT 1000`, convID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Message{}
	for rows.Next() {
		var m Message
		var created int64
		var cost sql.NullInt64
		var cites, steps string
		if err := rows.Scan(&m.ID, &m.Query, &m.Answer, &m.Status, &m.Error, &m.Model, &m.TokensIn, &m.TokensOut, &m.LatencyMS, &cost, &cites, &steps, &m.Annotated, &m.Rating, &created); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(cites), &m.Citations)
		_ = json.Unmarshal([]byte(steps), &m.Steps)
		if cost.Valid {
			c := dollars(cost.Int64)
			m.Cost = &c
		}
		m.CreatedAt = time.UnixMilli(created)
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteConversation removes one of the actor's console conversations.
func (s *Service) DeleteConversation(ctx context.Context, orbitID, actor, assistantID, convID string) error {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return err
	}
	if _, err := s.assistant(ctx, orbitID, assistantID); err != nil {
		return err
	}
	return s.deleteConversation(ctx, assistantID, owner{accountID: actor}, convID)
}

func (s *Service) deleteConversation(ctx context.Context, assistantID string, o owner, convID string) error {
	cond, arg := o.filter()
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM conversations WHERE id = ? AND assistant_id = ? AND `+cond, convID, assistantID, arg) //nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	return nil
}

// estimateTokens is a cheap upper-ish bound that works for Latin and Cyrillic text.
func estimateTokens(s string) int { return utf8.RuneCountInString(s)/3 + 4 }

// fillUsage estimates token counts the provider did not report: some providers
// never send them in a stream, and a stopped answer ends before they arrive.
// The provider still bills for it, so spend and limits must count it.
func fillUsage(u llm.Usage, answer, system, query string, hist []llm.Message) llm.Usage {
	if u.OutputTokens == 0 && answer != "" {
		u.OutputTokens = estimateTokens(answer)
	}
	if u.InputTokens == 0 && u.OutputTokens > 0 {
		u.InputTokens = estimateInput(system, query, hist)
	}
	return u
}

// estimateInput is the estimated size of a request: the prompt, the question
// and earlier turns with the tool calls they made.
func estimateInput(system, query string, hist []llm.Message) int {
	n := estimateTokens(system) + estimateTokens(query)
	for _, m := range hist {
		n += estimateTokens(m.Content)
		for _, c := range m.ToolCalls {
			n += estimateTokens(c.Name + string(c.Arguments))
		}
	}
	return n
}

// history returns earlier turns that fit in budget tokens, oldest first.
func (s *Service) history(ctx context.Context, convID string, budget int) ([]llm.Message, error) {
	if budget <= 0 {
		return nil, nil
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT query, answer FROM messages
		WHERE conversation_id = ? AND answer <> '' ORDER BY created_at DESC LIMIT 200`, convID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var turns [][2]string
	used := 0
	for rows.Next() {
		var q, a string
		if err := rows.Scan(&q, &a); err != nil {
			return nil, err
		}
		cost := estimateTokens(q) + estimateTokens(a)
		if used+cost > budget {
			break
		}
		used += cost
		turns = append(turns, [2]string{q, a})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]llm.Message, 0, len(turns)*2)
	for i := len(turns) - 1; i >= 0; i-- {
		out = append(out, llm.Message{Role: "user", Content: turns[i][0]}, llm.Message{Role: "assistant", Content: turns[i][1]})
	}
	return out, nil
}

// Chat runs one console turn against the assistant's draft settings. onStart is
// called once the turn is accepted (before any model output) with the
// conversation and message IDs; onDelta receives text as it streams. Cancelling
// ctx stops generation and keeps the partial answer. Errors returned before
// onStart mean nothing was recorded.
func (s *Service) Chat(ctx context.Context, orbitID, actor, assistantID string, in ChatInput,
	onStart func(conversationID, messageID string) error, onDelta func(string) error) (*ChatResult, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	a, err := s.assistant(ctx, orbitID, assistantID)
	if err != nil {
		return nil, err
	}
	rt := runtime{orbitID: orbitID, assistantID: a.ID, config: a.Config, specs: a.VariableSpecs}
	return s.run(ctx, rt, owner{accountID: actor, source: "console"}, in, onStart, onDelta)
}

func (s *Service) run(ctx context.Context, rt runtime, o owner, in ChatInput,
	onStart func(conversationID, messageID string) error, onDelta func(string) error) (*ChatResult, error) {
	// A text generator answers one request with no memory: its question is the
	// form, and every run starts a conversation of its own.
	completion := rt.config.Kind == KindCompletion
	var turn *completionTurn
	var query string
	var err error
	if completion {
		in.ConversationID = ""
		if turn, err = s.completionTurn(ctx, rt, o, in); err != nil {
			return nil, err
		}
		query = turn.query
	} else if query, err = cleanText("query", in.Query, 1, 20000); err != nil {
		return nil, err
	}
	if rt.config.CredentialID == "" || rt.config.Model == "" {
		return nil, ErrNotConfigured
	}

	var conv *Conversation
	if in.ConversationID != "" {
		if conv, err = s.conversation(ctx, rt.assistantID, o, in.ConversationID); err != nil {
			return nil, err
		}
	} else {
		inputs, err := varspec.Resolve(rt.specs, in.Inputs)
		if err != nil {
			return nil, err
		}
		now := s.now()
		conv = &Conversation{ID: newID(), Title: truncateRunes(strings.Join(strings.Fields(query), " "), 60), Inputs: inputs, CreatedAt: now, UpdatedAt: now}
	}

	if err := s.loadExtras(ctx, &rt); err != nil {
		return nil, err
	}
	var hist []llm.Message
	if in.ConversationID != "" {
		if hist, err = s.history(ctx, conv.ID, rt.config.HistoryTokens); err != nil {
			return nil, err
		}
	}
	// A ready answer, when one matches, is given without calling the model.
	var ready *readyAnswer
	if s.annotator != nil && !completion {
		if id, answer, ok := s.annotator.Annotated(ctx, rt.assistantID, query); ok {
			ready = &readyAnswer{id: id, answer: answer}
		}
	}
	var p llm.Provider
	if ready == nil {
		if err := s.checkBudget(ctx, rt.orbitID); err != nil {
			return nil, err
		}
		if p, err = s.provider(ctx, rt.orbitID, rt.config.CredentialID); err != nil {
			if errors.Is(err, identity.ErrNotFound) {
				return nil, ErrNotConfigured
			}
			return nil, err
		}
	}

	if in.ConversationID == "" {
		inputs, _ := json.Marshal(conv.Inputs)
		var account, endUser any
		if o.accountID != "" {
			account = o.accountID
		} else {
			endUser = o.endUser
		}
		_, err = s.db.W.ExecContext(ctx, `INSERT INTO conversations(id, assistant_id, account_id, end_user, source, title, inputs_json, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, conv.ID, rt.assistantID, account, endUser, o.source, conv.Title, string(inputs),
			conv.CreatedAt.UnixMilli(), conv.UpdatedAt.UnixMilli())
		if err != nil {
			return nil, err
		}
	}
	res := &ChatResult{ConversationID: conv.ID, MessageID: newID()}
	var credID string
	if err := onStart(res.ConversationID, res.MessageID); err != nil {
		return nil, err
	}
	// Content moderation: a flagged question never reaches the model.
	var modIn, modOut bool
	var modNotes []string
	if s.guard != nil {
		modIn, modOut = s.guard.Active(ctx, rt.orbitID, rt.assistantID)
	}
	if modIn {
		v := s.guard.Check(ctx, rt.orbitID, rt.assistantID, moderation.PointInput, query)
		if v.Flagged {
			return s.answerModerated(ctx, rt, o, conv.ID, query, res, v, onDelta)
		}
		modNotes = append(modNotes, labelled(moderation.PointInput, v))
	}
	if ready != nil {
		return s.answerReady(ctx, rt, o, conv.ID, query, res, ready, onDelta)
	}
	// With output checking on, the answer is held back until it has been
	// checked once, whole: nothing unchecked reaches the end user.
	emit := onDelta
	if modOut {
		onDelta = func(string) error { return nil }
	}

	s.Active.Add(1)
	defer s.Active.Add(-1)
	started := s.now()
	var kb *knowledgeTool
	var extra string
	var cites []Citation
	var system, userText string
	params := rt.config.Params
	if completion {
		// The template is the user's message; the system text only carries knowledge.
		if strings.TrimSpace(turn.search) != "" {
			extra, cites = s.knowledge(ctx, rt.orbitID, rt.config.Knowledge, turn.search, nil)
		}
		system, userText = strings.TrimSpace(extra), turn.user
		if in.VariationOf != "" {
			params = variationParams(params)
		}
	} else {
		if rt.config.Knowledge.AsTool && len(rt.config.Knowledge.Libraries) > 0 {
			kb = &knowledgeTool{s: s, orbitID: rt.orbitID, k: rt.config.Knowledge}
			extra = kb.note()
		} else {
			extra, cites = s.knowledge(ctx, rt.orbitID, rt.config.Knowledge, query, hist)
		}
		system, userText = render(rt.config.Prompt, conv.Inputs)+extra+rt.extraNote(), query
	}
	var answer strings.Builder
	req := llm.Request{
		System:   system,
		Messages: append(hist, llm.Message{Role: "user", Content: userText}),
		Params:   params,
	}
	var tools []AgentTool
	var toolErr error
	if rt.config.agentic() && !completion {
		tools, toolErr = s.agentTools(ctx, rt, kb)
	}
	var steps []Step
	generate := func(p llm.Provider, credID, model string, waitForFirstText bool) (llm.Usage, error) {
		req.Model = model
		if len(tools) == 0 {
			send := func(delta string) error {
				answer.WriteString(delta)
				return onDelta(delta)
			}
			var usage llm.Usage
			var err error
			if waitForFirstText {
				usage, err = streamWithReplyWait(ctx, p, req, primaryReplyWait, send)
			} else {
				usage, err = p.Stream(ctx, req, send)
			}
			return fillUsage(usage, answer.String(), system, userText, hist), err
		}
		var kind llm.Kind
		if c, err := s.credential(ctx, rt.orbitID, credID); err == nil {
			kind = c.Kind
		}
		run, err := s.agent(ctx, rt, p, kind, req, tools, func(d string) error {
			return onDelta(d)
		}, in.OnStep)
		answer.Reset()
		answer.WriteString(run.answer)
		steps = append(steps, run.steps...)
		return run.usage, err
	}
	credID, res.Model = rt.config.CredentialID, rt.config.Model
	var usage llm.Usage
	var genErr error
	if toolErr != nil {
		genErr = toolErr
	} else {
		usage, genErr = generate(p, credID, res.Model, !completion && rt.config.hasFallback())
	}
	// The main model failed before saying or doing anything: let the fallback answer.
	if genErr != nil && toolErr == nil && answer.Len() == 0 && len(steps) == 0 && ctx.Err() == nil && rt.config.hasFallback() {
		if fp, err := s.provider(ctx, rt.orbitID, rt.config.FallbackCredentialID); err == nil {
			credID, res.Model, res.Fallback = rt.config.FallbackCredentialID, rt.config.FallbackModel, true
			var more llm.Usage
			more, genErr = generate(fp, credID, res.Model, false)
			usage = addUsage(usage, more)
		}
	}
	if kb != nil {
		cites = kb.cites
	}
	res.Citations = cites
	res.Steps = steps
	res.LatencyMS = s.now().Sub(started).Milliseconds()
	res.Answer = answer.String()
	res.Usage = usage

	res.Status, genErr = "done", classify(genErr)
	errText := ""
	switch {
	case genErr == nil:
	case ctx.Err() != nil:
		res.Status, genErr = "stopped", nil
	default:
		res.Status = "error"
		errText = genErr.Error()
	}
	if modOut {
		if res.Answer != "" {
			v := s.guard.Check(context.WithoutCancel(ctx), rt.orbitID, rt.assistantID, moderation.PointOutput, res.Answer)
			if v.Flagged {
				res.Answer, res.Moderated, res.Citations = v.Reply, moderation.PointOutput, nil
				if res.Status == "error" {
					res.Status, errText = "done", ""
				}
			}
			modNotes = append(modNotes, labelled(moderation.PointOutput, v))
		}
		if res.Answer != "" {
			if err := emit(res.Answer); err != nil && ctx.Err() == nil && genErr == nil {
				genErr = err
			}
		}
	}

	// Record the turn even when the client went away mid-answer.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	cost, priced := s.costOf(saveCtx, credID, res.Model, usage)
	var costCol any
	if priced {
		costCol = cost
		c := dollars(cost)
		res.Cost = &c
	}
	at := s.now()
	citesJSON, stepsJSON := []byte("[]"), []byte("[]")
	if len(cites) > 0 {
		citesJSON, _ = json.Marshal(cites)
	}
	if len(steps) > 0 {
		stepsJSON, _ = json.Marshal(steps)
	}
	err = s.db.TxCommitted(saveCtx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(saveCtx, `INSERT INTO messages(id, conversation_id, query, answer, status, error, model, tokens_in, tokens_out, latency_ms, cost_micros, citations_json, steps_json, moderated, moderation_note, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, res.MessageID, conv.ID, query, res.Answer, res.Status, errText,
			res.Model, usage.InputTokens, usage.OutputTokens, res.LatencyMS, costCol, string(citesJSON), string(stepsJSON),
			res.Moderated, noteOf(modNotes...), at.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(saveCtx, `UPDATE conversations SET updated_at = ? WHERE id = ?`, at.UnixMilli(), conv.ID); err != nil {
			return err
		}
		return recordUsage(saveCtx, tx, rt.orbitID, month(at), rt.assistantID, o.source, usage, cost, priced)
	})
	if err != nil {
		return res, err
	}
	return res, genErr
}
