//go:build wasip1

// texttools is a sample Mercury plugin: word_count, slugify, extract_emails.
// It needs no network and no configuration.
package main

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"mercury.local/plugins/pdk"
)

func main() {}

var manifest = map[string]any{
	"name":        "Text tools",
	"version":     "1.0.0",
	"description": "Word count, slugs and e-mail extraction, computed inside the sandbox.",
	"tools": []map[string]any{
		{
			"name":        "word_count",
			"description": "Counts words, characters and lines in a text.",
			"read_only":   true,
			"input_schema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"text": map[string]any{"type": "string", "description": "The text to measure"}},
				"required":   []string{"text"},
			},
		},
		{
			"name":        "slugify",
			"description": "Turns a title into a URL slug (Cyrillic is transliterated).",
			"read_only":   true,
			"input_schema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"text": map[string]any{"type": "string"}},
				"required":   []string{"text"},
			},
		},
		{
			"name":        "extract_emails",
			"description": "Finds e-mail addresses in a text and returns them without duplicates.",
			"read_only":   true,
			"input_schema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"text": map[string]any{"type": "string"}},
				"required":   []string{"text"},
			},
		},
		{
			"name":        "spin",
			"description": "Test helper: loops forever (the host must stop it).",
			"input_schema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "grow",
			"description": "Test helper: allocates the given number of megabytes.",
			"input_schema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"mb": map[string]any{"type": "integer"}},
			},
		},
		{
			"name":        "fail",
			"description": "Test helper: returns an error result that echoes the config value 'token'.",
			"input_schema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
	},
	"permissions": map[string]any{
		"config": []map[string]any{
			{"key": "token", "label": "Token (only used by the test helper)", "secret": true},
		},
		"max_memory_pages": 512,
		"timeout_ms":       3000,
	},
}

//go:wasmexport describe
func describe() int32 { return pdk.Describe(manifest) }

//go:wasmexport call
func call() int32 { return pdk.Serve(handle) }

func findEmails(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return !(r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r))) && !strings.ContainsRune("._%+-@", r) }) {
		at := strings.IndexByte(f, '@')
		if at <= 0 || at != strings.LastIndexByte(f, '@') {
			continue
		}
		local, domain := f[:at], strings.Trim(f[at+1:], ".")
		dot := strings.LastIndexByte(domain, '.')
		if dot <= 0 || len(domain)-dot-1 < 2 {
			continue
		}
		out = append(out, strings.Trim(local, ".")+"@"+domain)
	}
	return out
}

func handle(c pdk.Call) pdk.Result {
	var args struct {
		Text string `json:"text"`
		MB   int    `json:"mb"`
	}
	_ = json.Unmarshal(c.Arguments, &args)
	switch c.Tool {
	case "word_count":
		pdk.Log(pdk.Debug, "counting")
		out, _ := json.Marshal(map[string]int{
			"words": len(strings.Fields(args.Text)), "characters": utf8.RuneCountInString(args.Text),
			"lines": strings.Count(args.Text, "\n") + 1,
		})
		return pdk.Result{Content: string(out)}
	case "slugify":
		return pdk.Result{Content: slugify(args.Text)}
	case "extract_emails":
		seen := map[string]bool{}
		list := []string{}
		for _, m := range findEmails(args.Text) {
			m = strings.ToLower(m)
			if !seen[m] {
				seen[m] = true
				list = append(list, m)
			}
		}
		out, _ := json.Marshal(list)
		return pdk.Result{Content: string(out)}
	case "spin":
		n := 0
		for {
			n++
		}
	case "grow":
		var keep [][]byte
		for i := 0; i < args.MB; i++ {
			b := make([]byte, 1<<20)
			for j := range b {
				b[j] = byte(j)
			}
			keep = append(keep, b)
		}
		return pdk.Result{Content: "allocated " + string(rune('0'+len(keep)%10))}
	case "fail":
		pdk.Log(pdk.Error, "failing with token "+c.Config["token"])
		return pdk.Result{Content: "request to service failed, token=" + c.Config["token"], IsError: true}
	}
	return pdk.Result{Content: "unknown tool " + c.Tool, IsError: true}
}

var translit = map[rune]string{
	'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d", 'е': "e", 'ё': "e", 'ж': "zh", 'з': "z", 'и': "i",
	'й': "y", 'к': "k", 'л': "l", 'м': "m", 'н': "n", 'о': "o", 'п': "p", 'р': "r", 'с': "s", 'т': "t",
	'у': "u", 'ф': "f", 'х': "kh", 'ц': "ts", 'ч': "ch", 'ш': "sh", 'щ': "shch", 'ъ': "", 'ы': "y", 'ь': "",
	'э': "e", 'ю': "yu", 'я': "ya",
}

func slugify(s string) string {
	var b strings.Builder
	dash := true
	for _, r := range strings.ToLower(s) {
		if t, ok := translit[r]; ok {
			b.WriteString(t)
			dash = false
			continue
		}
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			b.WriteRune(r)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}
