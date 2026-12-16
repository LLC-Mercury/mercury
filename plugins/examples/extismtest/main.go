//go:build wasip1

// extismtest is a plugin built with the Extism Go PDK. It is the fixture of
// Mercury's Extism tests: each function exercises one part of the host ABI.
package main

import (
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
