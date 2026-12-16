package httpapi

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// embedJS is the built-in widget, used when the Preact widget (web/src/widget)
// has not been built into this binary. It is plain JavaScript and CSS with no
// dependencies (about 4 KB); the chat itself is the app's public page in a
// frame, so it stays isolated from the host page. It is the same thing the
// Preact widget does in data-mode="iframe".
//
//	<script src="https://mercury.example.com/embed.js" data-mercury="CODE"
//	        data-color="#4f46e5" data-icon="💬" data-label="Ask us" defer></script>
const embedJS = `(function () {
  var s = document.currentScript;
  if (!s || window.__mercuryEmbed) return;
  var code = s.getAttribute("data-mercury");
  if (!code) return;
  window.__mercuryEmbed = true;
  var origin = new URL(s.src, location.href).origin;
  var color = s.getAttribute("data-color") || "#4f46e5";
  var icon = s.getAttribute("data-icon") || "";
  var label = s.getAttribute("data-label") || "Chat";
  var side = s.getAttribute("data-position") === "left" ? "left" : "right";
  var css = ".mcy-btn{position:fixed;bottom:20px;" + side + ":20px;z-index:2147483000;width:56px;height:56px;border:0;border-radius:50%;" +
    "background:" + color + ";color:#fff;cursor:pointer;box-shadow:0 8px 24px rgba(0,0,0,.22);display:grid;place-items:center;" +
    "font:600 24px/1 system-ui,sans-serif;transition:transform .2s cubic-bezier(.2,.8,.2,1)}" +
    ".mcy-btn:hover{transform:scale(1.06)}.mcy-btn:focus-visible{outline:3px solid " + color + ";outline-offset:3px}" +
    ".mcy-btn svg{width:26px;height:26px}" +
    ".mcy-panel{position:fixed;bottom:88px;" + side + ":20px;z-index:2147483000;width:min(400px,calc(100vw - 40px));" +
    "height:min(640px,calc(100vh - 120px));border-radius:18px;overflow:hidden;background:#fff;" +
    "box-shadow:0 18px 60px rgba(0,0,0,.28);opacity:0;transform:translateY(12px) scale(.98);transform-origin:bottom " + side + ";" +
    "pointer-events:none;transition:opacity .18s ease,transform .22s cubic-bezier(.2,.8,.2,1)}" +
    ".mcy-panel.mcy-open{opacity:1;transform:none;pointer-events:auto}" +
    ".mcy-panel iframe{width:100%;height:100%;border:0;display:block}" +
    "@media (max-width:520px){.mcy-panel{inset:0;width:100%;height:100%;border-radius:0;bottom:0}.mcy-open~.mcy-btn{display:none}}" +
    "@media (prefers-reduced-motion:reduce){.mcy-btn,.mcy-panel{transition:none}}";
  var st = document.createElement("style");
  st.textContent = css;
  document.head.appendChild(st);
  var chat = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 12a8 8 0 0 1-11.6 7.1L4 20l1-4.6A8 8 0 1 1 21 12z"/></svg>';
  var close = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
  var panel = document.createElement("div");
  panel.className = "mcy-panel";
  panel.setAttribute("role", "dialog");
  panel.setAttribute("aria-label", label);
  var btn = document.createElement("button");
  btn.className = "mcy-btn";
  btn.type = "button";
  btn.setAttribute("aria-label", label);
  btn.setAttribute("aria-expanded", "false");
  var idle = icon ? "<span aria-hidden=\"true\">" + icon.replace(/[<>&"]/g, "") + "</span>" : chat;
  btn.innerHTML = idle;
  var open = false, frame = null;
  function toggle(v) {
    open = v;
    if (open && !frame) {
      frame = document.createElement("iframe");
      frame.title = label;
      frame.allow = "clipboard-write; microphone";
      frame.src = origin + "/c/" + encodeURIComponent(code) + "?embed=1";
      panel.appendChild(frame);
    }
    panel.classList.toggle("mcy-open", open);
    btn.innerHTML = open ? close : idle;
    btn.setAttribute("aria-expanded", String(open));
    if (open && frame) frame.focus();
  }
  btn.addEventListener("click", function () { toggle(!open); });
  document.addEventListener("keydown", function (e) { if (e.key === "Escape" && open) { toggle(false); btn.focus(); } });
  window.addEventListener("message", function (e) {
    if (e.origin === origin && e.data === "mercury:close") { toggle(false); btn.focus(); }
  });
  document.body.appendChild(panel);
  document.body.appendChild(btn);
})();
`

func (s *Server) embedScript(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/javascript; charset=utf-8")
	h.Set("Cache-Control", "public, max-age=3600")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	body := []byte(embedJS)
	if raw := s.d.EmbedJS[""]; len(raw) > 0 {
		body = raw
		h.Add("Vary", "Accept-Encoding")
		accept := r.Header.Get("Accept-Encoding")
		for _, enc := range []struct{ key, name string }{{"br", "br"}, {"gzip", "gzip"}} {
			if z := s.d.EmbedJS[enc.key]; len(z) > 0 && acceptsEncoding(accept, enc.name) {
				h.Set("Content-Encoding", enc.name)
				body = z
				break
			}
		}
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}

// acceptsEncoding reports whether an Accept-Encoding header allows coding:
// listed with a q above 0, or covered by a "*" that is not q=0.
func acceptsEncoding(header, coding string) bool {
	star, seen := false, false
	for _, part := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(part, ";")
		name = strings.ToLower(strings.TrimSpace(name))
		q := 1.0
		for _, p := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = f
				} else {
					q = 0
				}
			}
		}
		switch name {
		case coding:
			return q > 0
		case "*":
			star, seen = q > 0, true
		}
	}
	return seen && star
}

// framable reports pages other sites may show in a frame: public app pages.
func framable(path string) bool {
	return framablePath.MatchString(path)
}

// Only the page itself: /c/<code>. Anything deeper falls through to the
// console, which must never be framed.
var framablePath = regexp.MustCompile(`^/c/[A-Za-z0-9_-]+/?$`)
