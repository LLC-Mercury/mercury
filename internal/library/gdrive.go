package library

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"mercury/internal/egress"
)

// Google Drive limits and endpoints.
const (
	gdriveScope      = "https://www.googleapis.com/auth/drive.readonly"
	gdriveDefaultAPI = "https://www.googleapis.com"
	gdriveDefaultTok = "https://oauth2.googleapis.com/token"
	gdriveListBody   = 4 << 20
	gdriveExportMax  = 10 << 20 // Google itself refuses exports above 10 MB
	gdriveMaxFolders = 50

	mimeGFolder   = "application/vnd.google-apps.folder"
	mimeGShortcut = "application/vnd.google-apps.shortcut"
	mimeGDoc      = "application/vnd.google-apps.document"
	mimeGSheet    = "application/vnd.google-apps.spreadsheet"
	mimeGSlides   = "application/vnd.google-apps.presentation"
)

// GDriveConfig is a Google Drive source: the folders (or single files) to
// read, shared with the service account, and what to keep from them. The
// service account email is shown to the person (to share folders with it);
// the key itself is sealed in the source's secret and never returned.
type GDriveConfig struct {
	// Folders are folder or file ids. Empty reads everything shared with
	// the service account.
	Folders []string `json:"folders"`
	// Include and Exclude are globs over file names (* any run, ? one
	// character; case does not matter). Exclude also keeps folders out.
	Include  []string `json:"include"`
	Exclude  []string `json:"exclude"`
	MaxPages int      `json:"max_pages"`
	MaxDepth int      `json:"max_depth"`

	ServiceAccount string `json:"service_account,omitempty"`
}

type gdriveInput struct {
	Folders  []string `json:"folders"`
	Include  []string `json:"include"`
	Exclude  []string `json:"exclude"`
	MaxPages *int     `json:"max_pages"`
	MaxDepth *int     `json:"max_depth"`
	Name     string   `json:"name"`
}

var (
	driveID      = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)
	driveLinkID  = regexp.MustCompile(`/(?:folders|d)/([A-Za-z0-9_-]{8,128})`)
	driveFileExt = map[string]string{".pdf": "application/pdf", ".docx": "", ".xlsx": "", ".pptx": "", ".txt": "text/plain",
		".md": "text/markdown", ".markdown": "text/markdown", ".html": "text/html", ".htm": "text/html", ".csv": "text/csv"}
	driveMimeExt = map[string]string{
		"application/pdf": ".pdf",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   ".docx",
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         ".xlsx",
		"application/vnd.openxmlformats-officedocument.presentationml.presentation": ".pptx",
		"text/plain": ".txt", "text/markdown": ".md", "text/x-markdown": ".md", "text/html": ".html", "text/csv": ".csv",
	}
)

// driveFolderID takes a folder or file id out of an id or a Drive link.
func driveFolderID(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		host := strings.ToLower(u.Hostname())
		if host != "drive.google.com" && host != "docs.google.com" && host != "drive.usercontent.google.com" {
			return "", false
		}
		if m := driveLinkID.FindStringSubmatch(u.Path); m != nil {
			return m[1], true
		}
		if id := u.Query().Get("id"); driveID.MatchString(id) {
			return id, true
		}
		return "", false
	}
	if driveID.MatchString(s) {
		return s, true
	}
	return "", false
}

// parseGDriveConfig checks a Drive config and fills in the defaults.
func parseGDriveConfig(raw json.RawMessage) (GDriveConfig, string, error) {
	var in gdriveInput
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &in); err != nil {
			return GDriveConfig{}, "", validation("config", "invalid", "config is not valid JSON")
		}
	}
	c := GDriveConfig{Folders: []string{}, Include: []string{}, Exclude: []string{}, MaxPages: 200, MaxDepth: 5}
	for _, f := range in.Folders {
		if strings.TrimSpace(f) == "" {
			continue
		}
		id, ok := driveFolderID(f)
		if !ok {
			return c, "", validation("folders", "invalid", "a folder must be a Google Drive link or a folder id")
		}
		if !contains(c.Folders, id) {
			c.Folders = append(c.Folders, id)
		}
	}
	if len(c.Folders) > gdriveMaxFolders {
		return c, "", validation("folders", "too_many", fmt.Sprintf("at most %d folders", gdriveMaxFolders))
	}
	if in.MaxPages != nil {
		if *in.MaxPages < 1 || *in.MaxPages > 2000 {
			return c, "", validation("max_pages", "range", "max pages must be between 1 and 2000")
		}
		c.MaxPages = *in.MaxPages
	}
	if in.MaxDepth != nil {
		if *in.MaxDepth < 0 || *in.MaxDepth > 10 {
			return c, "", validation("max_depth", "range", "depth must be between 0 and 10")
		}
		c.MaxDepth = *in.MaxDepth
	}
	for field, list := range map[string][]string{"include": in.Include, "exclude": in.Exclude} {
		clean := []string{}
		for _, p := range list {
			if p = strings.TrimSpace(p); p == "" {
				continue
			}
			if len(p) > 200 {
				return c, "", validation(field, "too_long", "a pattern is longer than 200 characters")
			}
			clean = append(clean, p)
		}
		if len(clean) > maxFilterPattern {
			return c, "", validation(field, "too_many", fmt.Sprintf("at most %d patterns", maxFilterPattern))
		}
		if field == "include" {
			c.Include = clean
		} else {
			c.Exclude = clean
		}
	}
	return c, in.Name, nil
}

func (c GDriveConfig) nameAllowed(name string, folder bool) bool {
	l := strings.ToLower(name)
	for _, p := range c.Exclude {
		if globMatch(strings.ToLower(p), l) {
			return false
		}
	}
	if folder || len(c.Include) == 0 {
		return true
	}
	for _, p := range c.Include {
		if globMatch(strings.ToLower(p), l) {
			return true
		}
	}
	return false
}

// --- the service-account key ---

type serviceKey struct {
	Type        string `json:"type"`
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
	PrivateID   string `json:"private_key_id"`
}

// checkServiceKey validates a pasted service-account JSON key. It returns
// the key as it is to be sealed. Errors never repeat the key.
func checkServiceKey(raw string) (string, *serviceKey, *rsa.PrivateKey, error) {
	raw = strings.TrimSpace(raw)
	bad := validation("token", "invalid", "paste the whole JSON key of a Google service account (type service_account, with client_email and private_key)")
	if raw == "" || len(raw) > 16<<10 {
		return "", nil, nil, bad
	}
	var k serviceKey
	if err := json.Unmarshal([]byte(raw), &k); err != nil || k.Type != "service_account" || !strings.Contains(k.ClientEmail, "@") || k.PrivateKey == "" {
		return "", nil, nil, bad
	}
	block, _ := pem.Decode([]byte(k.PrivateKey))
	if block == nil {
		return "", nil, nil, validation("token", "invalid", "the private_key of the service account is not a PEM key")
	}
	var priv *rsa.PrivateKey
	if p, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		priv, _ = p.(*rsa.PrivateKey)
	} else if p, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		priv = p
	}
	if priv == nil {
		return "", nil, nil, validation("token", "invalid", "the private_key of the service account is not an RSA key")
	}
	if k.TokenURI != "" {
		if u, err := url.Parse(k.TokenURI); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return "", nil, nil, validation("token", "invalid", "token_uri of the key is not a web address")
		}
	}
	return raw, &k, priv, nil
}

// --- the client ---

type gdriveClient struct {
	base, tokenURL string
	key            *serviceKey
	priv           *rsa.PrivateKey
	http           *http.Client
	pace           *pacer
	beat           func(context.Context) error // called before each request; may be nil
	now            func() time.Time
	maxFile        int64

	mu     sync.Mutex
	access string
	expiry time.Time
}

// gdrive is a client for one stored service-account key. Drive allows far
// more than Notion; a source stays at a few requests a second.
func (s *Service) gdrive(raw string) (*gdriveClient, error) {
	_, key, priv, err := checkServiceKey(raw)
	if err != nil {
		return nil, &SourceError{Code: "gdrive_unauthorized", Message: "the stored service-account key is not valid: paste the key again"}
	}
	tokenURL := s.src.GoogleTokenURL
	if tokenURL == "" {
		tokenURL = key.TokenURI
	}
	if tokenURL == "" {
		tokenURL = gdriveDefaultTok
	}
	return &gdriveClient{base: s.src.GDriveURL, tokenURL: tokenURL, key: key, priv: priv, http: s.src.Client,
		pace: &pacer{interval: s.src.Interval / 2}, now: s.opt.Now, maxFile: s.opt.MaxUpload}, nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// assertion is the signed JWT that is exchanged for an access token.
func (g *gdriveClient) assertion() (string, error) {
	now := g.now().Unix()
	head, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": g.key.PrivateID})
	claims, _ := json.Marshal(map[string]any{"iss": g.key.ClientEmail, "scope": gdriveScope, "aud": g.tokenURL, "iat": now, "exp": now + 3600})
	in := b64(head) + "." + b64(claims)
	sum := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(nil, g.priv, crypto.SHA256, sum[:])
	if err != nil {
		return "", &SourceError{Code: "gdrive_unauthorized", Message: "the service-account key cannot sign: paste the key again"}
	}
	return in + "." + b64(sig), nil
}

// accessToken returns a valid access token, asking Google for a new one
// when the cached one is about to expire (or force is set).
func (g *gdriveClient) accessToken(ctx context.Context, force bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !force && g.access != "" && g.now().Before(g.expiry.Add(-time.Minute)) {
		return g.access, nil
	}
	assertion, err := g.assertion()
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {assertion}}
	for attempt := 0; ; attempt++ {
		tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		req, err := http.NewRequestWithContext(tctx, http.MethodPost, g.tokenURL, strings.NewReader(form.Encode()))
		if err != nil {
			cancel()
			return "", &SourceError{Code: "gdrive_unreachable", Message: "the Google token address is not valid"}
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("User-Agent", crawlAgent)
		resp, err := g.http.Do(req)
		var data []byte
		status := 0
		if err == nil {
			status = resp.StatusCode
			data, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
		}
		cancel()
		switch {
		case err != nil && ctx.Err() != nil:
			return "", ctx.Err()
		case err != nil && egress.IsBlocked(err):
			return "", errBlockedPrivate
		case err != nil || status >= 500:
			if attempt < 2 {
				if err := sleepCtx(ctx, time.Second<<attempt); err != nil {
					return "", err
				}
				continue
			}
			msg := "could not reach Google to sign in"
			if err != nil {
				msg += ": " + err.Error()
			}
			return "", &SourceError{Code: "gdrive_unreachable", Message: msg}
		case status == http.StatusOK:
			var out struct {
				AccessToken string `json:"access_token"`
				ExpiresIn   int    `json:"expires_in"`
			}
			if json.Unmarshal(data, &out) != nil || out.AccessToken == "" {
				return "", &SourceError{Code: "gdrive_error", Message: "Google sent an answer without an access token"}
			}
			if out.ExpiresIn <= 0 {
				out.ExpiresIn = 3600
			}
			g.access, g.expiry = out.AccessToken, g.now().Add(time.Duration(out.ExpiresIn)*time.Second)
			return g.access, nil
		}
		var e struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(data, &e)
		msg := "Google did not accept the service-account key"
		if e.Description != "" {
			msg += " (" + cutBytes(e.Description, 200) + ")"
		}
		return "", &SourceError{Code: "gdrive_unauthorized", Message: msg + ": paste a fresh key of the service account"}
	}
}

func (g *gdriveClient) notShared(what string) *SourceError {
	return &SourceError{Code: "gdrive_not_shared", Message: "Google Drive cannot find " + what + ": share the folder or file with " +
		g.key.ClientEmail + " (Viewer access is enough) and check the id"}
}

var errGDriveTooLarge = &SourceError{Code: "gdrive_too_large", Message: "the file is larger than the upload limit"}

type driveAPIError struct {
	Error struct {
		Message string `json:"message"`
		Errors  []struct {
			Reason string `json:"reason"`
		} `json:"errors"`
		Status string `json:"status"`
	} `json:"error"`
}

func (e driveAPIError) reason() string {
	if len(e.Error.Errors) > 0 {
		return e.Error.Errors[0].Reason
	}
	return e.Error.Status
}

// fetch sends one GET (path is under the API base) and returns the body,
// at most limit bytes (more: errGDriveTooLarge). It waits out rate limits
// and retries server errors a few times.
func (g *gdriveClient) fetch(ctx context.Context, what, p string, limit int64) ([]byte, error) {
	refreshed := false
	for attempt := 0; ; attempt++ {
		if g.beat != nil {
			if err := g.beat(ctx); err != nil {
				return nil, err
			}
		}
		if err := g.pace.wait(ctx); err != nil {
			return nil, err
		}
		tok, err := g.accessToken(ctx, false)
		if err != nil {
			return nil, err
		}
		status, data, retry, err := g.once(ctx, p, tok, limit)
		switch {
		case errors.Is(err, errGDriveTooLarge):
			return nil, err
		case err != nil && ctx.Err() != nil:
			return nil, ctx.Err()
		case err != nil && egress.IsBlocked(err):
			return nil, errBlockedPrivate
		case err != nil:
			if attempt < 2 {
				if err := sleepCtx(ctx, time.Second<<attempt); err != nil {
					return nil, err
				}
				continue
			}
			return nil, &SourceError{Code: "gdrive_unreachable", Message: "could not reach Google Drive: " + err.Error()}
		case status == http.StatusOK:
			return data, nil
		case status == http.StatusUnauthorized:
			if !refreshed {
				refreshed = true
				if _, err := g.accessToken(ctx, true); err != nil {
					return nil, err
				}
				continue
			}
			return nil, &SourceError{Code: "gdrive_unauthorized", Message: "Google Drive did not accept the service-account key: paste a fresh key"}
		case status == http.StatusNotFound:
			return nil, g.notShared(what)
		}
		var e driveAPIError
		_ = json.Unmarshal(data, &e)
		reason := e.reason()
		limited := status == http.StatusTooManyRequests ||
			(status == http.StatusForbidden && (reason == "rateLimitExceeded" || reason == "userRateLimitExceeded" || reason == "sharingRateLimitExceeded"))
		switch {
		case limited:
			if attempt >= 5 {
				return nil, &SourceError{Code: "gdrive_rate_limited", Message: "Google Drive keeps asking to slow down; try again later"}
			}
			wait := time.Duration(min(max(retry, 0), 60)) * time.Second
			if retry <= 0 {
				wait = min(time.Second<<attempt, 30*time.Second)
			}
			if err := sleepCtx(ctx, wait); err != nil {
				return nil, err
			}
			continue
		case status >= 500 && attempt < 2:
			if err := sleepCtx(ctx, time.Second<<attempt); err != nil {
				return nil, err
			}
			continue
		}
		msg := e.Error.Message
		if msg == "" {
			msg = fmt.Sprintf("Google Drive answered %d", status)
		}
		switch {
		case status == http.StatusForbidden && (reason == "dailyLimitExceeded" || reason == "quotaExceeded"):
			return nil, &SourceError{Code: "gdrive_rate_limited", Message: "the Google Drive quota is used up: " + cutBytes(msg, 200)}
		case status == http.StatusForbidden && (reason == "fileNotDownloadable" || reason == "exportSizeLimitExceeded" || reason == "cannotDownloadFile"):
			return nil, &SourceError{Code: "gdrive_file_unavailable", Message: cutBytes(msg, 200)}
		case status == http.StatusForbidden:
			return nil, &SourceError{Code: "gdrive_forbidden", Message: "Google Drive refused access (" + cutBytes(msg, 200) +
				"); check that the Drive API is enabled in the Google Cloud project of the service account"}
		case status >= 500:
			return nil, &SourceError{Code: "gdrive_unavailable", Message: msg}
		}
		return nil, &SourceError{Code: "gdrive_error", Message: cutBytes(msg, 300)}
	}
}

// once makes one request. retry is the Retry-After of a 429, in seconds (0 if none).
func (g *gdriveClient) once(ctx context.Context, p, token string, limit int64) (status int, data []byte, retry int, err error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base+p, nil)
	if err != nil {
		return 0, nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", crawlAgent)
	resp, err := g.http.Do(req)
	if err != nil {
		return 0, nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		data, _ = io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		retry, _ = strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After")))
		return resp.StatusCode, data, retry, nil
	}
	if resp.ContentLength > limit {
		return 0, nil, 0, errGDriveTooLarge
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return 0, nil, 0, err
	}
	if int64(len(data)) > limit {
		return 0, nil, 0, errGDriveTooLarge
	}
	return resp.StatusCode, data, 0, nil
}

// --- objects ---

type driveFile struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	MimeType     string `json:"mimeType"`
	ModifiedTime string `json:"modifiedTime"`
	MD5          string `json:"md5Checksum"`
	Size         string `json:"size"`
	WebViewLink  string `json:"webViewLink"`
	Trashed      bool   `json:"trashed"`
}

func (f driveFile) size() int64 {
	n, _ := strconv.ParseInt(f.Size, 10, 64)
	return n
}

const driveFields = "id,name,mimeType,modifiedTime,md5Checksum,size,webViewLink,trashed"

func (g *gdriveClient) get(ctx context.Context, id string) (*driveFile, error) {
	q := url.Values{"fields": {driveFields}, "supportsAllDrives": {"true"}}
	data, err := g.fetch(ctx, "the file or folder "+id, "/drive/v3/files/"+url.PathEscape(id)+"?"+q.Encode(), gdriveListBody)
	if err != nil {
		return nil, err
	}
	var f driveFile
	if json.Unmarshal(data, &f) != nil || f.ID == "" {
		return nil, &SourceError{Code: "gdrive_error", Message: "Google Drive sent an answer that is not JSON"}
	}
	return &f, nil
}

// list returns every child of a folder; parent "" lists what is shared
// with the service account.
func (g *gdriveClient) list(ctx context.Context, parent string, each func(driveFile) bool) error {
	query := "sharedWithMe = true and trashed = false"
	if parent != "" {
		query = "'" + parent + "' in parents and trashed = false"
	}
	token := ""
	for pages := 0; pages < 100; pages++ {
		q := url.Values{"q": {query}, "fields": {"nextPageToken,files(" + driveFields + ")"}, "pageSize": {"1000"},
			"supportsAllDrives": {"true"}, "includeItemsFromAllDrives": {"true"}, "orderBy": {"folder,name"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		data, err := g.fetch(ctx, "the folder "+parent, "/drive/v3/files?"+q.Encode(), gdriveListBody)
		if err != nil {
			return err
		}
		var out struct {
			NextPageToken string      `json:"nextPageToken"`
			Files         []driveFile `json:"files"`
		}
		if json.Unmarshal(data, &out) != nil {
			return &SourceError{Code: "gdrive_error", Message: "Google Drive sent an answer that is not JSON"}
		}
		for _, f := range out.Files {
			if !each(f) {
				return nil
			}
		}
		if out.NextPageToken == "" {
			return nil
		}
		token = out.NextPageToken
	}
	return nil
}

// driveKind tells how a file is read: "doc" and "slides" are exported as
// text, "sheet" as CSV (first sheet), "file" is downloaded. name is the
// document name (a file name that extraction can recognise). Empty kind
// means the file is skipped.
func driveKind(f driveFile) (kind, name string) {
	name = strings.TrimSpace(f.Name)
	if name == "" {
		name = f.ID
	}
	switch f.MimeType {
	case mimeGDoc:
		return "doc", name
	case mimeGSlides:
		return "slides", name
	case mimeGSheet:
		return "sheet", withExt(name, ".csv")
	case mimeGFolder, mimeGShortcut:
		return "", name
	}
	if strings.HasPrefix(f.MimeType, "application/vnd.google-apps.") {
		return "", name
	}
	if _, ok := driveFileExt[strings.ToLower(path.Ext(name))]; ok {
		return "file", name
	}
	if ext, ok := driveMimeExt[strings.ToLower(strings.TrimSpace(strings.SplitN(f.MimeType, ";", 2)[0]))]; ok {
		return "file", withExt(name, ext)
	}
	return "", name
}

// withExt appends ext to name, keeping the whole name within 200 characters.
func withExt(name, ext string) string {
	if strings.EqualFold(path.Ext(name), ext) {
		return clipName(name)
	}
	return clipName(name+ext, ext)
}

func clipName(name string, keep ...string) string {
	name = strings.Join(strings.Fields(name), " ")
	r := []rune(name)
	if len(r) <= 200 {
		return name
	}
	tail := path.Ext(name)
	if len(keep) > 0 {
		tail = keep[0]
	}
	cut := 200 - len([]rune(tail))
	if cut < 1 {
		return string(r[:200])
	}
	return string(r[:cut]) + tail
}

// collect walks the folders breadth first and returns the files to read,
// at most limit. skipped counts what was left out (unsupported types, files
// above the size limit, shortcuts, folders below the depth limit).
func (g *gdriveClient) collect(ctx context.Context, cfg GDriveConfig, limit int) (files []driveFile, skipped int, err error) {
	type node struct {
		id    string
		depth int
	}
	var queue []node
	seen := map[string]bool{}
	full := func() bool { return len(files) >= limit }
	visit := func(f driveFile, depth int) {
		switch {
		case f.Trashed || seen[f.ID]:
		case f.MimeType == mimeGFolder:
			seen[f.ID] = true
			if !cfg.nameAllowed(f.Name, true) {
				return
			}
			if depth > cfg.MaxDepth {
				skipped++
				return
			}
			queue = append(queue, node{f.ID, depth})
		default:
			seen[f.ID] = true
			kind, _ := driveKind(f)
			switch {
			case kind == "" || (kind == "file" && f.size() > g.maxFile):
				skipped++
			case cfg.nameAllowed(f.Name, false):
				files = append(files, f)
			}
		}
	}
	if len(cfg.Folders) == 0 {
		if err := g.list(ctx, "", func(f driveFile) bool { visit(f, 0); return !full() }); err != nil {
			return nil, 0, err
		}
	}
	for _, id := range cfg.Folders {
		f, err := g.get(ctx, id)
		if err != nil {
			return nil, 0, err // a folder that does not open: nothing is removed
		}
		visit(*f, 0)
	}
	for len(queue) > 0 && !full() {
		n := queue[0]
		queue = queue[1:]
		err := g.list(ctx, n.id, func(f driveFile) bool { visit(f, n.depth+1); return !full() })
		if err != nil {
			var se *SourceError
			if errors.As(err, &se) && se.Code == "gdrive_not_shared" && n.depth > 0 {
				continue // a subfolder that vanished meanwhile
			}
			return nil, 0, err
		}
	}
	return files, skipped, nil
}

// content reads a file: exported or downloaded. Docs come as Markdown,
// falling back to plain text; other exports are plain text or CSV.
func (g *gdriveClient) content(ctx context.Context, f driveFile, kind string) ([]byte, error) {
	export := func(mime string) ([]byte, error) {
		q := url.Values{"mimeType": {mime}}
		return g.fetch(ctx, "the file "+f.ID, "/drive/v3/files/"+url.PathEscape(f.ID)+"/export?"+q.Encode(), gdriveExportMax)
	}
	switch kind {
	case "doc":
		data, err := export("text/markdown")
		var se *SourceError
		if errors.As(err, &se) && (se.Code == "gdrive_error" || se.Code == "gdrive_file_unavailable") {
			return export("text/plain")
		}
		return data, err
	case "slides":
		return export("text/plain")
	case "sheet":
		return export("text/csv")
	}
	q := url.Values{"alt": {"media"}, "supportsAllDrives": {"true"}}
	return g.fetch(ctx, "the file "+f.ID, "/drive/v3/files/"+url.PathEscape(f.ID)+"?"+q.Encode(), g.maxFile)
}

// DriveFile is a file in a preview.
type DriveFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Mime string `json:"mime"`
	URL  string `json:"url"`
}

// preview checks the key and lists up to limit files it can read.
func (g *gdriveClient) preview(ctx context.Context, cfg GDriveConfig, limit int) (*SourcePreview, error) {
	if _, err := g.accessToken(ctx, true); err != nil {
		return nil, err
	}
	files, _, err := g.collect(ctx, cfg, limit)
	if err != nil {
		return nil, err
	}
	out := &SourcePreview{Kind: "gdrive", ServiceAccount: g.key.ClientEmail, Files: []DriveFile{}}
	for _, f := range files {
		out.Files = append(out.Files, DriveFile{ID: f.ID, Name: f.Name, Mime: f.MimeType, URL: f.WebViewLink})
	}
	return out, nil
}

// syncGDrive reads the files and saves them; files whose modifiedTime (or
// md5Checksum) did not change since the last sync are not downloaded again.
func (s *Service) syncGDrive(ctx context.Context, run *syncRun) error {
	var cfg GDriveConfig
	_ = json.Unmarshal(run.src.Config, &cfg)
	if cfg.MaxPages <= 0 {
		cfg.MaxPages = 200
	}
	raw, err := s.token(ctx, run.src)
	if err != nil {
		return err
	}
	g, err := s.gdrive(raw)
	if err != nil {
		return err
	}
	g.beat = run.heartbeat
	files, skipped, err := g.collect(ctx, cfg, cfg.MaxPages)
	if err != nil {
		return err
	}
	for i := 0; i < skipped; i++ {
		run.skipped()
	}
	for _, f := range files {
		kind, name := driveKind(f)
		url := f.WebViewLink
		if url == "" {
			url = "https://drive.google.com/open?id=" + f.ID
		}
		if k, ok := run.known[f.ID]; ok && k.hash != "" {
			if k.edited != "" && k.edited == f.ModifiedTime {
				if err := run.keep(ctx, f.ID); err != nil {
					return err
				}
				continue
			}
			// Touched but not changed: the checksum is the same.
			if md5, _ := k.meta["md5"].(string); md5 != "" && md5 == f.MD5 {
				if err := run.touch(ctx, f.ID, f.ModifiedTime); err != nil {
					return err
				}
				continue
			}
		}
		data, err := g.content(ctx, f, kind)
		if err != nil {
			var se *SourceError
			switch {
			case ctx.Err() != nil:
				return ctx.Err()
			case errors.Is(err, errGDriveTooLarge), errors.As(err, &se) && se.Code == "gdrive_file_unavailable":
				run.skipped()
				continue
			case errors.As(err, &se) && se.Code == "gdrive_not_shared":
				continue // unshared or deleted meanwhile: removed at the end
			case errors.As(err, &se) && (se.Code == "gdrive_unauthorized" || se.Code == "gdrive_forbidden" ||
				se.Code == "gdrive_rate_limited" || se.Code == "egress_blocked"):
				return err
			}
			run.failed(f.ID)
			continue
		}
		extra := map[string]any{"mime": f.MimeType}
		if f.MD5 != "" {
			extra["md5"] = f.MD5
		}
		p := fetchedPage{Ref: f.ID, URL: url, Title: name, Edited: f.ModifiedTime, Extra: extra}
		switch kind {
		case "doc", "slides":
			p.Text = string(data)
		default:
			p.Raw, p.Mime = data, fileMime(name, f.MimeType, kind)
		}
		if err := run.page(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

// fileMime is the type stored for a downloaded file.
func fileMime(name, mime, kind string) string {
	if kind == "sheet" {
		return "text/csv"
	}
	if m := driveFileExt[strings.ToLower(path.Ext(name))]; m != "" {
		return m
	}
	if m := strings.TrimSpace(strings.SplitN(mime, ";", 2)[0]); m != "" {
		return m
	}
	return "application/octet-stream"
}
