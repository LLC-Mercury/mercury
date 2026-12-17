package library

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"mercury/internal/egress"
)

// Notion API limits we keep to.
const (
	notionVersion   = "2022-06-28"
	notionMaxPages  = 1000
	notionMaxSearch = 50 // search requests (100 objects each) per sync
	notionMaxDBRuns = 10 // query requests per database
	notionMaxBlocks = 10000
	notionMaxDepth  = 8
	notionBodyLimit = 10 << 20
)

type notionClient struct {
	base, token string
	http        *http.Client
	pace        *pacer
	beat        func(context.Context) error // called before each request; may be nil
}

// notion is a client for one token. Notion allows about three requests a
// second; a source stays under that.
func (s *Service) notion(token string) *notionClient {
	return &notionClient{base: s.src.NotionURL, token: token, http: s.src.Client, pace: &pacer{interval: s.src.Interval * 2 / 3}}
}

var hex32 = regexp.MustCompile(`([0-9a-fA-F]{32})$`)

// notionID takes a page id out of an id or a Notion link.
func notionID(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		s = u.Path
	}
	s, _, _ = strings.Cut(s, "?")
	s, _, _ = strings.Cut(s, "#")
	s = strings.TrimRight(s, "/")
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		s = s[i+1:]
	}
	m := hex32.FindString(strings.ReplaceAll(s, "-", ""))
	if m == "" {
		return "", false
	}
	m = strings.ToLower(m)
	return m[:8] + "-" + m[8:12] + "-" + m[12:16] + "-" + m[16:20] + "-" + m[20:], true
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// notShared explains a 404: Notion answers so for pages that exist but
// are not shared with the integration.
func notShared(what string) *SourceError {
	return &SourceError{Code: "notion_not_shared", Message: "Notion cannot find " + what +
		": share the page with the integration (open the page in Notion, choose ••• → Connections and add the integration)"}
}

// call sends one request. It waits out 429 (Retry-After) and retries
// server errors a few times.
func (n *notionClient) call(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	for attempt := 0; ; attempt++ {
		if n.beat != nil {
			if err := n.beat(ctx); err != nil {
				return err
			}
		}
		if err := n.pace.wait(ctx); err != nil {
			return err
		}
		status, data, err := n.once(ctx, method, path, payload)
		if err != nil {
			switch {
			case ctx.Err() != nil:
				return ctx.Err()
			case egress.IsBlocked(err):
				return errBlockedPrivate
			case attempt < 2:
				if err := sleepCtx(ctx, time.Second<<attempt); err != nil {
					return err
				}
				continue
			}
			return &SourceError{Code: "notion_unreachable", Message: "could not reach Notion: " + err.Error()}
		}
		switch {
		case status == http.StatusOK:
			if err := json.Unmarshal(data, out); err != nil {
				return &SourceError{Code: "notion_error", Message: "Notion sent an answer that is not JSON"}
			}
			return nil
		case status == http.StatusTooManyRequests:
			if attempt >= 5 {
				return &SourceError{Code: "notion_rate_limited", Message: "Notion keeps asking to slow down; try again later"}
			}
			if err := sleepCtx(ctx, data2wait(data)); err != nil {
				return err
			}
			continue
		case status == http.StatusUnauthorized:
			return &SourceError{Code: "notion_unauthorized",
				Message: "Notion did not accept the token: copy the whole Internal Integration Secret of the integration again"}
		case status == http.StatusForbidden:
			return &SourceError{Code: "notion_forbidden",
				Message: "the integration may not read content: turn on «Read content» in its capabilities"}
		case status == http.StatusNotFound:
			return notShared(notionWhat(path))
		case status >= 500 && attempt < 2:
			if err := sleepCtx(ctx, time.Second<<attempt); err != nil {
				return err
			}
			continue
		}
		var e struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		msg := e.Message
		if msg == "" {
			msg = fmt.Sprintf("Notion answered %d", status)
		}
		code := "notion_error"
		if status >= 500 {
			code = "notion_unavailable"
		}
		return &SourceError{Code: code, Message: msg}
	}
}

// retryAfter is read by once into the body slot of a 429 answer.
func data2wait(data []byte) time.Duration {
	if s, ok := strings.CutPrefix(string(data), "retry-after:"); ok {
		if v, err := strconv.Atoi(s); err == nil {
			return time.Duration(min(max(v, 0), 60)) * time.Second
		}
	}
	return 2 * time.Second
}

func (n *notionClient) once(ctx context.Context, method, path string, payload []byte) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, n.base+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+n.token)
	req.Header.Set("Notion-Version", notionVersion)
	req.Header.Set("User-Agent", crawlAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := n.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusTooManyRequests {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return resp.StatusCode, []byte("retry-after:" + strings.TrimSpace(resp.Header.Get("Retry-After"))), nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, notionBodyLimit))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, data, nil
}

func notionWhat(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, p := range parts {
		if len(p) >= 32 && i > 0 {
			id := strings.SplitN(p, "?", 2)[0]
			switch parts[i-1] {
			case "pages":
				return "page " + id
			case "databases":
				return "database " + id
			case "blocks":
				return "block " + id
			}
		}
	}
	return "this object"
}

// --- objects ---

type notionRich struct {
	PlainText string `json:"plain_text"`
}

func richText(r []notionRich) string {
	var b strings.Builder
	for _, x := range r {
		b.WriteString(x.PlainText)
	}
	return b.String()
}

type notionParent struct {
	Type       string `json:"type"`
	PageID     string `json:"page_id"`
	DatabaseID string `json:"database_id"`
	BlockID    string `json:"block_id"`
}

func (p notionParent) id() string {
	switch p.Type {
	case "page_id":
		return p.PageID
	case "database_id":
		return p.DatabaseID
	case "block_id":
		return p.BlockID
	}
	return ""
}

// notionObject is a page or a database.
type notionObject struct {
	Object     string                     `json:"object"`
	ID         string                     `json:"id"`
	URL        string                     `json:"url"`
	LastEdited string                     `json:"last_edited_time"`
	Archived   bool                       `json:"archived"`
	InTrash    bool                       `json:"in_trash"`
	Parent     notionParent               `json:"parent"`
	Properties map[string]json.RawMessage `json:"properties"`
	Title      []notionRich               `json:"title"` // databases
}

type notionList struct {
	Results    []json.RawMessage `json:"results"`
	HasMore    bool              `json:"has_more"`
	NextCursor string            `json:"next_cursor"`
}

type notionProp struct {
	Type     string       `json:"type"`
	Title    []notionRich `json:"title"`
	RichText []notionRich `json:"rich_text"`
	Select   *struct {
		Name string `json:"name"`
	} `json:"select"`
	Status *struct {
		Name string `json:"name"`
	} `json:"status"`
	MultiSelect []struct {
		Name string `json:"name"`
	} `json:"multi_select"`
	Number      *float64 `json:"number"`
	Checkbox    *bool    `json:"checkbox"`
	URL         *string  `json:"url"`
	Email       *string  `json:"email"`
	PhoneNumber *string  `json:"phone_number"`
	Date        *struct {
		Start string  `json:"start"`
		End   *string `json:"end"`
	} `json:"date"`
	People []struct {
		Name string `json:"name"`
	} `json:"people"`
	Formula *struct {
		Type    string   `json:"type"`
		String  *string  `json:"string"`
		Number  *float64 `json:"number"`
		Boolean *bool    `json:"boolean"`
	} `json:"formula"`
}

func (p notionProp) text() string {
	names := func(list []struct {
		Name string `json:"name"`
	}) string {
		var out []string
		for _, x := range list {
			out = append(out, x.Name)
		}
		return strings.Join(out, ", ")
	}
	switch p.Type {
	case "title":
		return richText(p.Title)
	case "rich_text":
		return richText(p.RichText)
	case "select":
		if p.Select != nil {
			return p.Select.Name
		}
	case "status":
		if p.Status != nil {
			return p.Status.Name
		}
	case "multi_select":
		return names(p.MultiSelect)
	case "people":
		return names(p.People)
	case "number":
		if p.Number != nil {
			return strconv.FormatFloat(*p.Number, 'f', -1, 64)
		}
	case "checkbox":
		if p.Checkbox != nil && *p.Checkbox {
			return "✓"
		}
	case "url":
		if p.URL != nil {
			return *p.URL
		}
	case "email":
		if p.Email != nil {
			return *p.Email
		}
	case "phone_number":
		if p.PhoneNumber != nil {
			return *p.PhoneNumber
		}
	case "date":
		if p.Date != nil {
			if p.Date.End != nil && *p.Date.End != "" {
				return p.Date.Start + " — " + *p.Date.End
			}
			return p.Date.Start
		}
	case "formula":
		if f := p.Formula; f != nil {
			switch {
			case f.String != nil:
				return *f.String
			case f.Number != nil:
				return strconv.FormatFloat(*f.Number, 'f', -1, 64)
			case f.Boolean != nil && *f.Boolean:
				return "✓"
			}
		}
	}
	return ""
}

func (o *notionObject) props() map[string]notionProp {
	out := map[string]notionProp{}
	if o.Object != "page" {
		return out
	}
	for k, raw := range o.Properties {
		var p notionProp
		if json.Unmarshal(raw, &p) == nil {
			out[k] = p
		}
	}
	return out
}

func (o *notionObject) title() string {
	if o.Object == "database" {
		return clipTitle(richText(o.Title))
	}
	for _, p := range o.props() {
		if p.Type == "title" {
			return clipTitle(richText(p.Title))
		}
	}
	return ""
}

func (o *notionObject) gone() bool { return o.Archived || o.InTrash }

// --- reading ---

// workspace checks the token and returns the workspace name.
func (n *notionClient) workspace(ctx context.Context) (string, error) {
	var me struct {
		Name string `json:"name"`
		Bot  struct {
			WorkspaceName string `json:"workspace_name"`
		} `json:"bot"`
	}
	if err := n.call(ctx, http.MethodGet, "/v1/users/me", nil, &me); err != nil {
		return "", err
	}
	return clipTitle(cmp(me.Bot.WorkspaceName, me.Name)), nil
}

func decodeObjects(list notionList) []notionObject {
	var out []notionObject
	for _, raw := range list.Results {
		var o notionObject
		if json.Unmarshal(raw, &o) == nil && o.ID != "" {
			out = append(out, o)
		}
	}
	return out
}

// search lists pages and databases the integration can read.
func (n *notionClient) search(ctx context.Context, onlyPages bool, limit int) ([]notionObject, error) {
	var out []notionObject
	cursor := ""
	for i := 0; i < notionMaxSearch && len(out) < limit; i++ {
		body := map[string]any{"page_size": min(100, limit-len(out))}
		if onlyPages {
			body["filter"] = map[string]string{"property": "object", "value": "page"}
		}
		if cursor != "" {
			body["start_cursor"] = cursor
		}
		var list notionList
		if err := n.call(ctx, http.MethodPost, "/v1/search", body, &list); err != nil {
			return nil, err
		}
		out = append(out, decodeObjects(list)...)
		if !list.HasMore || list.NextCursor == "" {
			break
		}
		cursor = list.NextCursor
	}
	return out, nil
}

// queryDatabase lists the pages (rows) of a database.
func (n *notionClient) queryDatabase(ctx context.Context, id string) ([]notionObject, error) {
	var out []notionObject
	cursor := ""
	for i := 0; i < notionMaxDBRuns; i++ {
		body := map[string]any{"page_size": 100}
		if cursor != "" {
			body["start_cursor"] = cursor
		}
		var list notionList
		if err := n.call(ctx, http.MethodPost, "/v1/databases/"+id+"/query", body, &list); err != nil {
			return nil, err
		}
		out = append(out, decodeObjects(list)...)
		if !list.HasMore || list.NextCursor == "" {
			break
		}
		cursor = list.NextCursor
	}
	return out, nil
}

// collect lists the pages a sync reads: every shared page, or the given
// root pages and everything under them. Database rows are pages too.
func (n *notionClient) collect(ctx context.Context, cfg NotionConfig) ([]notionObject, error) {
	all, err := n.search(ctx, false, notionMaxSearch*100)
	if err != nil {
		return nil, err
	}
	byID := map[string]*notionObject{}
	var order []string
	add := func(o notionObject) {
		if _, ok := byID[o.ID]; !ok {
			order = append(order, o.ID)
		}
		byID[o.ID] = &o
	}
	for _, o := range all {
		add(o)
	}
	roots := map[string]bool{}
	for _, id := range cfg.RootPages {
		roots[id] = true
		if _, ok := byID[id]; ok {
			continue
		}
		// search may not have caught up with a newly shared page
		var o notionObject
		err := n.call(ctx, http.MethodGet, "/v1/pages/"+id, nil, &o)
		var se *SourceError
		if errors.As(err, &se) && se.Code == "notion_not_shared" {
			err = n.call(ctx, http.MethodGet, "/v1/databases/"+id, nil, &o)
			if errors.As(err, &se) && se.Code == "notion_not_shared" {
				return nil, notShared("page " + id)
			}
		}
		if err != nil {
			return nil, err
		}
		add(o)
	}
	inScope := func(string) bool { return true }
	if len(roots) > 0 {
		blockParent := map[string]string{}
		memo := map[string]bool{}
		inScope = func(id string) bool {
			var path []string
			result := false
			for hops := 0; id != "" && hops < 30; hops++ {
				if v, ok := memo[id]; ok {
					result = v
					break
				}
				path = append(path, id)
				if roots[id] {
					result = true
					break
				}
				if o, ok := byID[id]; ok {
					id = o.Parent.id()
					continue
				}
				// a block between a page and its child (columns, toggles)
				p, ok := blockParent[id]
				if !ok {
					var b struct {
						Parent notionParent `json:"parent"`
					}
					if err := n.call(ctx, http.MethodGet, "/v1/blocks/"+id, nil, &b); err == nil {
						p = b.Parent.id()
					}
					blockParent[id] = p
				}
				id = p
			}
			for _, x := range path {
				memo[x] = result
			}
			return result
		}
	}
	var pages []notionObject
	seen := map[string]bool{}
	take := func(o *notionObject) {
		if !seen[o.ID] && !o.gone() && len(pages) < notionMaxPages {
			seen[o.ID] = true
			pages = append(pages, *o)
		}
	}
	for _, id := range order {
		o := byID[id]
		if o.gone() || !inScope(o.ID) {
			continue
		}
		switch o.Object {
		case "page":
			take(o)
		case "database":
			rows, err := n.queryDatabase(ctx, o.ID)
			if err != nil {
				var se *SourceError
				if errors.As(err, &se) && se.Code == "notion_not_shared" {
					continue
				}
				return nil, err
			}
			for i := range rows {
				take(&rows[i])
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return pages, nil
}

type notionBlock struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	HasChildren bool   `json:"has_children"`
	body        notionBlockBody
}

type notionBlockBody struct {
	RichText        []notionRich   `json:"rich_text"`
	Caption         []notionRich   `json:"caption"`
	Checked         bool           `json:"checked"`
	Language        string         `json:"language"`
	Title           string         `json:"title"`
	URL             string         `json:"url"`
	Expression      string         `json:"expression"`
	Cells           [][]notionRich `json:"cells"`
	HasColumnHeader bool           `json:"has_column_header"`
	Icon            *struct {
		Emoji string `json:"emoji"`
	} `json:"icon"`
}

func (n *notionClient) children(ctx context.Context, id string, budget *int) ([]notionBlock, error) {
	var out []notionBlock
	cursor := ""
	for *budget > 0 {
		path := "/v1/blocks/" + id + "/children?page_size=100"
		if cursor != "" {
			path += "&start_cursor=" + url.QueryEscape(cursor)
		}
		var list notionList
		if err := n.call(ctx, http.MethodGet, path, nil, &list); err != nil {
			return nil, err
		}
		for _, raw := range list.Results {
			var b notionBlock
			if json.Unmarshal(raw, &b) != nil {
				continue
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &fields) == nil {
				_ = json.Unmarshal(fields[b.Type], &b.body)
			}
			out = append(out, b)
			*budget--
		}
		if !list.HasMore || list.NextCursor == "" {
			break
		}
		cursor = list.NextCursor
	}
	return out, nil
}

// pageText is a page as Markdown-like text: database properties first,
// then the blocks.
func (n *notionClient) pageText(ctx context.Context, o *notionObject) (string, error) {
	var b strings.Builder
	if o.Parent.Type == "database_id" {
		props := o.props()
		names := make([]string, 0, len(props))
		for name := range props {
			names = append(names, name)
		}
		sort.Strings(names) // the same text every time, so the hash only moves on edits
		for _, name := range names {
			p := props[name]
			if p.Type == "title" {
				continue
			}
			if v := strings.TrimSpace(p.text()); v != "" {
				b.WriteString(name + ": " + v + "\n")
			}
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
	}
	budget := notionMaxBlocks
	if err := n.writeBlocks(ctx, &b, o.ID, "", 0, &budget); err != nil {
		return "", err
	}
	return tidyNotion(b.String()), nil
}

func (n *notionClient) writeBlocks(ctx context.Context, b *strings.Builder, id, indent string, depth int, budget *int) error {
	blocks, err := n.children(ctx, id, budget)
	if err != nil {
		return err
	}
	num := 0
	for _, bl := range blocks {
		if b.Len() > maxPageText {
			return nil
		}
		text := richText(bl.body.RichText)
		if bl.Type == "numbered_list_item" {
			num++
		} else {
			num = 0
		}
		nested := indent
		switch bl.Type {
		case "paragraph":
			b.WriteString(indent + text + "\n\n")
		case "heading_1", "heading_2", "heading_3":
			b.WriteString(strings.Repeat("#", int(bl.Type[8]-'0')) + " " + text + "\n\n")
		case "bulleted_list_item":
			b.WriteString(indent + "- " + text + "\n")
			nested = indent + "  "
		case "numbered_list_item":
			b.WriteString(indent + strconv.Itoa(num) + ". " + text + "\n")
			nested = indent + "   "
		case "to_do":
			mark := "[ ]"
			if bl.body.Checked {
				mark = "[x]"
			}
			b.WriteString(indent + "- " + mark + " " + text + "\n")
			nested = indent + "  "
		case "toggle":
			b.WriteString(indent + "- " + text + "\n")
			nested = indent + "  "
		case "quote":
			b.WriteString(indent + "> " + text + "\n\n")
		case "callout":
			icon := ""
			if bl.body.Icon != nil && bl.body.Icon.Emoji != "" {
				icon = bl.body.Icon.Emoji + " "
			}
			b.WriteString(indent + "> " + icon + text + "\n\n")
		case "code":
			b.WriteString("```" + bl.body.Language + "\n" + text + "\n```\n\n")
		case "equation":
			b.WriteString(indent + bl.body.Expression + "\n\n")
		case "divider":
			b.WriteString("---\n\n")
		case "child_page", "child_database":
			// a page of its own (databases: their rows are pages)
			if bl.body.Title != "" {
				b.WriteString(indent + "→ " + bl.body.Title + "\n\n")
			}
			continue
		case "bookmark", "embed", "link_preview":
			if c := richText(bl.body.Caption); c != "" {
				b.WriteString(indent + c + " " + bl.body.URL + "\n\n")
			} else if bl.body.URL != "" {
				b.WriteString(indent + bl.body.URL + "\n\n")
			}
		case "image", "video", "file", "pdf", "audio":
			if c := richText(bl.body.Caption); c != "" {
				b.WriteString(indent + c + "\n\n")
			}
		case "table":
			if bl.HasChildren && depth < notionMaxDepth {
				rows, err := n.children(ctx, bl.ID, budget)
				if err != nil {
					return err
				}
				for i, r := range rows {
					cells := make([]string, len(r.body.Cells))
					for j, c := range r.body.Cells {
						cells[j] = strings.ReplaceAll(richText(c), "\n", " ")
					}
					b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
					if i == 0 && bl.body.HasColumnHeader {
						b.WriteString("|" + strings.Repeat(" --- |", len(cells)) + "\n")
					}
				}
				b.WriteString("\n")
			}
			continue
		}
		if bl.HasChildren && depth < notionMaxDepth && *budget > 0 {
			if err := n.writeBlocks(ctx, b, bl.ID, nested, depth+1, budget); err != nil {
				return err
			}
			if nested != indent {
				b.WriteString("\n")
			}
		}
	}
	return nil
}

var manyBlank = regexp.MustCompile(`\n{3,}`)

func tidyNotion(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimSpace(manyBlank.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

// preview checks the token and lists up to limit pages it can read.
func (n *notionClient) preview(ctx context.Context, cfg NotionConfig, limit int) (*SourcePreview, error) {
	ws, err := n.workspace(ctx)
	if err != nil {
		return nil, err
	}
	out := &SourcePreview{Kind: "notion", Workspace: ws, Pages: []NotionPage{}}
	var list []notionObject
	if len(cfg.RootPages) > 0 {
		for _, id := range cfg.RootPages[:min(len(cfg.RootPages), limit)] {
			var o notionObject
			err := n.call(ctx, http.MethodGet, "/v1/pages/"+id, nil, &o)
			var se *SourceError
			if errors.As(err, &se) && se.Code == "notion_not_shared" {
				err = n.call(ctx, http.MethodGet, "/v1/databases/"+id, nil, &o)
				if errors.As(err, &se) && se.Code == "notion_not_shared" {
					return nil, notShared("page " + id)
				}
			}
			if err != nil {
				return nil, err
			}
			list = append(list, o)
		}
	} else if list, err = n.search(ctx, true, limit); err != nil {
		return nil, err
	}
	for _, o := range list {
		if o.gone() {
			continue
		}
		out.Pages = append(out.Pages, NotionPage{ID: o.ID, Title: cmp(o.title(), "Untitled"), URL: o.URL})
	}
	return out, nil
}

// syncNotion reads the pages and saves them; pages whose last_edited_time
// did not change since the last sync are not fetched again.
func (s *Service) syncNotion(ctx context.Context, run *syncRun) error {
	var cfg NotionConfig
	_ = json.Unmarshal(run.src.Config, &cfg)
	token, err := s.token(ctx, run.src)
	if err != nil {
		return err
	}
	n := s.notion(token)
	n.beat = run.heartbeat
	pages, err := n.collect(ctx, cfg)
	if err != nil {
		return err
	}
	for i := range pages {
		p := &pages[i]
		if k, ok := run.known[p.ID]; ok && k.edited != "" && k.edited == p.LastEdited && k.hash != "" {
			if err := run.keep(ctx, p.ID); err != nil {
				return err
			}
			continue
		}
		text, err := n.pageText(ctx, p)
		if err != nil {
			var se *SourceError
			switch {
			case ctx.Err() != nil:
				return ctx.Err()
			case errors.As(err, &se) && se.Code == "notion_not_shared":
				continue // unshared or deleted meanwhile: removed at the end
			case errors.As(err, &se) && (se.Code == "notion_unauthorized" || se.Code == "notion_forbidden" || se.Code == "egress_blocked"):
				return err
			}
			run.failed(p.ID)
			continue
		}
		title := p.title()
		if title == "" {
			title = "Untitled"
		}
		if err := run.page(ctx, fetchedPage{Ref: p.ID, URL: p.URL, Title: title, Text: text, Edited: p.LastEdited}); err != nil {
			return err
		}
	}
	return nil
}
