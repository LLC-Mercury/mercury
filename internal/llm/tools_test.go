package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var weather = Tool{Name: "get_weather", Description: "Weather in a city",
	Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`)}

// history is a finished tool round: the model called get_weather, the tool answered.
var history = []Message{
	{Role: "user", Content: "Погода в Казани?"},
	{Role: "assistant", Content: "Смотрю.", ToolCalls: []ToolCall{{ID: "c1", Name: "get_weather", Arguments: json.RawMessage(`{"city":"Казань"}`), Signature: "sig"}}},
	{Role: "tool", ToolCallID: "c1", ToolName: "get_weather", Content: "+3, снег"},
}

func chat(t *testing.T, p Provider, req Request) (string, Reply) {
	t.Helper()
	var b strings.Builder
	r, err := p.Chat(context.Background(), req, func(s string) error { b.WriteString(s); return nil })
	if err != nil {
		t.Fatal(err)
	}
	return b.String(), r
}

func sseEvents(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events {
		fmt.Fprint(w, e+"\n\n")
	}
}

func TestOpenAIToolCalls(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		// Arguments arrive in pieces; the second call has no index, like some compatible servers send.
		sseEvents(w,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"get_weather","arguments":""}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":"}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Уфа\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"id":"call_b","function":{"name":"get_weather","arguments":"{\"city\":\"Омск\"}"}}]}}]}`,
			`data: {"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":9}}`,
			`data: [DONE]`)
	}))
	defer srv.Close()
	p, _ := New(Config{Kind: OpenAICompatible, BaseURL: srv.URL}, srv.Client())
	_, r := chat(t, p, Request{Model: "m", Messages: history, Tools: []Tool{weather}})
	if len(r.ToolCalls) != 2 || r.ToolCalls[0].ID != "call_a" || string(r.ToolCalls[0].Arguments) != `{"city":"Уфа"}` ||
		r.ToolCalls[1].ID != "call_b" || r.Usage.InputTokens != 30 {
		t.Fatalf("reply %+v", r)
	}
	msgs := got["messages"].([]any)
	asst := msgs[1].(map[string]any)
	call := asst["tool_calls"].([]any)[0].(map[string]any)
	if call["function"].(map[string]any)["arguments"] != `{"city":"Казань"}` || asst["content"] != "Смотрю." {
		t.Fatalf("assistant turn %v", asst)
	}
	if tool := msgs[2].(map[string]any); tool["role"] != "tool" || tool["tool_call_id"] != "c1" {
		t.Fatalf("tool turn %v", tool)
	}
	fn := got["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)
	if fn["name"] != "get_weather" || fn["parameters"].(map[string]any)["type"] != "object" {
		t.Fatalf("tools %v", got["tools"])
	}
}

func TestAnthropicToolCalls(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		sseEvents(w,
			`data: {"type":"message_start","message":{"usage":{"input_tokens":40,"output_tokens":1}}}`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Проверю."}}`,
			`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{}}}`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"city\": \"Пе"}}`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"рмь\"}"}}`,
			`data: {"type":"message_delta","usage":{"output_tokens":25}}`,
			`data: {"type":"message_stop"}`)
	}))
	defer srv.Close()
	p, _ := New(Config{Kind: Anthropic, APIKey: "k", BaseURL: srv.URL}, srv.Client())
	text, r := chat(t, p, Request{Model: "m", Messages: append(history, Message{Role: "tool", ToolCallID: "c2", ToolName: "x", Content: "boom", IsError: true}), Tools: []Tool{weather}})
	if text != "Проверю." || len(r.ToolCalls) != 1 || r.ToolCalls[0].ID != "toolu_1" || string(r.ToolCalls[0].Arguments) != `{"city": "Пермь"}` || r.Usage.OutputTokens != 25 {
		t.Fatalf("text %q reply %+v", text, r)
	}
	msgs := got["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("two tool results must share one user turn: %v", msgs)
	}
	use := msgs[1].(map[string]any)["content"].([]any)[1].(map[string]any)
	if use["type"] != "tool_use" || use["input"].(map[string]any)["city"] != "Казань" {
		t.Fatalf("tool_use block %v", use)
	}
	results := msgs[2].(map[string]any)["content"].([]any)
	if len(results) != 2 || results[1].(map[string]any)["is_error"] != true {
		t.Fatalf("tool results %v", results)
	}
	if got["tools"].([]any)[0].(map[string]any)["input_schema"] == nil {
		t.Fatalf("tools %v", got["tools"])
	}
}

func TestGeminiToolCalls(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		sseEvents(w,
			`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"думаю","thought":true},{"functionCall":{"name":"get_weather","args":{"city":"Тверь"}},"thoughtSignature":"s2"}]}}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":8}}`)
	}))
	defer srv.Close()
	p, _ := New(Config{Kind: Gemini, APIKey: "k", BaseURL: srv.URL}, srv.Client())
	text, r := chat(t, p, Request{Model: "m", Messages: history, Tools: []Tool{weather}})
	if text != "" || len(r.ToolCalls) != 1 || r.ToolCalls[0].Signature != "s2" || string(r.ToolCalls[0].Arguments) != `{"city":"Тверь"}` {
		t.Fatalf("thought text must stay hidden; text %q reply %+v", text, r)
	}
	contents := got["contents"].([]any)
	model := contents[1].(map[string]any)
	part := model["parts"].([]any)[1].(map[string]any)
	if model["role"] != "model" || part["thoughtSignature"] != "sig" || part["functionCall"].(map[string]any)["id"] != "c1" {
		t.Fatalf("model turn %v", model)
	}
	resp := contents[2].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)
	if resp["name"] != "get_weather" || resp["response"].(map[string]any)["result"] != "+3, снег" {
		t.Fatalf("function response %v", resp)
	}
	decl := got["tools"].([]any)[0].(map[string]any)["functionDeclarations"].([]any)[0].(map[string]any)
	if decl["parametersJsonSchema"] == nil {
		t.Fatalf("declarations %v", decl)
	}
}

func TestToolsUnsupported(t *testing.T) {
	if !ToolsUnsupported(&ProviderError{Status: 400, Message: "registry.ollama.ai/library/gemma does not support tools"}) {
		t.Fatal("Ollama's refusal must be recognised")
	}
	if ToolsUnsupported(&ProviderError{Status: 401, Message: "tools"}) || SupportsTools(GigaChat) || !SupportsTools(Gemini) {
		t.Fatal("wrong classification")
	}
}

// A broken stream's tool-call index must neither panic (negative) nor make
// the process allocate a slot for every index up to a huge one.
func TestOpenAIToolCallBadIndex(t *testing.T) {
	for _, idx := range []string{"-1", "100000"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sseEvents(w,
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"get_weather","arguments":"{}"}}]}}]}`,
				`data: {"choices":[{"delta":{"tool_calls":[{"index":`+idx+`,"id":"call_x","function":{"name":"get_weather","arguments":"{}"}}]}}]}`,
				`data: [DONE]`)
		}))
		p, _ := New(Config{Kind: OpenAICompatible, BaseURL: srv.URL}, srv.Client())
		_, r := chat(t, p, Request{Model: "m", Messages: history, Tools: []Tool{weather}})
		srv.Close()
		if len(r.ToolCalls) != 1 || r.ToolCalls[0].ID != "call_a" {
			t.Fatalf("index %s: calls %+v", idx, r.ToolCalls)
		}
	}
}
