package llm

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// Tool is a function the model may call. Parameters is a JSON Schema object.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// ToolCall is the model asking to run a tool.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	// Signature is opaque provider state that must be sent back with the call
	// (Gemini's thought signature); empty for other providers.
	Signature string `json:"signature,omitempty"`
}

// Reply is how a model turn ended.
type Reply struct {
	Usage Usage
	// ToolCalls is set when the model wants tools run before it answers.
	ToolCalls []ToolCall
}

// SupportsTools reports whether a provider kind takes tool definitions in the
// request. YandexGPT and GigaChat use their own formats; agents talk to them in
// plain text instead (see the agent's text protocol).
func SupportsTools(kind Kind) bool {
	switch kind {
	case YandexGPT, GigaChat:
		return false
	}
	return true
}

// ToolsUnsupported reports an error from a model that refuses tool definitions,
// as local models served by Ollama or LM Studio often do.
func ToolsUnsupported(err error) bool {
	var pe *ProviderError
	if !errors.As(err, &pe) || (pe.Status != 400 && pe.Status != 404 && pe.Status != 422 && pe.Status != 501) {
		return false
	}
	m := strings.ToLower(pe.Message)
	return strings.Contains(m, "tool") || strings.Contains(m, "function")
}

// args returns the call arguments as a JSON object, "{}" when empty.
func (c ToolCall) args() json.RawMessage {
	if len(strings.TrimSpace(string(c.Arguments))) == 0 {
		return json.RawMessage("{}")
	}
	return c.Arguments
}

// schema returns the tool's parameters, an empty object schema when unset.
func (t Tool) schema() json.RawMessage {
	if len(t.Parameters) == 0 {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return t.Parameters
}

// callBuilder collects a tool call that arrives in pieces over a stream.
type callBuilder struct {
	calls []*ToolCall
	args  []strings.Builder
}

// maxStreamCalls bounds the call index a stream may name: a negative one
// would panic and a huge one would allocate a slot for every index below it.
const maxStreamCalls = 64

// at returns call i; an out-of-range index gets a throwaway call that done
// never sees.
func (b *callBuilder) at(i int) *ToolCall {
	if i < 0 || i >= maxStreamCalls {
		return &ToolCall{}
	}
	for len(b.calls) <= i {
		b.calls = append(b.calls, &ToolCall{})
		b.args = append(b.args, strings.Builder{})
	}
	return b.calls[i]
}

func (b *callBuilder) addArgs(i int, s string) {
	if i < 0 || i >= maxStreamCalls {
		return
	}
	b.at(i)
	b.args[i].WriteString(s)
}

func (b *callBuilder) done() []ToolCall {
	var out []ToolCall
	for i, c := range b.calls {
		if c.Name == "" {
			continue
		}
		if b.args[i].Len() > 0 {
			c.Arguments = json.RawMessage(b.args[i].String())
		}
		if !json.Valid(c.args()) {
			// A truncated or malformed argument string: pass it on as a string
			// so the tool reports the problem and the model can try again.
			raw, _ := json.Marshal(map[string]string{"_raw": string(c.Arguments)})
			c.Arguments = raw
		}
		if c.ID == "" {
			c.ID = "call_" + strconv.Itoa(i)
		}
		out = append(out, *c)
	}
	return out
}
