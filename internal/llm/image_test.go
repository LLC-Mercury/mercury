package llm

import (
	"encoding/json"
	"testing"
)

// The bytes 0x89 'P' 'N' 'G' encode to "iVBORw==" in base64.
var visionTurn = []Message{{Role: "user", Content: "Read it.", Images: []Image{{MIME: "image/png", Data: []byte("\x89PNG")}}}}

func golden(t *testing.T, got any, want string) {
	t.Helper()
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != want {
		t.Fatalf("encoded as\n%s\nwant\n%s", b, want)
	}
}

func TestImagePartOpenAI(t *testing.T) {
	golden(t, openAIMessages("sys", "system", visionTurn),
		`[{"content":"sys","role":"system"},{"content":[{"text":"Read it.","type":"text"},{"image_url":{"url":"data:image/png;base64,iVBORw=="},"type":"image_url"}],"role":"user"}]`)
}

func TestImagePartAnthropic(t *testing.T) {
	golden(t, anthropicMessages(visionTurn),
		`[{"content":[{"source":{"data":"iVBORw==","media_type":"image/png","type":"base64"},"type":"image"},{"text":"Read it.","type":"text"}],"role":"user"}]`)
}

func TestImagePartGemini(t *testing.T) {
	golden(t, geminiContents(visionTurn),
		`[{"role":"user","parts":[{"text":"Read it."},{"inline_data":{"mime_type":"image/png","data":"iVBORw=="}}]}]`)
}

func TestImagesNeverSerialized(t *testing.T) {
	b, _ := json.Marshal(visionTurn[0])
	if string(b) != `{"role":"user","content":"Read it."}` {
		t.Fatalf("message JSON carries pictures: %s", b)
	}
}

// Turns without pictures encode as before.
func TestPlainTurnsUnchanged(t *testing.T) {
	plain := []Message{{Role: "user", Content: "hi"}}
	golden(t, openAIMessages("", "system", plain), `[{"content":"hi","role":"user"}]`)
	golden(t, anthropicMessages(plain), `[{"content":"hi","role":"user"}]`)
	golden(t, geminiContents(plain), `[{"role":"user","parts":[{"text":"hi"}]}]`)
}
