//go:build wasip1

// extismtest is a plugin built with the Extism Go PDK. It is the fixture of
// Mercury's Extism tests: each function exercises one part of the host ABI.
package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/extism/go-pdk"
)

func main() {}

const manifest = `{
  "name": "Extism test plugin",
  "version": "1.0.0",
  "description": "Fixture built with the Extism Go PDK.",
  "tools": [
    {"name": "count_vowels", "description": "Counts the vowels of a text.", "read_only": true,
     "input_schema": {"type": "object", "properties": {"text": {"type": "string"}}, "required": ["text"]}},
    {"name": "greet", "description": "Greets with the configured greeting.", "read_only": true},
    {"name": "fail", "description": "Always fails with an error."},
    {"name": "spin", "description": "Never returns."},
    {"name": "hog_heap", "description": "Grows its own memory without end."},
    {"name": "hog_host", "description": "Allocates host memory without end."},
    {"name": "fetch", "description": "GETs a URL.", "read_only": true,
     "input_schema": {"type": "object", "properties": {"url": {"type": "string"}}, "required": ["url"]}},
    {"name": "vars", "description": "Stores and reads a variable, and logs."}
  ],
  "endpoints": [
    {"name": "echo", "method": "POST", "description": "Answers with what it received."},
    {"name": "info", "method": "GET", "description": "Answers with the configured greeting."},
    {"name": "fail", "method": "POST", "description": "Always fails with an error."},
    {"name": "spin", "method": "POST", "description": "Never returns."},
    {"name": "headers", "method": "POST", "description": "Answers 201 with a binary body and a cookie it may not set."},
    {"name": "bad", "method": "POST", "description": "Answers with something that is not JSON."}
  ],
  "permissions": {
    "config": [{"key": "greeting", "label": "Greeting"}]
  }
}`

//go:wasmexport describe
func describe() int32 {
	pdk.OutputString(manifest)
	return 0
}

//go:wasmexport count_vowels
func countVowels() int32 {
	var in struct {
		Text string `json:"text"`
	}
	if err := pdk.InputJSON(&in); err != nil {
		pdk.SetError(err)
		return 1
	}
	n := strings.Count(strings.ToLower(in.Text), "a") + strings.Count(strings.ToLower(in.Text), "e") +
		strings.Count(strings.ToLower(in.Text), "i") + strings.Count(strings.ToLower(in.Text), "o") +
		strings.Count(strings.ToLower(in.Text), "u")
	if err := pdk.OutputJSON(map[string]int{"count": n}); err != nil {
		pdk.SetError(err)
		return 1
	}
	return 0
}

//go:wasmexport greet
func greet() int32 {
	g, ok := pdk.GetConfig("greeting")
	if !ok {
		g = "hello"
	}
	pdk.OutputString(g + ", " + pdk.InputString())
	return 0
}

//go:wasmexport fail
func fail() int32 {
	pdk.SetError(errors.New("this tool always fails"))
	return 1
}

//go:wasmexport spin
func spin() int32 {
	x := 0
	for {
		x++
		if x < 0 {
			return 0
		}
	}
}

var sink [][]byte

//go:wasmexport hog_heap
func hogHeap() int32 {
	for {
		sink = append(sink, make([]byte, 8<<20))
		for i := range sink[len(sink)-1] {
			sink[len(sink)-1][i] = 1
		}
	}
}

//go:wasmexport hog_host
func hogHost() int32 {
	for {
		pdk.Allocate(4 << 20)
	}
}

//go:wasmexport fetch
func fetch() int32 {
	var in struct {
		URL string `json:"url"`
	}
	if err := pdk.InputJSON(&in); err != nil {
		pdk.SetError(err)
		return 1
	}
	res := pdk.NewHTTPRequest(pdk.MethodGet, in.URL).Send()
	out, _ := json.Marshal(map[string]any{"status": res.Status(), "body": string(res.Body())})
	pdk.Output(out)
	return 0
}

//go:wasmexport vars
func vars() int32 {
	pdk.SetVar("k", []byte("v1"))
	pdk.Log(pdk.LogInfo, "stored")
	pdk.OutputString(string(pdk.GetVar("k")))
	return 0
}

// endpointRequest is what Mercury hands an endpoint function (see docs/plugin-endpoints.md).
type endpointRequest struct {
	Endpoint   string              `json:"endpoint"`
	Method     string              `json:"method"`
	Path       string              `json:"path"`
	Query      map[string][]string `json:"query"`
	Headers    map[string]string   `json:"headers"`
	BodyBase64 string              `json:"body_base64"`
	RemoteIP   string              `json:"remote_ip"`
}

//go:wasmexport endpoint_echo
func endpointEcho() int32 {
	var req endpointRequest
	if err := pdk.InputJSON(&req); err != nil {
		pdk.SetError(err)
		return 1
	}
	body, _ := base64.StdEncoding.DecodeString(req.BodyBase64)
	g, _ := pdk.GetConfig("greeting")
	pdk.Log(pdk.LogInfo, "echo "+req.Path)
	out, _ := json.Marshal(map[string]any{
		"status":  200,
		"headers": map[string]string{"Content-Type": "application/json", "X-Echo": "1"},
		"body": mustJSON(map[string]any{"method": req.Method, "path": req.Path, "query": req.Query, "body": string(body),
			"signature": req.Headers["x-signature"], "cookie": req.Headers["cookie"], "greeting": g, "remote_ip": req.RemoteIP}),
	})
	pdk.Output(out)
	return 0
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

//go:wasmexport endpoint_info
func endpointInfo() int32 {
	g, _ := pdk.GetConfig("greeting")
	pdk.OutputString(`{"body":"` + g + `"}`)
	return 0
}

//go:wasmexport endpoint_fail
func endpointFail() int32 {
	pdk.SetError(errors.New("the endpoint always fails"))
	return 1
}

//go:wasmexport endpoint_spin
func endpointSpin() int32 { return spin() }

//go:wasmexport endpoint_headers
func endpointHeaders() int32 {
	out, _ := json.Marshal(map[string]any{
		"status":      201,
		"headers":     map[string]string{"set-cookie": "a=b", "x-ok": "yes", "content-type": "application/octet-stream"},
		"body_base64": base64.StdEncoding.EncodeToString([]byte{0, 1, 2, 255}),
	})
	pdk.Output(out)
	return 0
}

//go:wasmexport endpoint_bad
func endpointBad() int32 {
	pdk.OutputString("this is not json")
	return 0
}
