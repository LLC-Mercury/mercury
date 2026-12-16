package studio

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"mercury/internal/llm"
)

// An agent strategy decides how the tool loop talks to the model.
//
//   - function_calling uses the provider's native tool calls and falls back to
//     a small text protocol for models that reject tool definitions.
//   - react always uses text: Thought / Action / Action Input / Observation.
//
// Strategies are registered by id and chosen per agent (Agent.Strategy).

// StrategyFunctionCalling and StrategyReAct are the built-in strategy ids.
const (
	StrategyFunctionCalling = "function_calling"
	StrategyReAct           = "react"
)

// Strategy is one way to run the tool loop.
type Strategy interface {
	ID() string
	// Native reports whether the loop sends tool definitions to a provider of
	// this kind and reads native tool calls back.
	Native(kind llm.Kind) bool
	// Text is the protocol used when the loop is not native.
	Text() TextProtocol
	Info() StrategyInfo
}

// TextProtocol is how tools are called in plain text.
type TextProtocol interface {
	// Prompt is added to the system prompt.
	Prompt(tools []AgentTool) string
	// Parse splits a reply into the text people see (the answer, or the
	// thought before a call) and the calls in it.
	Parse(text string) (visible string, calls []llm.ToolCall)
	// Filter streams only the text people see.
	Filter(out func(string) error) StreamFilter
	// Result formats one tool result for the model.
	Result(call llm.ToolCall, out string, failed bool) string
	// History is what to keep of the model's own reply in the conversation.
	History(text string) string
}

// StreamFilter passes through the visible part of a streamed reply.
type StreamFilter interface {
	Write(string) error
	Flush() error
}

// LocalizedText is a text in both interface languages.
type LocalizedText struct {
	RU string `json:"ru"`
	EN string `json:"en"`
}

// StrategyInfo describes a strategy for the console.
type StrategyInfo struct {
	ID          string        `json:"id"`
	Name        LocalizedText `json:"name"`
	Description LocalizedText `json:"description"`
	// NativeTools is true when the strategy uses the provider's own tool calling.
	NativeTools bool `json:"native_tools"`
	// Builtin strategies ship with Mercury.
	Builtin bool `json:"builtin"`
}

var (
	strategyMu    sync.RWMutex
	strategies    = map[string]Strategy{}
	strategyOrder []string
)

// RegisterStrategy adds a strategy; a second one with the same id replaces it.
func RegisterStrategy(s Strategy) {
	strategyMu.Lock()
	defer strategyMu.Unlock()
	if _, ok := strategies[s.ID()]; !ok {
		strategyOrder = append(strategyOrder, s.ID())
	}
	strategies[s.ID()] = s
}

// StrategyByID returns a strategy; an empty id means function_calling.
func StrategyByID(id string) (Strategy, bool) {
	if id == "" {
		id = StrategyFunctionCalling
	}
	strategyMu.RLock()
	defer strategyMu.RUnlock()
	s, ok := strategies[id]
	return s, ok
}

// Strategies lists the registered strategies in registration order.
func Strategies() []StrategyInfo {
	strategyMu.RLock()
	defer strategyMu.RUnlock()
	out := make([]StrategyInfo, 0, len(strategyOrder))
	for _, id := range strategyOrder {
		out = append(out, strategies[id].Info())
	}
	return out
}

func init() {
	RegisterStrategy(functionCalling{})
	RegisterStrategy(reactStrategy{})
}

// ---- function_calling ----

type functionCalling struct{}

func (functionCalling) ID() string                { return StrategyFunctionCalling }
func (functionCalling) Native(kind llm.Kind) bool { return llm.SupportsTools(kind) }
func (functionCalling) Text() TextProtocol        { return toolCallProtocol{} }
func (functionCalling) Info() StrategyInfo {
	return StrategyInfo{
		ID:   StrategyFunctionCalling,
		Name: LocalizedText{RU: "Вызов функций", EN: "Function calling"},
		Description: LocalizedText{
			RU: "Модель сама вызывает инструменты через встроенную поддержку провайдера. Быстрее и надёжнее всего; для моделей без такой поддержки автоматически включается текстовый режим.",
			EN: "The model calls tools through the provider's native tool calling. The fastest and most reliable choice; models that reject tool definitions fall back to a text mode automatically.",
		},
		NativeTools: true, Builtin: true,
	}
}

// toolCallProtocol is the <tool_call> JSON text protocol.
type toolCallProtocol struct{}

func (toolCallProtocol) Prompt(tools []AgentTool) string { return reactPrompt(tools) }
func (toolCallProtocol) Parse(text string) (string, []llm.ToolCall) {
	return parseReact(text)
}
func (toolCallProtocol) Filter(out func(string) error) StreamFilter { return &reactFilter{out: out} }
func (toolCallProtocol) History(text string) string                 { return text }
func (toolCallProtocol) Result(c llm.ToolCall, out string, failed bool) string {
	status := "ok"
	if failed {
		status = "error"
	}
	return fmt.Sprintf("<tool_result name=%q status=%q>\n%s\n</tool_result>", c.Name, status, out)
}

// reactFilter implements StreamFilter.
func (f *reactFilter) Write(d string) error { return f.write(d) }
func (f *reactFilter) Flush() error         { return f.flush() }

// ---- react ----

type reactStrategy struct{}

func (reactStrategy) ID() string           { return StrategyReAct }
func (reactStrategy) Native(llm.Kind) bool { return false }
func (reactStrategy) Text() TextProtocol   { return thoughtProtocol{} }
func (reactStrategy) Info() StrategyInfo {
	return StrategyInfo{
		ID:   StrategyReAct,
		Name: LocalizedText{RU: "ReAct", EN: "ReAct"},
		Description: LocalizedText{
			RU: "Текстовый цикл «Мысль — Действие — Наблюдение». Работает с любой моделью, в том числе без поддержки вызова функций (локальные модели, YandexGPT, GigaChat). Чуть медленнее и требовательнее к модели.",
			EN: "A text loop of Thought, Action and Observation. Works with any model, including ones without function calling (local models, YandexGPT, GigaChat). A little slower and more demanding of the model.",
		},
		NativeTools: false, Builtin: true,
	}
}

var (
	reActionRe = regexp.MustCompile(`(?mi)^[ \t]*Action[ \t]*:`)
	reInputRe  = regexp.MustCompile(`(?mi)^[ \t]*Action[ \t]+Input[ \t]*:`)
	reFinalRe  = regexp.MustCompile(`(?mi)^[ \t]*Final[ \t]+Answer[ \t]*:`)
	reObsRe    = regexp.MustCompile(`(?mi)^[ \t]*Observation[ \t]*:`)
	reThoughtP = regexp.MustCompile(`(?i)^\s*Thought\s*:\s*`)
)

type thoughtProtocol struct{}

func (thoughtProtocol) Prompt(tools []AgentTool) string {
	var b strings.Builder
	b.WriteString("\n\n---\nYou can use tools. Work in this format, one step at a time:\n\n")
	b.WriteString("Thought: what you think and what you need next\n")
	b.WriteString("Action: the name of one tool\n")
	b.WriteString("Action Input: a JSON object with the tool's arguments\n\n")
	b.WriteString("Then stop writing. The tool's result comes back as \"Observation: ...\". " +
		"Repeat Thought, Action, Action Input as long as you need more information. " +
		"When you can answer, write:\n\nThought: I can answer now\nFinal Answer: the answer for the user\n\n" +
		"Never write an Observation yourself. Call tools only when you need them.\n\nTools:")
	for _, t := range tools {
		fmt.Fprintf(&b, "\n- %s: %s\n  arguments (JSON Schema): %s", t.Name, t.Description, t.Parameters)
	}
	return b.String()
}

func (thoughtProtocol) Parse(text string) (string, []llm.ToolCall) {
	act := reActionRe.FindStringIndex(text)
	fin := reFinalRe.FindStringIndex(text)
	if act == nil || (fin != nil && fin[0] < act[0]) {
		if fin != nil {
			return strings.TrimSpace(text[fin[1]:]), nil
		}
		return strings.TrimSpace(text), nil
	}
	visible := strings.TrimSpace(reThoughtP.ReplaceAllString(text[:act[0]], ""))
	rest := text[act[1]:]
	nameLine := rest
	if i := strings.IndexByte(rest, '\n'); i >= 0 {
		nameLine, rest = rest[:i], rest[i+1:]
	} else {
		rest = ""
	}
	name := strings.Trim(strings.TrimSpace(nameLine), "`\"'*")
	args := json.RawMessage("{}")
	if loc := reInputRe.FindStringIndex(rest); loc != nil {
		body := rest[loc[1]:]
		if o := reObsRe.FindStringIndex(body); o != nil {
			body = body[:o[0]]
		}
		body = strings.TrimSpace(body)
		body = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(body, "```json"), "```"), "```"))
		switch {
		case body == "" || body == "null":
		case json.Valid([]byte(body)) && strings.HasPrefix(body, "{"):
			args = json.RawMessage(body)
		default:
			args = json.RawMessage(`{"_raw":true}`)
		}
	}
	if name == "" {
		return visible, []llm.ToolCall{{ID: "call_1", Name: "invalid_tool_call", Arguments: json.RawMessage(`{"_raw":true}`)}}
	}
	return visible, []llm.ToolCall{{ID: "call_1", Name: name, Arguments: args}}
}

func (thoughtProtocol) Filter(out func(string) error) StreamFilter { return &thoughtFilter{out: out} }

func (thoughtProtocol) Result(_ llm.ToolCall, out string, failed bool) string {
	if failed {
		return "Observation (the tool failed): " + out
	}
	return "Observation: " + out
}

// History drops anything the model wrote after its Action Input, such as an
// Observation it made up.
func (thoughtProtocol) History(text string) string {
	act := reActionRe.FindStringIndex(text)
	if act == nil {
		return text
	}
	if in := reInputRe.FindStringIndex(text[act[1]:]); in != nil {
		tail := text[act[1]+in[1]:]
		if o := reObsRe.FindStringIndex(tail); o != nil {
			return strings.TrimSpace(text[:act[1]+in[1]+o[0]])
		}
	}
	return text
}

// thoughtFilter streams the final answer and holds back thoughts and actions.
// The thought text reaches the client as a step instead.
type thoughtFilter struct {
	out  func(string) error
	buf  string
	mode int // 0 undecided, 1 in a thought, 2 streaming the answer, 3 stopped at an action
	// trim drops the blanks between "Final Answer:" and the answer.
	trim bool
}

func (f *thoughtFilter) emit(s string) error {
	if f.trim {
		s = strings.TrimLeft(s, " \t\r\n")
		if s == "" {
			return nil
		}
		f.trim = false
	}
	return f.out(s)
}

func (f *thoughtFilter) Write(d string) error {
	if f.mode == 3 {
		return nil
	}
	if f.mode == 2 {
		return f.emit(d)
	}
	f.buf += d
	if f.mode == 0 {
		t := strings.TrimLeft(f.buf, " \t\r\n")
		if t == "" {
			return nil
		}
		low := strings.ToLower(t)
		switch {
		case strings.HasPrefix(low, "thought"):
			f.mode = 1
		case strings.HasPrefix(low, "action"):
			f.mode = 3
			f.buf = ""
			return nil
		case strings.HasPrefix(low, "final"):
			if reFinalRe.FindStringIndex(f.buf) == nil {
				if len(t) > 40 {
					return f.answer(f.buf)
				}
				return nil
			}
			f.mode = 1
		case len(t) < 8 && (strings.HasPrefix("thought", low) || strings.HasPrefix("action", low) || strings.HasPrefix("final", low)):
			return nil
		default:
			return f.answer(f.buf)
		}
	}
	// In a thought: wait for the answer or an action.
	act := reActionRe.FindStringIndex(f.buf)
	fin := reFinalRe.FindStringIndex(f.buf)
	switch {
	case fin != nil && (act == nil || fin[0] < act[0]):
		rest := f.buf[fin[1]:]
		f.buf = ""
		f.mode, f.trim = 2, true
		return f.emit(rest)
	case act != nil:
		f.mode, f.buf = 3, ""
	}
	return nil
}

func (f *thoughtFilter) answer(s string) error {
	f.mode, f.buf = 2, ""
	return f.out(s)
}

func (f *thoughtFilter) Flush() error {
	if f.mode == 3 || f.mode == 2 || f.buf == "" {
		return nil
	}
	s := f.buf
	f.buf, f.mode = "", 2
	return f.out(strings.TrimSpace(reThoughtP.ReplaceAllString(s, "")))
}
