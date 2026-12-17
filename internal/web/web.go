// Package web serves the console SPA embedded into the binary.
package web

import (
	"bytes"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed all:dist
var dist embed.FS

const fallbackHTML = `<!doctype html><html lang="ru"><meta charset="utf-8"><title>Mercury</title>
<body style="font-family:system-ui;background:#0b0d12;color:#e7e9ee;display:grid;place-items:center;height:100vh;margin:0">
<div><h1>Mercury API is running</h1><p>The console is not built. Run <code>npm run build</code> in <code>web/</code>, then rebuild the binary.</p></div>`

// Handler serves static files, falling back to index.html for client-side routes.
// Precompressed .br / .gz siblings are served when the client accepts them.
func Handler() http.Handler {
	sub, _ := fs.Sub(dist, "dist")
	index, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		index = []byte(fallbackHTML)
	}
	started := time.Now()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" || name == "index.html" || !fileExists(sub, name) {
			if path.Ext(name) != "" && name != "index.html" {
				http.NotFound(w, r) // a missing asset, not a route
				return
			}
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			http.ServeContent(w, r, "index.html", started, bytes.NewReader(index))
			return
		}
		if strings.HasPrefix(name, "assets/") {
			// Vite puts a content hash in every asset name.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		accept := r.Header.Get("Accept-Encoding")
		for _, enc := range []struct{ ext, name string }{{".br", "br"}, {".gz", "gzip"}} {
			if strings.Contains(accept, enc.name) && fileExists(sub, name+enc.ext) {
				data, err := fs.ReadFile(sub, name+enc.ext)
				if err == nil {
					w.Header().Set("Content-Encoding", enc.name)
					w.Header().Add("Vary", "Accept-Encoding")
					if ct := contentType(name); ct != "" {
						w.Header().Set("Content-Type", ct)
					}
					http.ServeContent(w, r, name, started, bytes.NewReader(data))
					return
				}
			}
		}
		http.ServeFileFS(w, r, sub, name) //nolint:gosec // name is a cleaned path inside the embedded console
	})
}

func fileExists(fsys fs.FS, name string) bool {
	st, err := fs.Stat(fsys, name)
	return err == nil && !st.IsDir()
}

func contentType(name string) string {
	switch path.Ext(name) {
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".json":
		return "application/json"
	case ".html":
		return "text/html; charset=utf-8"
	case ".wasm":
		return "application/wasm"
	}
	return ""
}
