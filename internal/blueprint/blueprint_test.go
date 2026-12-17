package blueprint

import (
	"encoding/json"
	"errors"
	"reflect"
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
	if _, err := Import([]byte("mercury: blueprint/9\nkind: flow\n"), to); !errors.Is(err, ErrFormat) {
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

// An agent's skills travel by name; its files are listed and never included.
func TestAgentRoundTripKeepsKindSkillsAndNamesFiles(t *testing.T) {
	cfg := `{"kind":"agent","profile":{"role":"Researcher","icon":"x"},"prompt":"p",
		"agent":{"strategy":"react","max_steps":4,"skills":["sk-1","sk-gone","sk-2"]}}`
	from := Orbit{Skills: []Item{{ID: "sk-1", Name: "refunds"}, {ID: "sk-2", Name: "tone"}}, AppFiles: []string{"notes.md", "prices.csv"}}
	out, err := Export("assistant", "Scout", "", json.RawMessage(cfg), nil, from)
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, leak := range []string{"sk-1", "sk-2", "sk-gone"} {
		if strings.Contains(text, leak) {
			t.Fatalf("export keeps the skill id %s:\n%s", leak, text)
		}
	}
	for _, want := range []string{"kind: agent", "strategy: react", "name: refunds", "name: notes.md", "name: prices.csv"} {
		if !strings.Contains(text, want) {
			t.Fatalf("export lacks %q:\n%s", want, text)
		}
	}
	// Another orbit has only one of the two skills, under another id and case.
	p, err := Import(out, Orbit{Skills: []Item{{ID: "S9", Name: "Refunds"}}})
	if err != nil {
		t.Fatal(err)
	}
	body := string(p.Body)
	if !strings.Contains(body, `"kind":"agent"`) || !strings.Contains(body, `"skills":["S9"]`) || !strings.Contains(body, `"strategy":"react"`) || !strings.Contains(body, `"role":"Researcher"`) {
		t.Fatalf("imported body %s", body)
	}
	var skill, files []string
	for _, w := range p.Warnings {
		switch w.What {
		case "skill":
			skill = append(skill, w.Name)
		case "file":
			files = append(files, w.Name)
		}
	}
	if len(skill) != 1 || skill[0] != "tone" || len(files) != 2 || files[0] != "notes.md" {
		t.Fatalf("warnings %+v", p.Warnings)
	}
}

func TestTextGeneratorRoundTripKeepsItsForm(t *testing.T) {
	cfg := `{"kind":"completion","profile":{"description":"slogans"},"prompt":"Slogan for {{product}} ({{tone}})",
		"variables":[{"name":"product","required":true},{"name":"tone","type":"select","options":["fun","serious"],"default":"fun"}],
		"completion":{"main_variable":"product"}}`
	out, err := Export("assistant", "Slogans", "", json.RawMessage(cfg), nil, Orbit{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := Import(out, Orbit{})
	if err != nil {
		t.Fatal(err)
	}
	var got, want map[string]any
	json.Unmarshal(p.Body, &got)
	json.Unmarshal([]byte(cfg), &want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip changed the config:\n got  %v\n want %v", got, want)
	}
	if len(p.Warnings) != 0 {
		t.Fatalf("warnings %+v", p.Warnings)
	}
}
