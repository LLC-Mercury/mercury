// Package config loads Mercury settings from flags and MERCURY_* environment variables.
// Flags win over environment variables; environment variables win over defaults.
package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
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
	Mode          Mode
	Addr          string
	DataDir       string
	DatabasePath  string
	PublicURL     string
	LogLevel      string
	LogFormat     string
	Workers       int
	AllowSignup   bool
	TrustProxy    bool
	SecureCookies bool
	MetricsToken  string
	// AllowPrivateEgress lets provider URLs point at private networks
	// (a local Ollama). Off by default: it would expose internal services.
	AllowPrivateEgress bool
	// ExtraCAFile adds root certificates (PEM) for outbound calls, such as
	// the Russian Trusted Root CA that GigaChat's servers use.
	ExtraCAFile string
	// MaxUploadMB is the largest document a library accepts.
	MaxUploadMB int

	// MasterKey is the 32-byte root key: it wraps per-orbit data keys and
	// derives the JWT signing key. Never logged.
	MasterKey []byte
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
	fs.StringVar(&c.DatabasePath, "db", env("MERCURY_DB", ""), "SQLite database file (default: <data>/mercury.db)")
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

	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	c.MasterKey, err = loadMasterKey(c.DataDir)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// loadMasterKey reads MERCURY_MASTER_KEY (base64, 32 bytes), else <data>/master.key,
// else generates a new key file on first run.
func loadMasterKey(dataDir string) ([]byte, error) {
	if v := strings.TrimSpace(os.Getenv("MERCURY_MASTER_KEY")); v != "" {
		return decodeKey(v, "MERCURY_MASTER_KEY")
	}
	path := filepath.Join(dataDir, "master.key")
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
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create master key: %w", err)
	}
	defer f.Close()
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
