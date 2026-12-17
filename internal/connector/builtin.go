package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	_ "time/tzdata" // time zones on systems without a zoneinfo database (Windows, scratch images)

	"mercury/internal/library/extract"
)

// builtinConnector lists the tools that need no setup.
func builtinConnector() Connector {
	return Connector{
		ID:   Builtin,
		Kind: Builtin,
		Name: "Mercury",
		Tools: []Tool{
			{
				Name:        "current_time",
				Description: "Current date, time and weekday. Use it for questions about today, deadlines or time differences.",
				Schema: json.RawMessage(`{"type":"object","properties":{"timezone":{"type":"string",` +
					`"description":"IANA time zone such as Europe/Moscow or Asia/Tashkent; the server's zone when empty"}}}`),
				ReadOnly: true,
			},
			{
				Name: "calculator",
				Description: "Evaluates an arithmetic expression exactly. Use it for any calculation instead of doing math in your head. " +
					"Supports + - * / ^ %, parentheses, sqrt, abs, round, floor, ceil, ln, log10, sin, cos, tan, min, max, pow, pi and e.",
				Schema: json.RawMessage(`{"type":"object","properties":{"expression":{"type":"string",` +
					`"description":"for example (1250 * 12) / 7 or round(sqrt(2), 4)"}},"required":["expression"]}`),
				ReadOnly: true,
			},
			{
				Name:        "read_page",
				Description: "Downloads a public web page or document (HTML, PDF, Office, text) and returns its text.",
				Schema: json.RawMessage(`{"type":"object","properties":{"url":{"type":"string",` +
					`"description":"http or https address"}},"required":["url"]}`),
				ReadOnly: true,
			},
			{
				Name: "http_request",
				Description: "Sends an HTTP request to a public address and returns the status and body. " +
					"Use it for JSON APIs that need no key.",
				Schema: json.RawMessage(`{"type":"object","properties":{` +
					`"method":{"type":"string","enum":["GET","POST","PUT","PATCH","DELETE"]},` +
					`"url":{"type":"string"},` +
					`"headers":{"type":"object","additionalProperties":{"type":"string"}},` +
					`"body":{"type":"string","description":"request body, usually JSON"}},"required":["method","url"]}`),
			},
		},
	}
}

func (s *Service) runBuiltin(ctx context.Context, name string, raw json.RawMessage) (Output, error) {
	switch name {
	case "current_time":
		var a struct {
			Timezone string `json:"timezone"`
		}
		_ = json.Unmarshal(raw, &a)
		loc := time.Local
		if a.Timezone != "" {
			l, err := time.LoadLocation(a.Timezone)
			if err != nil {
				return Output{Text: "unknown time zone " + a.Timezone, IsError: true}, nil
			}
			loc = l
		}
		now := s.now().In(loc)
		return Output{Text: fmt.Sprintf("%s, %s (time zone %s, UTC%s)",
			now.Format("2006-01-02 15:04:05"), now.Weekday(), loc, now.Format("-07:00"))}, nil

	case "calculator":
		var a struct {
			Expression string `json:"expression"`
		}
		if err := json.Unmarshal(raw, &a); err != nil || strings.TrimSpace(a.Expression) == "" {
			return Output{Text: "give an expression", IsError: true}, nil
		}
		v, err := evaluate(a.Expression)
		if err != nil {
			return Output{Text: err.Error(), IsError: true}, nil
		}
		return Output{Text: formatNumber(v)}, nil

	case "read_page":
		var a struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(raw, &a)
		return s.readPage(ctx, a.URL)

	case "http_request":
		var a struct {
			Method  string            `json:"method"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
			Body    string            `json:"body"`
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return Output{Text: "arguments must be a JSON object", IsError: true}, nil
		}
		return s.httpRequest(ctx, a.Method, a.URL, a.Headers, a.Body)
	}
	return Output{Text: "unknown tool " + name, IsError: true}, nil
}

func publicURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, false
	}
	return u, true
}

func (s *Service) readPage(ctx context.Context, raw string) (Output, error) {
	u, ok := publicURL(raw)
	if !ok {
		return Output{Text: "give an http or https address", IsError: true}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Output{}, err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain,application/pdf;q=0.9,*/*;q=0.5")
	status, h, body, err := s.doPublic(req)
	if err != nil {
		return Output{}, err
	}
	if status >= 400 {
		return Output{Text: fmt.Sprintf("the page answered %d %s", status, http.StatusText(status)), IsError: true}, nil
	}
	// Name the download by its type, so the extractor picks the right parser.
	ct, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	name := "page.html"
	switch {
	case ct == "application/pdf":
		name = "page.pdf"
	case ct == "text/plain" || ct == "text/markdown":
		name = "page.txt"
	case ct == "text/csv":
		name = "page.csv"
	case strings.Contains(ct, "json"):
		return Output{Text: string(body)}, nil
	case strings.Contains(ct, "wordprocessingml"):
		name = "page.docx"
	case strings.Contains(ct, "spreadsheetml"):
		name = "page.xlsx"
	case strings.Contains(ct, "presentationml"):
		name = "page.pptx"
	case ct != "" && !strings.Contains(ct, "html") && !strings.HasPrefix(ct, "text/"):
		return Output{Text: "this address returns " + ct + ", which cannot be read as text", IsError: true}, nil
	}
	doc, err := extract.File(name, body)
	if err != nil && doc == nil {
		return Output{Text: "could not read the page: " + err.Error(), IsError: true}, nil
	}
	text := strings.TrimSpace(doc.Text())
	if text == "" {
		return Output{Text: "the page has no readable text (it may need JavaScript)", IsError: true}, nil
	}
	return Output{Text: text}, nil
}

func (s *Service) httpRequest(ctx context.Context, method, raw string, headers map[string]string, body string) (Output, error) {
	method = strings.ToUpper(strings.TrimSpace(method))
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		return Output{Text: "method is GET, POST, PUT, PATCH or DELETE", IsError: true}, nil
	}
	u, ok := publicURL(raw)
	if !ok {
		return Output{Text: "give an http or https address", IsError: true}, nil
	}
	var rd *bytes.Reader
	if body != "" {
		rd = bytes.NewReader([]byte(body))
	}
	var req *http.Request
	var err error
	if rd != nil {
		req, err = http.NewRequestWithContext(ctx, method, u.String(), rd)
	} else {
		req, err = http.NewRequestWithContext(ctx, method, u.String(), nil)
	}
	if err != nil {
		return Output{}, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if body != "" && req.Header.Get("Content-Type") == "" && json.Valid([]byte(body)) {
		req.Header.Set("Content-Type", "application/json")
	}
	status, _, respBody, err := s.doPublic(req)
	if err != nil {
		return Output{}, err
	}
	return Output{Text: fmt.Sprintf("HTTP %d\n%s", status, respBody), IsError: status >= 400}, nil
}
