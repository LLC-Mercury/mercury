package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Web search services. Their addresses are variables so tests can point them elsewhere.
var (
	tavilyURL = "https://api.tavily.com/search"
	braveURL  = "https://api.search.brave.com/res/v1/web/search"
)

var searchTool = Tool{
	Name:        "web_search",
	Title:       "Web search",
	Description: "Searches the internet and returns the top results with titles, addresses and snippets. Use it for recent events and facts you are not sure about.",
	Schema: json.RawMessage(`{"type":"object","properties":{` +
		`"query":{"type":"string","description":"what to look for"},` +
		`"max_results":{"type":"integer","minimum":1,"maximum":10,"description":"how many results, 5 by default"}},"required":["query"]}`),
	ReadOnly: true,
}

type hit struct {
	Title, URL, Snippet string
}

// checkSearch runs one small query to prove the key works.
func (s *Service) checkSearch(ctx context.Context, c *Connector) ([]Tool, error) {
	if _, err := s.query(ctx, c, "Mercury", 1); err != nil {
		return nil, err
	}
	return []Tool{searchTool}, nil
}

func (s *Service) search(ctx context.Context, c *Connector, raw json.RawMessage) (Output, error) {
	var a struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
	}
	_ = json.Unmarshal(raw, &a)
	if strings.TrimSpace(a.Query) == "" {
		return Output{Text: "give a query", IsError: true}, nil
	}
	n := a.MaxResults
	if n <= 0 || n > 10 {
		n = 5
	}
	hits, err := s.query(ctx, c, a.Query, n)
	if err != nil {
		return Output{}, err
	}
	if len(hits) == 0 {
		return Output{Text: "nothing found"}, nil
	}
	var b strings.Builder
	for i, h := range hits {
		fmt.Fprintf(&b, "[%d] %s\n%s\n%s\n\n", i+1, h.Title, h.URL, strings.TrimSpace(h.Snippet))
	}
	return Output{Text: strings.TrimSpace(b.String())}, nil
}

func (s *Service) query(ctx context.Context, c *Connector, q string, n int) ([]hit, error) {
	var req *http.Request
	var err error
	switch c.Config.Search {
	case "tavily":
		body, _ := json.Marshal(map[string]any{"query": q, "max_results": n, "search_depth": "basic"})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, tavilyURL, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+c.secret)
		}
	case "brave":
		u := braveURL + "?q=" + url.QueryEscape(q) + "&count=" + strconv.Itoa(n)
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err == nil {
			req.Header.Set("Accept", "application/json")
			req.Header.Set("X-Subscription-Token", c.secret)
		}
	default:
		return nil, fail("bad_config", "unknown search service %q", c.Config.Search)
	}
	if err != nil {
		return nil, err
	}
	status, _, body, err := s.doFor(c, req)
	if err != nil {
		return nil, reachFailure(err)
	}
	if status != http.StatusOK {
		return nil, httpFailure(status, body)
	}
	var hits []hit
	switch c.Config.Search {
	case "tavily":
		var out struct {
			Results []struct {
				Title   string `json:"title"`
				URL     string `json:"url"`
				Content string `json:"content"`
			} `json:"results"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, fail("server_error", "unexpected answer from the search service")
		}
		for _, r := range out.Results {
			hits = append(hits, hit{r.Title, r.URL, r.Content})
		}
	case "brave":
		var out struct {
			Web struct {
				Results []struct {
					Title       string `json:"title"`
					URL         string `json:"url"`
					Description string `json:"description"`
				} `json:"results"`
			} `json:"web"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, fail("server_error", "unexpected answer from the search service")
		}
		for _, r := range out.Web.Results {
			hits = append(hits, hit{r.Title, r.URL, stripTags(r.Description)})
		}
	}
	return hits, nil
}

// stripTags removes the <strong> marks Brave puts around matched words.
func stripTags(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return b.String()
}
