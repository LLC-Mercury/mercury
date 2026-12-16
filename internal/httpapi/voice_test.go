package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeAudio is an OpenAI-compatible server with speech and transcription.
type fakeAudio struct {
	*httptest.Server
	mu     sync.Mutex
	speech map[string]any
	upload struct {
		model, file, ctype, lang string
		size                     int
	}
}

func newFakeAudio(t *testing.T) *fakeAudio {
	f := &fakeAudio{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/models":
			fmt.Fprint(w, `{"data":[{"id":"tiny"}]}`)
		case "/audio/speech":
			f.speech = map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&f.speech)
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("ID3-fake-mp3"))
		case "/audio/transcriptions":
			if err := r.ParseMultipartForm(32 << 20); err != nil {
				w.WriteHeader(400)
				return
			}
			file, hdr, _ := r.FormFile("file")
			data, _ := io.ReadAll(file)
			f.upload.model, f.upload.file, f.upload.ctype = r.FormValue("model"), hdr.Filename, hdr.Header.Get("Content-Type")
			f.upload.lang, f.upload.size = r.FormValue("language"), len(data)
			fmt.Fprint(w, `{"text":" hello from the microphone ","duration":12.4}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func rawPost(t *testing.T, e *env, path, ctype string, body []byte, headers ...string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest("POST", e.srv.URL+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", ctype)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp, out
}

func TestPublicSpeechAndTranscription(t *testing.T) {
	e := newEnv(t)
	tok, orbit, id, code := publishedAssistant(t, e)
	app := orbit + "/apps/" + id
	audio := newFakeAudio(t)
	_, body := e.do(t, "POST", orbit+"/providers", tok, map[string]string{"kind": "openai_compatible", "base_url": audio.URL, "api_key": "sk-audio-000000", "name": "Speech"})
	cred := body["provider"].(map[string]any)["id"].(string)
	pub := "/api/v1/public/" + code

	// Nothing is set yet: the page falls back to the browser's voice.
	_, info := e.do(t, "GET", pub, "", nil)
	if v := info["voice"].(map[string]any); v["tts"] != false || v["stt"] != false {
		t.Fatalf("voice before setup %v", info["voice"])
	}
	if resp, _ := e.do(t, "POST", pub+"/tts", "", map[string]string{"text": "hi"}); resp.StatusCode != 404 {
		t.Fatalf("tts without a model: %d", resp.StatusCode)
	}

	// Settings are checked.
	resp, body := e.do(t, "PUT", app+"/site", tok, map[string]any{"voice": map[string]any{"tts": map[string]any{"credential_id": "nope", "model": "tts-1"}}})
	if resp.StatusCode != 422 {
		t.Fatalf("foreign provider: %d %v", resp.StatusCode, body)
	}
	resp, _ = e.do(t, "PUT", app+"/site", tok, map[string]any{"voice": map[string]any{"tts": map[string]any{"credential_id": cred, "model": "tts-1", "format": "wav"}}})
	if resp.StatusCode != 422 {
		t.Fatalf("bad format: %d", resp.StatusCode)
	}
	resp, body = e.do(t, "PUT", app+"/site", tok, map[string]any{"read_aloud": true, "voice": map[string]any{
		"tts": map[string]any{"credential_id": cred, "model": "tts-1", "voice": "nova", "format": "opus"},
		"stt": map[string]any{"credential_id": cred, "model": "whisper-1"}}})
	if resp.StatusCode != 200 {
		t.Fatalf("save voice: %d %v", resp.StatusCode, body)
	}

	// Visitors learn only that the models exist, never which or where.
	_, info = e.do(t, "GET", pub, "", nil)
	raw, _ := json.Marshal(info)
	if v := info["voice"].(map[string]any); v["tts"] != true || v["stt"] != true || strings.Contains(string(raw), cred) || strings.Contains(string(raw), "whisper") {
		t.Fatalf("public info %s", raw)
	}

	// Read aloud.
	r, out := rawPost(t, e, pub+"/tts", "application/json", []byte(`{"text":"Привет, мир"}`))
	if r.StatusCode != 200 || string(out) != "ID3-fake-mp3" || r.Header.Get("Content-Type") != "audio/ogg" {
		t.Fatalf("tts: %d %q %q", r.StatusCode, out, r.Header.Get("Content-Type"))
	}
	if s := audio.speech; s["model"] != "tts-1" || s["voice"] != "nova" || s["response_format"] != "opus" || s["input"] != "Привет, мир" {
		t.Fatalf("provider got %v", s)
	}
	long, _ := json.Marshal(map[string]string{"text": strings.Repeat("я", 4001)})
	if r, _ = rawPost(t, e, pub+"/tts", "application/json", long); r.StatusCode != 413 {
		t.Fatalf("long text: %d", r.StatusCode)
	}
	if resp, _ = e.do(t, "POST", pub+"/tts", "", map[string]string{"text": "  "}); resp.StatusCode != 422 {
		t.Fatalf("empty text: %d", resp.StatusCode)
	}

	// Speech to text.
	r, out = rawPost(t, e, pub+"/stt?lang=ru", "audio/webm;codecs=opus", bytes.Repeat([]byte{1}, 2048))
	var got map[string]any
	_ = json.Unmarshal(out, &got)
	if r.StatusCode != 200 || got["text"] != "hello from the microphone" {
		t.Fatalf("stt: %d %s", r.StatusCode, out)
	}
	if u := audio.upload; u.model != "whisper-1" || u.file != "audio.webm" || u.ctype != "audio/webm" || u.size != 2048 || u.lang != "ru" {
		t.Fatalf("provider got %+v", u)
	}
	if r, _ = rawPost(t, e, pub+"/stt", "text/plain", []byte("x")); r.StatusCode != 415 {
		t.Fatalf("text upload: %d", r.StatusCode)
	}
	if r, _ = rawPost(t, e, pub+"/stt", "audio/webm", nil); r.StatusCode != 400 {
		t.Fatalf("empty recording: %d", r.StatusCode)
	}
	if r, _ = rawPost(t, e, pub+"/stt", "audio/webm", bytes.Repeat([]byte{1}, 10<<20+10)); r.StatusCode != 413 {
		t.Fatalf("big recording: %d", r.StatusCode)
	}

	// The spend shows up under the app, apart from chat.
	_, usage := e.do(t, "GET", orbit+"/usage", tok, nil)
	line := usage["by_assistant"].([]any)[0].(map[string]any)["by_source"].(map[string]any)["voice"].(map[string]any)
	if line["messages"].(float64) != 2 || line["tokens_in"].(float64) != 11+13 {
		t.Fatalf("voice usage %v", line)
	}

	// A spent budget stops speech like it stops chat.
	// Priced per million characters, a read-aloud costs money, and a spent
	// budget stops the next one like it stops chat.
	e.do(t, "PUT", orbit+"/prices", tok, map[string]any{"credential_id": cred, "model": "tts-1", "input": 10000, "output": 0})
	e.do(t, "PUT", orbit+"/budget", tok, map[string]any{"limit": 0.00002})
	if r, _ = rawPost(t, e, pub+"/tts", "application/json", []byte(`{"text":"ten chars."}`)); r.StatusCode != 200 {
		t.Fatalf("under budget: %d", r.StatusCode)
	}
	for _, path := range []string{"/tts", "/stt"} {
		ct, payload := "application/json", []byte(`{"text":"more"}`)
		if path == "/stt" {
			ct, payload = "audio/webm", []byte("x")
		}
		if r, _ = rawPost(t, e, pub+path, ct, payload); r.StatusCode != 402 {
			t.Fatalf("%s over budget: %d", path, r.StatusCode)
		}
	}
}

func TestPublicSpeechNeedsAccess(t *testing.T) {
	e := newEnv(t)
	tok, orbit, id, code := publishedAssistant(t, e)
	app := orbit + "/apps/" + id
	audio := newFakeAudio(t)
	_, body := e.do(t, "POST", orbit+"/providers", tok, map[string]string{"kind": "openai_compatible", "base_url": audio.URL, "api_key": "k", "name": "Speech"})
	cred := body["provider"].(map[string]any)["id"].(string)
	e.do(t, "PUT", app+"/site", tok, map[string]any{"access": "members", "voice": map[string]any{
		"tts": map[string]any{"credential_id": cred, "model": "tts-1"}, "stt": map[string]any{"credential_id": cred, "model": "w"}}})
	pub := "/api/v1/public/" + code
	if r, _ := rawPost(t, e, pub+"/tts", "application/json", []byte(`{"text":"hi"}`)); r.StatusCode != 401 {
		t.Fatalf("tts on a members page: %d", r.StatusCode)
	}
	if r, _ := rawPost(t, e, pub+"/stt", "audio/webm", []byte("x")); r.StatusCode != 401 {
		t.Fatalf("stt on a members page: %d", r.StatusCode)
	}
	// A member gets in with a token.
	r, out := rawPost(t, e, pub+"/tts", "application/json", []byte(`{"text":"hi"}`), "Authorization", "Bearer "+tok)
	if r.StatusCode != 200 || string(out) != "ID3-fake-mp3" || r.Header.Get("Content-Type") != "audio/mpeg" {
		t.Fatalf("member tts: %d %q", r.StatusCode, out)
	}
}

func TestPublicMCP(t *testing.T) {
	e := newEnv(t)
	tok, orbit, id, code := publishedAssistant(t, e)
	rpc := func(code, payload string) (*http.Response, map[string]any) {
		resp, out := rawPost(t, e, "/mcp/"+code, "application/json", []byte(payload))
		var m map[string]any
		_ = json.Unmarshal(out, &m)
		return resp, m
	}
	resp, out := rpc(code, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools, _ := out["result"].(map[string]any)["tools"].([]any)
	if resp.StatusCode != 200 || len(tools) != 1 || tools[0].(map[string]any)["name"] != "ask" {
		t.Fatalf("tools/list: %d %v", resp.StatusCode, out)
	}
	_, out = rpc(code, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ask","arguments":{"query":"hi"}}}`)
	res := out["result"].(map[string]any)
	if res["isError"] == true || res["content"].([]any)[0].(map[string]any)["text"] != "Hello" {
		t.Fatalf("tools/call: %v", out)
	}
	conv := res["structuredContent"].(map[string]any)["conversation_id"].(string)

	// The caller is the app's pseudonymous end user: the conversation is in
	// the app's logs under one name that is not the address, and the same
	// caller can continue it.
	_, out = rpc(code, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ask","arguments":{"query":"again","conversation_id":"`+conv+`"}}}`)
	if out["result"].(map[string]any)["isError"] == true {
		t.Fatalf("continue: %v", out)
	}
	_, logs := e.do(t, "GET", orbit+"/insights/logs", tok, nil)
	data := logs["data"].([]any)
	if len(data) != 2 {
		t.Fatalf("logs %v", logs)
	}
	if u := data[0].(map[string]any)["user"].(string); !strings.HasPrefix(u, "v:") || strings.Contains(u, "127.0.0.1") {
		t.Fatalf("end user %q", u)
	}

	// Unknown link, link turned off, members-only page.
	if resp, _ = rpc("nope", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); resp.StatusCode != 404 {
		t.Fatalf("unknown code: %d", resp.StatusCode)
	}
	e.do(t, "PUT", orbit+"/apps/"+id+"/site", tok, map[string]any{"access": "members"})
	if resp, _ = rpc(code, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); resp.StatusCode != 403 {
		t.Fatalf("members-only page: %d", resp.StatusCode)
	}
	e.do(t, "PUT", orbit+"/apps/"+id+"/site", tok, map[string]any{"access": "link"})
	e.do(t, "PUT", orbit+"/assistants/"+id+"/public", tok, map[string]any{"enabled": false})
	if resp, _ = rpc(code, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); resp.StatusCode != 404 {
		t.Fatalf("link off: %d", resp.StatusCode)
	}
}

func TestPublicMCPRateLimit(t *testing.T) {
	e := newEnv(t)
	_, _, _, code := publishedAssistant(t, e)
	limited := 0
	for i := 0; i < 40; i++ {
		resp, _ := rawPost(t, e, "/mcp/"+code, "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		if resp.StatusCode == 429 {
			limited++
		}
	}
	if limited == 0 {
		t.Fatal("public MCP must share the page's rate limit")
	}
}

func TestWidgetCORS(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.EmbedJS = map[string][]byte{"": []byte("/*widget*/"), "gzip": []byte("GZ")} })
	tok, orbit, id, code := publishedAssistant(t, e)
	app := orbit + "/apps/" + id
	pub := "/api/v1/public/" + code
	preflight := func(origin string) *http.Response {
		req, _ := http.NewRequest("OPTIONS", e.srv.URL+pub+"/chat", nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", "POST")
		req.Header.Set("Access-Control-Request-Headers", "content-type,x-mercury-visitor")
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	chat := func(origin string) (*http.Response, []byte) {
		return rawPost(t, e, pub+"/chat", "application/json", []byte(`{"query":"hi","stream":false}`), "Origin", origin)
	}

	// By default any site may use the public chat, with no credentials.
	resp := preflight("https://shop.example")
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "https://shop.example" ||
		resp.Header.Get("Access-Control-Allow-Credentials") != "" || strings.Contains(resp.Header.Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Fatalf("preflight: %d %v", resp.StatusCode, resp.Header)
	}
	r, out := chat("https://shop.example")
	if r.StatusCode != 200 || r.Header.Get("Access-Control-Allow-Origin") != "https://shop.example" || !strings.Contains(string(out), "Hello") ||
		!strings.Contains(r.Header.Get("Access-Control-Expose-Headers"), "X-Mercury-Visitor") {
		t.Fatalf("cross-site chat: %d %s %v", r.StatusCode, out, r.Header)
	}

	// With a list, only those sites.
	resp2, body := e.do(t, "PUT", app+"/site", tok, map[string]any{"embed_origins": []string{"https://Shop.example/", "https://shop.example", "ftp://x"}})
	if resp2.StatusCode != 422 {
		t.Fatalf("bad origin accepted: %d %v", resp2.StatusCode, body)
	}
	resp2, body = e.do(t, "PUT", app+"/site", tok, map[string]any{"embed_origins": []string{"https://Shop.example/", "https://shop.example"}})
	if resp2.StatusCode != 200 || len(body["embed_origins"].([]any)) != 1 {
		t.Fatalf("origins: %d %v", resp2.StatusCode, body)
	}
	if resp = preflight("https://evil.example"); resp.StatusCode != 403 || resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("foreign preflight: %d %v", resp.StatusCode, resp.Header)
	}
	if r, _ = chat("https://evil.example"); r.StatusCode != 403 || r.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("foreign chat: %d", r.StatusCode)
	}
	if r, _ = chat("https://shop.example"); r.StatusCode != 200 {
		t.Fatalf("listed site: %d", r.StatusCode)
	}

	// The console API never opens up.
	req, _ := http.NewRequest("OPTIONS", e.srv.URL+"/api/v1/orbits", nil)
	req.Header.Set("Origin", "https://shop.example")
	r2, _ := e.client.Do(req)
	r2.Body.Close()
	if r2.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("CORS leaked to the console API")
	}
	if r, _ = rawPost(t, e, "/api/v1/orbits", "application/json", []byte(`{"name":"x"}`), "Origin", "https://shop.example", "Authorization", "Bearer "+tok); r.StatusCode != 403 {
		t.Fatalf("console from a foreign site: %d", r.StatusCode)
	}

	// The widget script comes precompressed when built.
	req, _ = http.NewRequest("GET", e.srv.URL+"/embed.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	r3, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r3.Body)
	r3.Body.Close()
	if r3.Header.Get("Content-Encoding") != "gzip" || string(b) != "GZ" {
		t.Fatalf("embed.js: %v %q", r3.Header, b)
	}
}
