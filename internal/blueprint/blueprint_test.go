package blueprint

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFlowRoundTripMatchesByName(t *testing.T) {
	graph := `{"nodes":[{"id":"llm","type":"llm","data":{"credential_id":"cred-1","model":"m"}},
		{"id":"kb","type":"knowledge","data":{"libraries":["lib-1","lib-gone"]}},
		{"id":"agent","type":"agent","data":{"credential_id":"cred-1","tools":[{"connector":"con-1","tools":["get"]},{"connector":"con-2","tools":["x"]}]}}],
		"edges":[]}`
	from := Orbit{
		Providers:  []Item{{ID: "cred-1", Kind: "openai", Name: "OpenAI main"}},
		Libraries:  []Item{{ID: "lib-1", Name: "Handbook"}},
		Connectors: []Item{{ID: "con-1", Kind: "openapi", Name: "CRM"}, {ID: "con-2", Kind: "mcp", Name: "Files"}},
	}
	site := struct {
		FollowUps bool `json:"follow_ups"`
	}{true}
	out, err := Export("flow", "Triage", "", json.RawMessage(graph), site, from)
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	if !strings.Contains(text, "follow_ups: true") {
		t.Fatalf("site keeps JSON names:\n%s", text)
	}
	for _, leak := range []string{"cred-1", "lib-1", "con-1", "lib-gone"} {
		if strings.Contains(text, leak) {
			t.Fatalf("export keeps id %s:\n%s", leak, text)
		}
	}
	to := Orbit{
		Providers:  []Item{{ID: "p9", Kind: "openai", Name: "Work key"}},
		Libraries:  []Item{{ID: "L9", Name: "handbook"}},
		Connectors: []Item{{ID: "C9", Kind: "openapi", Name: "CRM"}},
	}
	p, err := Import(out, to)
	if err != nil {
		t.Fatal(err)
	}
	if string(p.Site) != `{"follow_ups":true}` {
		t.Fatalf("site %s", p.Site)
	}
	body := string(p.Body)
	if !strings.Contains(body, `"credential_id":"p9"`) || !strings.Contains(body, `"libraries":["L9"]`) ||
		!strings.Contains(body, `"connector":"C9"`) || strings.Contains(body, "Files") {
		t.Fatalf("imported body %s", body)
	}
	// One provider matched by kind only, one connector missing.
	if len(p.Warnings) != 2 || p.Warnings[0].MatchedName != "Work key" || p.Warnings[1].Name != "Files" {
		t.Fatalf("warnings %+v", p.Warnings)
	}
	if _, err := Import([]byte("mercury: blueprint/9\nkind: flow\n"), to); err != ErrFormat {
		t.Fatalf("future format: %v", err)
	}
}

func TestTagsRoundTrip(t *testing.T) {
	file, err := ExportTagged("assistant", "A", "", []string{"Support", "Внутреннее"}, json.RawMessage(`{"prompt":"hi"}`), nil, Orbit{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := Import(file, Orbit{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Tags) != 2 || p.Tags[0] != "Support" || p.Tags[1] != "Внутреннее" {
		t.Fatalf("tags = %v", p.Tags)
	}
	// Without tags the key is left out, so older files and readers are unaffected.
	file, _ = Export("assistant", "A", "", json.RawMessage(`{"prompt":"hi"}`), nil, Orbit{})
	if strings.Contains(string(file), "tags") {
		t.Fatalf("untagged export mentions tags:\n%s", file)
	}
}
