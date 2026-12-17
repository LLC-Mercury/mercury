package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// mercuryctl plugin debug: send a plugin build to a debug slot of an orbit,
// authenticated by a debug key (mdk-…) an admin made in the console. The build
// shows in the orbit's tool list marked as debug until the key is revoked or
// expires. With -watch the file is sent again whenever it changes (the file's
// modification time is polled; nothing else is needed).

const pluginUsage = `  plugin debug [-watch] [-manifest file.json] [-config name=value]... [-interval 1s] path/to/plugin.wasm
        Upload a plugin build to the orbit's debug slot (key: mdk-…, made by an
        admin under Plugins > Debugging). With -watch, upload again whenever the
        file changes; Ctrl+C ends it. -manifest sends a manifest when the module
        has no describe function. -config sets a plugin setting for the test.
`

type pluginOptions struct {
	url, key string
	watch    bool
	manifest string
	config   inputList
	interval time.Duration
	path     string
}

func parsePluginArgs(args []string, getenv func(string) string, global *options) (*pluginOptions, error) {
	if len(args) == 0 || args[0] != "debug" {
		return nil, &usageError{`plugin takes a subcommand: "plugin debug"`}
	}
	o := &pluginOptions{url: global.url, key: global.key}
	fs := flag.NewFlagSet("plugin debug", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.url, "url", o.url, "server address")
	fs.StringVar(&o.key, "key", o.key, "debug key")
	fs.BoolVar(&o.watch, "watch", false, "upload again when the file changes")
	fs.StringVar(&o.manifest, "manifest", "", "manifest file")
	fs.Var(&o.config, "config", "plugin setting name=value (repeatable)")
	fs.DurationVar(&o.interval, "interval", time.Second, "how often -watch looks at the file")
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return nil, &usageError{err.Error()}
	}
	if o.url == "" {
		o.url = getenv("MERCURY_URL")
	}
	if o.key == "" {
		o.key = firstNonEmptyStr(getenv("MERCURY_DEBUG_KEY"), getenv("MERCURY_KEY"))
	}
	o.url = strings.TrimRight(strings.TrimSpace(o.url), "/")
	o.key = strings.TrimSpace(o.key)
	switch {
	case o.url == "":
		return nil, &usageError{"no server address: pass -url or set MERCURY_URL"}
	case !strings.HasPrefix(o.url, "http://") && !strings.HasPrefix(o.url, "https://"):
		return nil, &usageError{"the server address must start with http:// or https://"}
	case o.key == "":
		return nil, &usageError{"no debug key: pass -key or set MERCURY_DEBUG_KEY"}
	case !strings.HasPrefix(o.key, "mdk-"):
		return nil, &usageError{"a debug key starts with mdk- (an admin makes one in the console under Plugins > Debugging)"}
	case len(pos) != 1:
		return nil, &usageError{"plugin debug takes the path of one .wasm file"}
	case o.interval < 10*time.Millisecond:
		return nil, &usageError{"-interval is at least 10ms"}
	}
	o.path = pos[0]
	return o, nil
}

func firstNonEmptyStr(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}

type debugAnswer struct {
	ConnectorID string   `json:"connector_id"`
	Name        string   `json:"name"`
	SHA256      string   `json:"sha256"`
	Size        int64    `json:"size"`
	Replaced    bool     `json:"replaced"`
	Tools       []string `json:"tools"`
	ExpiresAt   string   `json:"expires_at"`
}

// uploadDebug sends the build once.
func (c *client) uploadDebug(ctx context.Context, o *pluginOptions, wasm []byte) (*debugAnswer, error) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, err := mw.CreateFormFile("file", filepath.Base(o.path))
	if err != nil {
		return nil, err
	}
	_, _ = fw.Write(wasm)
	if o.manifest != "" {
		m, err := os.ReadFile(o.manifest)
		if err != nil {
			return nil, err
		}
		if err := mw.WriteField("manifest", string(m)); err != nil {
			return nil, err
		}
	}
	if len(o.config) > 0 {
		cfg := map[string]string{}
		for _, kv := range o.config {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return nil, &usageError{fmt.Sprintf("bad -config %q: use name=value", kv)}
			}
			cfg[k] = v
		}
		j, _ := json.Marshal(cfg)
		_ = mw.WriteField("config", string(j))
	}
	_ = mw.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/v1/plugin-debug/upload", &b)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("User-Agent", "mercuryctl/"+version)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var env struct {
			Error *apiError `json:"error"`
		}
		e := &apiError{}
		if json.Unmarshal(raw, &env) == nil && env.Error != nil && env.Error.Code != "" {
			e = env.Error
		} else {
			e.Code, e.Message = fmt.Sprintf("http_%d", resp.StatusCode), strings.TrimSpace(string(raw))
		}
		e.Status, e.RetryAfter = resp.StatusCode, resp.Header.Get("Retry-After")
		return nil, e
	}
	var out debugAnswer
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("unexpected answer from the server: %w", err)
	}
	return &out, nil
}

func printDebugAnswer(w io.Writer, a *debugAnswer) {
	verb := "uploaded"
	if a.Replaced {
		verb = "replaced"
	}
	sha := a.SHA256
	if len(sha) > 8 {
		sha = sha[:8]
	}
	_, _ = fmt.Fprintf(w, "%s %s (%s, %d bytes); tools: %s; debug key expires %s\n", verb, a.Name, sha, a.Size, strings.Join(a.Tools, ", "), a.ExpiresAt)
}

// stableRead waits until the file stops changing, then reads it: a build that
// is still being written is not uploaded half done.
func stableRead(ctx context.Context, path string, settle time.Duration) ([]byte, os.FileInfo, error) {
	for i := 0; ; i++ {
		before, err := os.Stat(path)
		if err != nil {
			return nil, nil, err
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(settle):
		}
		after, err := os.Stat(path)
		if err != nil {
			return nil, nil, err
		}
		if after.ModTime().Equal(before.ModTime()) && after.Size() == before.Size() || i >= 10 {
			data, err := os.ReadFile(path) //nolint:gosec // path comes from the operator's command line
			return data, after, err
		}
	}
}

func runPluginDebug(ctx context.Context, o *pluginOptions, stdout, stderr io.Writer) int {
	c := &client{base: o.url, key: o.key, http: &http.Client{Timeout: 2 * time.Minute}}
	settle := 100 * time.Millisecond
	if o.interval < settle {
		settle = o.interval
	}
	data, info, err := stableRead(ctx, o.path, 0)
	if err != nil {
		return reportErr(stderr, err)
	}
	send := func(data []byte) error {
		a, err := c.uploadDebug(ctx, o, data)
		if err != nil {
			return err
		}
		printDebugAnswer(stdout, a)
		return nil
	}
	if err := send(data); err != nil {
		var ue *usageError
		if errors.As(err, &ue) {
			_, _ = fmt.Fprintf(stderr, "mercuryctl: %v\n", err)
			return exitUsage
		}
		return reportErr(stderr, err)
	}
	if !o.watch {
		return exitOK
	}
	_, _ = fmt.Fprintf(stderr, "watching %s (Ctrl+C to stop)\n", o.path)
	last := info
	tick := time.NewTicker(o.interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return exitOK
		case <-tick.C:
		}
		now, err := os.Stat(o.path)
		if err != nil {
			continue // the build tool may be replacing the file
		}
		if now.ModTime().Equal(last.ModTime()) && now.Size() == last.Size() {
			continue
		}
		data, info, err := stableRead(ctx, o.path, settle)
		if err != nil {
			if ctx.Err() != nil {
				return exitOK
			}
			_, _ = fmt.Fprintf(stderr, "mercuryctl: %v\n", err)
			continue
		}
		last = info
		if err := send(data); err != nil {
			if ctx.Err() != nil {
				return exitOK
			}
			_, _ = fmt.Fprintf(stderr, "mercuryctl: %v\n", err)
			var ae *apiError
			if errors.As(err, &ae) && (ae.Status == 401 || ae.Status == 403) {
				return exitAPI // the key is gone: watching on would only repeat the error
			}
		}
	}
}
