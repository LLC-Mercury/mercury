//go:build wasip1

// httpget is a sample Mercury plugin that fetches a URL with GET. The manifest
// asks for one host; the admin sees it before enabling the plugin, and the host
// refuses any other. The "host" config value is not used for the permission:
// permissions come only from the manifest.
package main

import (
	"encoding/json"

	"mercury.local/plugins/pdk"
)

func main() {}

var manifest = map[string]any{
	"name":        "HTTP fetch",
	"version":     "1.0.0",
	"description": "Fetches a page or API from the hosts this plugin is allowed to reach.",
	"tools": []map[string]any{
		{
			"name":        "fetch",
			"description": "GET a URL and return the status and the first part of the body.",
			"read_only":   true,
			"input_schema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"url": map[string]any{"type": "string", "description": "https://… address on an allowed host"}},
				"required":   []string{"url"},
			},
		},
	},
	"permissions": map[string]any{
		"hosts": []string{"example.com", "*.example.org"},
		"config": []map[string]any{
			{"key": "api_key", "label": "API key sent as the X-Api-Key header (optional)", "secret": true},
		},
		"timeout_ms": 15000,
	},
}

//go:wasmexport describe
func describe() int32 { return pdk.Describe(manifest) }

//go:wasmexport call
func call() int32 { return pdk.Serve(handle) }

func handle(c pdk.Call) pdk.Result {
	var args struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(c.Arguments, &args); err != nil || args.URL == "" {
		return pdk.Result{Content: "url is required", IsError: true}
	}
	req := pdk.Request{Method: "GET", URL: args.URL}
	if k := c.Config["api_key"]; k != "" {
		req.Headers = map[string]string{"X-Api-Key": k}
	}
	pdk.Log(pdk.Info, "GET "+args.URL)
	resp := pdk.HTTP(req)
	if resp.Error != "" {
		return pdk.Result{Content: resp.Error, IsError: true}
	}
	body := resp.Body
	if len(body) > 4000 {
		body = body[:4000]
	}
	out, _ := json.Marshal(map[string]any{"status": resp.Status, "body": body})
	return pdk.Result{Content: string(out), IsError: resp.Status >= 400}
}
