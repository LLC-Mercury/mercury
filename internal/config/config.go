// Package config loads Mercury settings from flags and MERCURY_* environment variables.
// Flags win over environment variables; environment variables win over defaults.
package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Mode selects which parts of Mercury run in this process.
type Mode string

const (
	ModeAll    Mode = "all"    // HTTP API + background workers (default, Mercury Lite)
	ModeAPI    Mode = "api"    // HTTP API only (Mercury Scale)
	ModeWorker Mode = "worker" // background jobs and cron only (Mercury Scale)
)

// Config holds every runtime setting.
type Config struct {
	Mode    Mode
	Addr    string
	DataDir string
	// DatabasePath is MERCURY_DB: a SQLite file ("sqlite://path" or a bare path)
	// or a PostgreSQL address ("postgres://…", which may hold a password and
	// must never be logged).
	DatabasePath string
	// Pool settings for PostgreSQL (MERCURY_DB_*); zero means the store's default.
	DBMaxConns, DBMaxIdle int
	DBConnLifetime        time.Duration
	DBIsolation           string
	PublicURL             string
	LogLevel              string
	LogFormat             string
	Workers               int
	AllowSignup           bool
	TrustProxy            bool
	SecureCookies         bool
	MetricsToken          string
	// AllowPrivateEgress lets provider URLs point at private networks
	// (a local Ollama). Off by default: it would expose internal services.
	AllowPrivateEgress bool
	// ExtraCAFile adds root certificates (PEM) for outbound calls, such as
	// the Russian Trusted Root CA that GigaChat's servers use.
	ExtraCAFile string
	// MaxUploadMB is the largest document a library accepts.
	MaxUploadMB int

	// ClamAVAddr is the address of a clamd daemon (MERCURY_CLAMAV_ADDR, "host:3310");
	// empty turns the optional antivirus scan of uploads off. ClamAVTimeout
	// (MERCURY_CLAMAV_TIMEOUT, default 30s) bounds each step of a scan.
	ClamAVAddr    string
	ClamAVTimeout time.Duration

	// SMTP is the mail server for notifications; empty Host turns email off.
	SMTP SMTP
	// TelegramAPIURL is the Bot API base (a self-hosted Bot API server or a
	// proxy); empty means https://api.telegram.org.
	TelegramAPIURL string
	// NotionAPIURL is the Notion API base for library sources (tests, a
	// proxy); empty means https://api.notion.com.
	NotionAPIURL string
	// GDriveAPIURL is the Google Drive API base for library sources and
	// GoogleTokenURL replaces the token address of service-account keys
	// (tests, a proxy).
	GDriveAPIURL   string
	GoogleTokenURL string

	// OperatorEmails run this instance (MERCURY_OPERATOR_EMAILS, comma
	// separated): they manage plans and see every orbit's usage.
	OperatorEmails []string
	// MarketplaceIndexes are extra marketplace catalogs (MERCURY_MARKETPLACE_INDEXES,
	// comma separated http(s) addresses of JSON indexes, see docs/marketplace.md).
	MarketplaceIndexes []string
	// Stripe turns on paid plans (MERCURY_STRIPE_*); see Stripe.Enabled.
	Stripe Stripe

	// OIDC is single sign-on; see MERCURY_OIDC_* in the README.
	OIDC OIDC

	// PythonSidecarURL is the address of the optional Python sidecar that runs
	// the flow step "Python"; empty turns the step off. The token, when set,
	// is sent to it as a bearer token. Never logged.
	PythonSidecarURL   string
	PythonSidecarToken string
	// Python is the built-in managed Python (internal/pyruntime), used by the
	// "Python" step unless a sidecar is configured.
	Python Python

	// MCPStdio turns on local MCP servers (processes run by Mercury);
	// MCPStdioCommands is the allow-list orbits choose from, and
	// MCPStdioMax caps the processes running at once.
	MCPStdio         bool
	MCPStdioCommands []string
	MCPStdioMax      int

	// Events is the event transport: "memory" (default, one process) or "db"
	// (events also go through the database so several processes share them).
	Events string
	// Storage is where uploaded files and big step outputs live.
	Storage Storage

	// MasterKey is the 32-byte root key: it wraps per-orbit data keys and
	// derives the JWT signing key. Never logged.
	MasterKey []byte
}

// Storage selects the file backend: "fs" (the data directory, default) or
// "s3" (an S3-compatible bucket). The S3 keys come from the environment only
// and are never logged.
type Storage struct {
	Kind        string
	S3Endpoint  string
	S3Bucket    string
	S3Region    string
	S3AccessKey string
	S3SecretKey string
	S3Prefix    string
	S3PathStyle bool
}

// Stripe is online payment for plans, from MERCURY_STRIPE_* only. Never logged.
type Stripe struct {
	SecretKey     string
	WebhookSecret string
	// APIURL is the Stripe API base (tests, a proxy); empty means https://api.stripe.com.
	APIURL string
}

// Enabled reports whether both secrets are set.
func (s Stripe) Enabled() bool { return s.SecretKey != "" && s.WebhookSecret != "" }

// SMTP is the outgoing mail server, from MERCURY_SMTP_* only (no flags, so
// the password never shows in the process list). Never logged.
type SMTP struct {
	Host     string
	Port     int
	User     string
	Password string
	From     string
	TLS      string // starttls | tls | none
}

// RunsHTTP reports whether this process serves HTTP.
func (c *Config) RunsHTTP() bool { return c.Mode == ModeAll || c.Mode == ModeAPI }

// RunsWorkers reports whether this process runs background jobs.
func (c *Config) RunsWorkers() bool { return c.Mode == ModeAll || c.Mode == ModeWorker }

// Load parses args (without the program name) and the environment.
func Load(args []string) (*Config, error) {
	fs := flag.NewFlagSet("mercury", flag.ContinueOnError)
	c := &Config{}

	mode := fs.String("mode", env("MERCURY_MODE", string(ModeAll)), "all | api | worker")
	fs.StringVar(&c.Addr, "addr", env("MERCURY_ADDR", ":8080"), "HTTP listen address")
	fs.StringVar(&c.DataDir, "data", env("MERCURY_DATA_DIR", "./data"), "data directory (database, master key)")
	fs.StringVar(&c.DatabasePath, "db", env("MERCURY_DB", ""), "database: SQLite file or postgres://… address (default: <data>/mercury.db)")
	fs.StringVar(&c.PublicURL, "public-url", env("MERCURY_PUBLIC_URL", "http://localhost:8080"), "public base URL")
	fs.StringVar(&c.LogLevel, "log-level", env("MERCURY_LOG_LEVEL", "info"), "debug | info | warn | error")
	fs.StringVar(&c.LogFormat, "log-format", env("MERCURY_LOG_FORMAT", "json"), "json | text")
	fs.IntVar(&c.Workers, "workers", envInt("MERCURY_WORKERS", defaultWorkers()), "background job workers")
	fs.BoolVar(&c.AllowSignup, "allow-signup", envBool("MERCURY_ALLOW_SIGNUP", true), "allow new accounts to register")
	fs.BoolVar(&c.TrustProxy, "trust-proxy", envBool("MERCURY_TRUST_PROXY", false), "trust X-Forwarded-For from a reverse proxy")
	fs.StringVar(&c.MetricsToken, "metrics-token", env("MERCURY_METRICS_TOKEN", ""), "bearer token required for /metrics (empty: open)")
	fs.BoolVar(&c.AllowPrivateEgress, "allow-private-egress", envBool("MERCURY_ALLOW_PRIVATE_EGRESS", false), "allow provider URLs in private networks (local Ollama, LM Studio)")
	fs.StringVar(&c.ExtraCAFile, "extra-ca", env("MERCURY_EXTRA_CA_FILE", ""), "PEM file with extra root certificates for providers (e.g. Russian Trusted Root CA for GigaChat)")
	fs.IntVar(&c.MaxUploadMB, "max-upload-mb", envInt("MERCURY_MAX_UPLOAD_MB", 15), "largest document a library accepts, in MB")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	c.Mode = Mode(*mode)
	switch c.Mode {
	case ModeAll, ModeAPI, ModeWorker:
	default:
		return nil, fmt.Errorf("unknown mode %q (want all, api or worker)", *mode)
	}
	if c.Workers < 1 {
		c.Workers = 1
	}
	if c.DatabasePath == "" {
		c.DatabasePath = filepath.Join(c.DataDir, "mercury.db")
	}
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("invalid public URL %q", c.PublicURL)
	}
	c.SecureCookies = u.Scheme == "https"
	if c.SMTP, err = loadSMTP(); err != nil {
		return nil, err
	}
	if c.OIDC, err = loadOIDC(); err != nil {
		return nil, err
	}
	if err := c.loadStdio(); err != nil {
		return nil, err
	}
	if err := c.loadScale(); err != nil {
		return nil, err
	}
	c.TelegramAPIURL = strings.TrimSpace(os.Getenv("MERCURY_TELEGRAM_API_URL"))
	if c.TelegramAPIURL != "" {
		if u, err := url.Parse(c.TelegramAPIURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return nil, fmt.Errorf("invalid MERCURY_TELEGRAM_API_URL %q", c.TelegramAPIURL)
		}
	}

	for _, e := range strings.Split(os.Getenv("MERCURY_OPERATOR_EMAILS"), ",") {
		if e = strings.TrimSpace(e); e != "" {
			if _, err := mail.ParseAddress(e); err != nil {
				return nil, fmt.Errorf("MERCURY_OPERATOR_EMAILS: %q is not an email address", e)
			}
			c.OperatorEmails = append(c.OperatorEmails, e)
		}
	}
	for _, u := range strings.Split(os.Getenv("MERCURY_MARKETPLACE_INDEXES"), ",") {
		if u = strings.TrimSpace(u); u != "" {
			if pu, err := url.Parse(u); err != nil || (pu.Scheme != "https" && pu.Scheme != "http") || pu.Host == "" || pu.User != nil {
				return nil, fmt.Errorf("invalid MERCURY_MARKETPLACE_INDEXES entry %q: use an http or https address", u)
			}
			c.MarketplaceIndexes = append(c.MarketplaceIndexes, u)
		}
	}
	c.Stripe = Stripe{
		SecretKey:     strings.TrimSpace(os.Getenv("MERCURY_STRIPE_SECRET_KEY")),
		WebhookSecret: strings.TrimSpace(os.Getenv("MERCURY_STRIPE_WEBHOOK_SECRET")),
		APIURL:        strings.TrimSpace(os.Getenv("MERCURY_STRIPE_API_URL")),
	}
	if c.Stripe.APIURL != "" {
		if u, err := url.Parse(c.Stripe.APIURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return nil, fmt.Errorf("invalid MERCURY_STRIPE_API_URL %q", c.Stripe.APIURL)
		}
	}

	c.NotionAPIURL = strings.TrimSpace(os.Getenv("MERCURY_NOTION_API_URL"))
	if c.NotionAPIURL != "" {
		if u, err := url.Parse(c.NotionAPIURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return nil, fmt.Errorf("invalid MERCURY_NOTION_API_URL %q", c.NotionAPIURL)
		}
	}

	for env, dst := range map[string]*string{"MERCURY_GDRIVE_API_URL": &c.GDriveAPIURL, "MERCURY_GOOGLE_TOKEN_URL": &c.GoogleTokenURL} {
		*dst = strings.TrimSpace(os.Getenv(env))
		if *dst != "" {
			if u, err := url.Parse(*dst); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
				return nil, fmt.Errorf("invalid %s %q", env, *dst)
			}
		}
	}

	if err := c.loadClamAV(); err != nil {
		return nil, err
	}

	c.PythonSidecarURL = strings.TrimRight(strings.TrimSpace(os.Getenv("MERCURY_PYTHON_SIDECAR_URL")), "/")
	if c.PythonSidecarURL != "" {
		if u, err := url.Parse(c.PythonSidecarURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return nil, fmt.Errorf("invalid MERCURY_PYTHON_SIDECAR_URL %q", c.PythonSidecarURL)
		}
		c.PythonSidecarToken = strings.TrimSpace(os.Getenv("MERCURY_PYTHON_SIDECAR_TOKEN"))
	}

	if err := c.loadPython(); err != nil {
		return nil, err
	}

	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	c.MasterKey, err = loadMasterKey(c.DataDir)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Python is the managed Python's settings (MERCURY_PYTHON_*).
type Python struct {
	// Archive is a local copy of the pinned build for installs without internet.
	Archive string
	// IndexURL is the package index pip uses; empty means PyPI.
	IndexURL string
	Warm     int  // spare processes kept started
	MaxRuns  int  // runs at once
	MemoryMB int  // per run; 0 means no limit
	Network  bool // the code may use the network
}

func (c *Config) loadPython() error {
	p := Python{
		Archive:  strings.TrimSpace(os.Getenv("MERCURY_PYTHON_ARCHIVE")),
		IndexURL: strings.TrimSpace(os.Getenv("MERCURY_PYTHON_INDEX_URL")),
		Warm:     envInt("MERCURY_PYTHON_WARM", 2),
		MaxRuns:  envInt("MERCURY_PYTHON_MAX_RUNS", max(runtime.NumCPU(), 2)),
		MemoryMB: envInt("MERCURY_PYTHON_MEMORY_MB", 512),
		Network:  envBool("MERCURY_PYTHON_NETWORK", false),
	}
	if p.IndexURL != "" {
		if u, err := url.Parse(p.IndexURL); err != nil || (u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "file") || (u.Host == "" && u.Scheme != "file") {
			return errors.New("invalid MERCURY_PYTHON_INDEX_URL")
		}
	}
	if p.Warm < 0 || p.Warm > 16 {
		return fmt.Errorf("MERCURY_PYTHON_WARM must be 0 to 16, got %d", p.Warm)
	}
	if p.MaxRuns < 1 || p.MaxRuns > 256 {
		return fmt.Errorf("MERCURY_PYTHON_MAX_RUNS must be 1 to 256, got %d", p.MaxRuns)
	}
	if p.MemoryMB < 0 {
		return fmt.Errorf("MERCURY_PYTHON_MEMORY_MB must not be negative, got %d", p.MemoryMB)
	}
	c.Python = p
	return nil
}

// loadSMTP reads and checks MERCURY_SMTP_*. Without a host email is off and
// the other variables are ignored.
func loadSMTP() (SMTP, error) {
	s := SMTP{
		Host:     strings.TrimSpace(os.Getenv("MERCURY_SMTP_HOST")),
		User:     os.Getenv("MERCURY_SMTP_USER"),
		Password: os.Getenv("MERCURY_SMTP_PASSWORD"),
		From:     strings.TrimSpace(os.Getenv("MERCURY_SMTP_FROM")),
		TLS:      strings.ToLower(strings.TrimSpace(env("MERCURY_SMTP_TLS", "starttls"))),
	}
	if s.Host == "" {
		return SMTP{}, nil
	}
	if strings.ContainsAny(s.Host, " /\\\r\n") {
		return SMTP{}, fmt.Errorf("invalid MERCURY_SMTP_HOST %q", s.Host)
	}
	switch s.TLS {
	case "starttls", "tls", "none":
	default:
		return SMTP{}, fmt.Errorf("MERCURY_SMTP_TLS must be starttls, tls or none, not %q", s.TLS)
	}
	def := 587
	if s.TLS == "tls" {
		def = 465
	}
	s.Port = envInt("MERCURY_SMTP_PORT", def)
	if s.Port < 1 || s.Port > 65535 {
		return SMTP{}, fmt.Errorf("MERCURY_SMTP_PORT must be 1–65535")
	}
	if s.From == "" {
		return SMTP{}, errors.New("MERCURY_SMTP_FROM is required when MERCURY_SMTP_HOST is set")
	}
	if _, err := mail.ParseAddress(s.From); err != nil || strings.ContainsAny(s.From, "\r\n") {
		return SMTP{}, fmt.Errorf("MERCURY_SMTP_FROM %q is not an email address", s.From)
	}
	if s.Password != "" && s.User == "" {
		return SMTP{}, errors.New("MERCURY_SMTP_PASSWORD is set but MERCURY_SMTP_USER is empty")
	}
	// A public address is refused here; a host name is checked when Mercury
	// connects, against the address it actually reached.
	if s.TLS == "none" && strings.ToLower(s.Host) != "localhost" {
		if ip, err := netip.ParseAddr(strings.Trim(s.Host, "[]")); err == nil && !ip.Unmap().IsLoopback() && !ip.Unmap().IsPrivate() {
			return SMTP{}, fmt.Errorf("MERCURY_SMTP_TLS=none is allowed only for servers on this machine or in a private network")
		}
	}
	return s, nil
}

// loadMasterKey reads MERCURY_MASTER_KEY (base64, 32 bytes), else <data>/master.key,
// else generates a new key file on first run.
func loadMasterKey(dataDir string) ([]byte, error) {
	if v := strings.TrimSpace(os.Getenv("MERCURY_MASTER_KEY")); v != "" {
		return decodeKey(v, "MERCURY_MASTER_KEY")
	}
	path := filepath.Join(dataDir, "master.key")
	//nolint:gosec // path inside the operator's data directory
	if b, err := os.ReadFile(path); err == nil {
		return decodeKey(strings.TrimSpace(string(b)), path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read master key: %w", err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	enc := base64.StdEncoding.EncodeToString(key)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // path inside the operator's data directory
	if err != nil {
		return nil, fmt.Errorf("create master key: %w", err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(enc + "\n"); err != nil {
		return nil, fmt.Errorf("write master key: %w", err)
	}
	return key, nil
}

func decodeKey(v, src string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("%s must be 32 bytes in base64", src)
	}
	return key, nil
}

func defaultWorkers() int {
	n := runtime.GOMAXPROCS(0) * 2
	if n > 8 {
		n = 8
	}
	return n
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(key)); err == nil {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	if v, err := strconv.ParseBool(os.Getenv(key)); err == nil {
		return v
	}
	return def
}

// loadStdio reads MERCURY_MCP_STDIO, MERCURY_MCP_STDIO_COMMANDS and
// MERCURY_MCP_STDIO_MAX. Local servers stay off unless the first is true; an
// entry of the list is either a command name (found on PATH when started) or
// an absolute path.
func (c *Config) loadStdio() error {
	c.MCPStdio = envBool("MERCURY_MCP_STDIO", false)
	for _, e := range strings.Split(os.Getenv("MERCURY_MCP_STDIO_COMMANDS"), ",") {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		if strings.ContainsAny(e, `/\`) && !filepath.IsAbs(e) && !strings.HasPrefix(e, "/") {
			return fmt.Errorf("MERCURY_MCP_STDIO_COMMANDS: %q is neither a command name nor an absolute path", e)
		}
		c.MCPStdioCommands = append(c.MCPStdioCommands, e)
	}
	c.MCPStdioMax = envInt("MERCURY_MCP_STDIO_MAX", 8)
	if c.MCPStdio && len(c.MCPStdioCommands) == 0 {
		return errors.New("MERCURY_MCP_STDIO is on but MERCURY_MCP_STDIO_COMMANDS is empty: list the commands orbits may run")
	}
	if !c.MCPStdio {
		c.MCPStdioCommands = nil
	}
	return nil
}

// loadScale reads MERCURY_EVENTS, MERCURY_STORAGE and MERCURY_S3_*.
func (c *Config) loadScale() error {
	c.DBMaxConns = envInt("MERCURY_DB_MAX_CONNS", 0)
	c.DBMaxIdle = envInt("MERCURY_DB_MAX_IDLE", 0)
	if v := strings.TrimSpace(os.Getenv("MERCURY_DB_CONN_MAX_LIFETIME")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return fmt.Errorf("MERCURY_DB_CONN_MAX_LIFETIME must be a duration like 30m, not %q", v)
		}
		c.DBConnLifetime = d
	}
	c.DBIsolation = strings.ToLower(strings.TrimSpace(os.Getenv("MERCURY_DB_ISOLATION")))
	switch c.DBIsolation {
	case "", "serializable", "repeatable", "committed":
	default:
		return fmt.Errorf("MERCURY_DB_ISOLATION must be serializable, repeatable or committed, not %q", c.DBIsolation)
	}
	c.Events = strings.ToLower(strings.TrimSpace(env("MERCURY_EVENTS", "memory")))
	switch c.Events {
	case "memory", "db":
	default:
		return fmt.Errorf("MERCURY_EVENTS must be memory or db, not %q", c.Events)
	}
	st := Storage{Kind: strings.ToLower(strings.TrimSpace(env("MERCURY_STORAGE", "fs")))}
	switch st.Kind {
	case "fs":
		c.Storage = st
		return nil
	case "s3":
	default:
		return fmt.Errorf("MERCURY_STORAGE must be fs or s3, not %q", st.Kind)
	}
	st.S3Endpoint = strings.TrimRight(strings.TrimSpace(os.Getenv("MERCURY_S3_ENDPOINT")), "/")
	st.S3Bucket = strings.TrimSpace(os.Getenv("MERCURY_S3_BUCKET"))
	st.S3Region = strings.TrimSpace(env("MERCURY_S3_REGION", "us-east-1"))
	st.S3AccessKey = strings.TrimSpace(os.Getenv("MERCURY_S3_ACCESS_KEY"))
	st.S3SecretKey = strings.TrimSpace(os.Getenv("MERCURY_S3_SECRET_KEY"))
	st.S3Prefix = strings.Trim(strings.TrimSpace(os.Getenv("MERCURY_S3_PREFIX")), "/")
	if st.S3Bucket == "" || st.S3AccessKey == "" || st.S3SecretKey == "" {
		return errors.New("MERCURY_STORAGE=s3 needs MERCURY_S3_BUCKET, MERCURY_S3_ACCESS_KEY and MERCURY_S3_SECRET_KEY")
	}
	if st.S3Endpoint != "" {
		if u, err := url.Parse(st.S3Endpoint); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return fmt.Errorf("invalid MERCURY_S3_ENDPOINT %q", st.S3Endpoint)
		}
	}
	// A custom endpoint (MinIO and the like) usually wants path-style
	// addressing; AWS itself takes the bucket in the host name.
	st.S3PathStyle = envBool("MERCURY_S3_PATH_STYLE", st.S3Endpoint != "")
	c.Storage = st
	return nil
}

// loadClamAV reads MERCURY_CLAMAV_ADDR and MERCURY_CLAMAV_TIMEOUT. Without an
// address the antivirus stays off and uploads get only the built-in checks.
func (c *Config) loadClamAV() error {
	c.ClamAVAddr = strings.TrimPrefix(strings.TrimSpace(os.Getenv("MERCURY_CLAMAV_ADDR")), "tcp://")
	c.ClamAVTimeout = 30 * time.Second
	if v := strings.TrimSpace(os.Getenv("MERCURY_CLAMAV_TIMEOUT")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Second || d > 10*time.Minute {
			return fmt.Errorf("MERCURY_CLAMAV_TIMEOUT %q: want a duration from 1s to 10m, like 30s", v)
		}
		c.ClamAVTimeout = d
	}
	if c.ClamAVAddr == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(c.ClamAVAddr)
	if err != nil || host == "" || port == "" {
		return fmt.Errorf("MERCURY_CLAMAV_ADDR %q: want host:port, like clamav:3310", c.ClamAVAddr)
	}
	return nil
}
