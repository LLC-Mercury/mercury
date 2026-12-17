// Command mercury runs the Mercury platform: API, console, background workers and cron
// in one process (mode "all"), or split into "api" and "worker" processes for scale.
package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"mercury/internal/billing"
	"mercury/internal/blob"
	"mercury/internal/config"
	"mercury/internal/connector"
	"mercury/internal/egress"
	"mercury/internal/events"
	"mercury/internal/filescan"
	"mercury/internal/flow"
	"mercury/internal/httpapi"
	"mercury/internal/identity"
	"mercury/internal/jobs"
	"mercury/internal/launch"
	"mercury/internal/library"
	"mercury/internal/logarchive"
	"mercury/internal/memlimit"
	"mercury/internal/metrics"
	"mercury/internal/moderation"
	"mercury/internal/notify"
	"mercury/internal/oidc"
	"mercury/internal/pyruntime"
	"mercury/internal/pysidecar"
	"mercury/internal/sandbox"
	"mercury/internal/secrets"
	"mercury/internal/store"
	"mercury/internal/studio"
	"mercury/internal/trigger"
	"mercury/internal/web"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println("mercury", version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		if err := healthcheck(); err != nil {
			fmt.Fprintln(os.Stderr, "mercury: unhealthy:", err)
			os.Exit(1)
		}
		return
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "mercury:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	started := time.Now()
	cfg, err := config.Load(args)
	if err != nil {
		return err
	}
	log := newLogger(cfg)
	slog.SetDefault(log)
	memlimit.Apply(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.OpenWith(ctx, cfg.DatabasePath, store.Options{
		MaxConns: cfg.DBMaxConns, MaxIdle: cfg.DBMaxIdle, ConnMaxLifetime: cfg.DBConnLifetime, Isolation: cfg.DBIsolation,
	})
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	log.Info("database", "backend", db.Dialect)
	if n, err := db.Migrate(ctx); err != nil {
		return err
	} else if n > 0 {
		log.Info("database migrated", "applied", n)
	}

	keys, err := secrets.NewKeyring(cfg.MasterKey)
	if err != nil {
		return err
	}
	ids, err := identity.NewService(db, keys, identity.NewPasswordHasher(2), nil)
	if err != nil {
		return err
	}
	roots, err := egress.ExtraRoots(cfg.ExtraCAFile)
	if err != nil {
		return err
	}
	if roots != nil {
		log.Info("extra root certificates loaded for providers", "file", cfg.ExtraCAFile)
	}
	studioSvc := studio.New(db, keys, ids, egress.NewClient(egress.Options{AllowPrivate: cfg.AllowPrivateEgress, RootCAs: roots}), nil)
	var sso *httpapi.SSOSettings
	if cfg.OIDC.Enabled() {
		// The issuer is admin-configured; its calls still go through the egress policy.
		sso = &httpapi.SSOSettings{
			Provider: oidc.New(oidc.Config{
				Issuer: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID, ClientSecret: cfg.OIDC.ClientSecret,
				RedirectURL: strings.TrimRight(cfg.PublicURL, "/") + "/api/v1/auth/sso/callback",
			}, egress.NewClient(egress.Options{AllowPrivate: cfg.AllowPrivateEgress, RootCAs: roots}), nil),
			Name: cfg.OIDC.Name, AllowedDomains: cfg.OIDC.AllowedDomains, PasswordOff: !cfg.OIDC.PasswordLogin,
		}
		log.Info("single sign-on enabled", "issuer", cfg.OIDC.Issuer, "name", cfg.OIDC.Name, "password_login", cfg.OIDC.PasswordLogin)
	}
	bus := events.NewBus(1024)
	if cfg.Events == "db" {
		// Several processes on one database share their events through it.
		if err := bus.UseDB(ctx, db, events.DBOptions{Log: log}); err != nil {
			return err
		}
		defer bus.Close()
		log.Info("events shared through the database; live co-editing needs all editors of a flow on one process (sticky sessions)")
	}
	files, err := openStorage(cfg)
	if err != nil {
		return err
	}
	log.Info("file storage", "backend", files.Kind())
	studioSvc.SetBlobs(files) // agents' attached files (keys start with agent-files/)
	reg := metrics.New()
	queue := jobs.NewQueue(db, log)
	librarySvc := library.New(db, ids, studioSvc, queue, library.Options{
		Blobs:     blob.Prefix(files, "files/"),
		TmpDir:    filepath.Join(cfg.DataDir, "tmp"),
		MaxUpload: int64(max(cfg.MaxUploadMB, 1)) << 20,
		Log:       log,
		Notify: func(orbitID, typ string, data any) {
			// Publish encodes data itself: passing bytes here would send
			// the console a base64 string instead of the object.
			bus.Publish("orbit:"+orbitID, typ, data)
		},
	})
	defer librarySvc.Close() // writes pending passage hit counts before the database closes
	studioSvc.SetRetriever(libraryRetriever(librarySvc))
	// Website and Notion sources: every request goes through the egress client.
	librarySvc.EnableSources(library.SourceOptions{Keys: keys, NotionURL: cfg.NotionAPIURL,
		GDriveURL: cfg.GDriveAPIURL, GoogleTokenURL: cfg.GoogleTokenURL,
		Client: egress.NewClient(egress.Options{AllowPrivate: cfg.AllowPrivateEgress, RootCAs: roots})})
	flowTools := &flowRunner{} // flows are set up below; they call connectors too
	connectorSvc := connector.New(db, keys, ids,
		egress.NewClient(egress.Options{AllowPrivate: cfg.AllowPrivateEgress, RootCAs: roots}),
		connector.Options{Log: log, Public: egress.NewClient(egress.Options{RootCAs: roots}), Flows: flowTools, PublicURL: cfg.PublicURL,
			Stdio: connector.StdioOptions{Enabled: cfg.MCPStdio, Commands: cfg.MCPStdioCommands, Max: cfg.MCPStdioMax,
				Dir: filepath.Join(cfg.DataDir, "mcp-stdio")},
			Plugins: connector.PluginOptions{Dir: filepath.Join(cfg.DataDir, "plugins")}})
	if cfg.MCPStdio {
		log.Warn("local MCP servers are on: allowed commands run with this server's permissions", "commands", cfg.MCPStdioCommands)
	}
	defer connectorSvc.Close()
	studioSvc.SetToolbox(toolbox{connectorSvc})
	box, err := sandbox.New(filepath.Join(cfg.DataDir, "sandbox"), 4)
	if err != nil {
		return err
	}
	launchSvc := launch.New(db, ids, log)
	fileScan := filescan.New(db, ids, filescan.Options{ClamAddr: cfg.ClamAVAddr, ClamTimeout: cfg.ClamAVTimeout, Log: log})
	librarySvc.SetFileGuard(httpapi.FileGuard(fileScan, int64(max(cfg.MaxUploadMB, 1))<<20))
	studioSvc.SetAnnotator(launchSvc)
	// Content moderation of apps: the "api" checker follows the egress policy; the "model" one goes through the studio's providers.
	moderationSvc := moderation.New(db, keys, ids, moderation.Options{
		Client: egress.NewClient(egress.Options{AllowPrivate: cfg.AllowPrivateEgress, RootCAs: roots}), Models: studioSvc, Log: log})
	studioSvc.SetModerator(moderationSvc)
	billingSvc := billing.New(db, billingClient(cfg.AllowPrivateEgress, roots), billing.Options{
		OperatorEmails: cfg.OperatorEmails,
		Stripe: billing.StripeOptions{SecretKey: cfg.Stripe.SecretKey, WebhookSecret: cfg.Stripe.WebhookSecret,
			APIURL: cfg.Stripe.APIURL, PublicURL: cfg.PublicURL},
	})
	librarySvc.SetGate(billingSvc.Check) // documents and storage limits, for uploads and source syncs
	if len(cfg.OperatorEmails) > 0 {
		log.Info("operator area on", "operators", len(cfg.OperatorEmails), "stripe", billingSvc.StripeEnabled())
		// Emails are not verified at sign-up: an operator address nobody has
		// registered yet could be taken by anyone while sign-up is open.
		for _, e := range cfg.OperatorEmails {
			var n int
			if db.R.QueryRow(`SELECT COUNT(*) FROM accounts WHERE email = ?`, e).Scan(&n) == nil && n == 0 && cfg.AllowSignup {
				log.Warn("operator email has no account yet and sign-up is open: register it now or close sign-up", "email", e)
			}
		}
	}
	waitNotifier := newFlowNotifier() // the channels are set up below
	// Python for the "Python" step: an optional sidecar (container isolation)
	// when its address is set, else the built-in managed runtime. The managed
	// one installs nothing and starts nothing until an operator asks for it.
	pyManager, err := pyruntime.New(pyruntime.Options{
		DataDir: cfg.DataDir, Log: log, Store: pyruntime.NewDBStore(db),
		Archive: cfg.Python.Archive, IndexURL: cfg.Python.IndexURL,
		Warm: cfg.Python.Warm, MaxRuns: cfg.Python.MaxRuns, MemoryMB: cfg.Python.MemoryMB, Network: cfg.Python.Network,
		Disabled: cfg.PythonSidecarURL != "",
		OnChange: func(ready bool) { flow.SetPythonAvailable(ready) },
	})
	if err != nil {
		return err
	}
	defer pyManager.Close() // kills every Python process
	var pySidecar *pysidecar.Client
	var pyBackend pythonBackend = pyManager
	if cfg.PythonSidecarURL != "" {
		pySidecar = pysidecar.New(cfg.PythonSidecarURL, cfg.PythonSidecarToken)
		pyBackend = pySidecar
		log.Info("python step runs on the sidecar; the built-in Python is not used")
	}
	if pySidecar != nil {
		flow.SetPythonAvailable(true)
	}
	flowSvc := flow.New(db, ids, &flowServices{studio: studioSvc, connectors: connectorSvc, box: box, py: pyBackend,
		private: egress.NewClient(egress.Options{AllowPrivate: cfg.AllowPrivateEgress, RootCAs: roots}),
		public:  egress.NewClient(egress.Options{RootCAs: roots})}, flow.Options{Log: log, PublicURL: cfg.PublicURL, Notifier: waitNotifier, Keys: keys, Moderator: moderationSvc,
		Blobs: blob.Prefix(files, "flow-outputs/"), Origin: consoleOrigin()})
	flowTools.flows = flowSvc
	registerMaintenance(queue, ids, launchSvc, flowSvc, connectorSvc, log)
	// Orbits that set a log retention have their older logs moved into archive
	// files once a day (the scheduler hands each tick to one process only; the
	// job also takes a lease per orbit).
	archiveSvc := logarchive.New(db, ids, files, log)
	archiveSvc.TmpDir = filepath.Join(cfg.DataDir, "tmp")
	queue.Register("logarchive.run", func(ctx context.Context, _ jobs.Job) error {
		res, err := archiveSvc.RunAll(ctx)
		log.Info("log archive run", "orbits", res.Orbits, "skipped", res.Skipped, "archives", res.Archives, "records", res.Records, "expired", res.Expired)
		return err
	})
	triggerSvc := trigger.New(db, keys, ids, flowSvc, queue, trigger.Options{Log: log})
	queue.Register(trigger.JobKind, triggerSvc.HandleJob)
	// A triggered run that waited for a person finishes later: the trigger
	// hears how it ended.
	flowSvc.OnFinish(triggerSvc.RunEnded)

	notifySvc := notify.New(db, keys, ids, notify.Options{
		SMTP: notify.SMTP{Host: cfg.SMTP.Host, Port: cfg.SMTP.Port, User: cfg.SMTP.User, Password: cfg.SMTP.Password,
			From: cfg.SMTP.From, TLS: cfg.SMTP.TLS, RootCAs: roots},
		Client:      egress.NewClient(egress.Options{AllowPrivate: cfg.AllowPrivateEgress, RootCAs: roots}),
		TelegramURL: cfg.TelegramAPIURL, Log: log,
	})
	waitNotifier.svc = notifySvc
	if cfg.SMTP.Host != "" {
		log.Info("email notifications on", "smtp_host", cfg.SMTP.Host, "smtp_port", cfg.SMTP.Port, "smtp_tls", cfg.SMTP.TLS)
	}

	reg.AddGauge("mercury_generations_active", "Model answers being generated.", func() float64 { return float64(studioSvc.Active.Load()) })
	reg.AddGauge("mercury_flow_runs_active", "Flow runs in progress.", func() float64 { return float64(flowSvc.Active.Load()) })
	reg.AddGauge("mercury_sse_subscribers", "Open SSE subscriptions.", func() float64 { return float64(bus.Subscribers()) })
	reg.AddGauge("mercury_jobs_done_total", "Jobs completed.", func() float64 { return float64(queue.Stats.Done.Load()) })
	reg.AddGauge("mercury_jobs_failed_total", "Jobs failed permanently.", func() float64 { return float64(queue.Stats.Failed.Load()) })
	reg.AddGauge("mercury_jobs_retried_total", "Job attempts scheduled for retry.", func() float64 { return float64(queue.Stats.Retried.Load()) })
	reg.AddGauge("mercury_db_tx_retries_total", "Transactions repeated after a PostgreSQL serialization failure or deadlock.", func() float64 { return float64(db.TxRetries.Load()) })
	reg.AddGauge("mercury_db_tx_gave_up_total", "Transactions that failed after the last attempt of a repeat.", func() float64 { return float64(db.TxGaveUp.Load()) })

	var wg sync.WaitGroup
	errc := make(chan error, 1)

	if cfg.RunsWorkers() {
		sched := jobs.NewScheduler(queue, log)
		if err := sched.Add("maintenance.cleanup", "@every 1h", "maintenance.cleanup", nil); err != nil {
			return err
		}
		if err := sched.Add("logarchive.run", "@daily", "logarchive.run", nil); err != nil {
			return err
		}
		wg.Add(6)
		go func() { defer wg.Done(); queue.Run(ctx, cfg.Workers) }()
		go func() { defer wg.Done(); librarySvc.RunSources(ctx) }()
		// Documents and sources a shutdown or crash left mid-work.
		go func() { defer wg.Done(); librarySvc.RunRecovery(ctx, 10*time.Minute) }()
		go func() { defer wg.Done(); sched.Run(ctx) }()
		go func() { defer wg.Done(); triggerSvc.Run(ctx) }()
		go func() { defer wg.Done(); flowSvc.RunWaits(ctx) }()
	}

	var srv *http.Server
	// Request contexts come from baseCtx, so a stop can end the streams (SSE) that never finish by themselves.
	baseCtx, baseCancel := context.WithCancel(context.Background())
	defer baseCancel()
	if cfg.RunsHTTP() {
		handler := httpapi.New(httpapi.Deps{
			Log: log, DB: db, Identity: ids, Studio: studioSvc, Library: librarySvc, Connectors: connectorSvc, Flows: flowSvc, Triggers: triggerSvc, Launch: launchSvc, Billing: billingSvc, MaxUpload: int64(max(cfg.MaxUploadMB, 1)) << 20, Bus: bus, Storage: files, Mode: string(cfg.Mode), Metrics: reg, SPA: web.Handler(), EmbedJS: web.EmbedScript(),
			Version: version, PublicURL: cfg.PublicURL, AllowSignup: cfg.AllowSignup, PythonEnabled: pySidecar != nil, Python: pyManager,
			TrustProxy: cfg.TrustProxy, Secure: cfg.SecureCookies, MetricsToken: cfg.MetricsToken, VisitorKey: keys.DeriveKey("visitor-pseudonym-v1"),
			Notify: notifySvc, SSO: sso, MarketIndexes: cfg.MarketplaceIndexes,
			FileScan: fileScan, LogArchive: archiveSvc, Moderation: moderationSvc,
		})
		srv = &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    64 << 10,
			BaseContext:       func(net.Listener) context.Context { return baseCtx },
			// No WriteTimeout: SSE and LLM streams are long-lived.
		}
		ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", cfg.Addr)
		if err != nil {
			return err
		}
		go func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
		log.Info("mercury started", "version", version, "mode", cfg.Mode, "addr", ln.Addr().String(),
			"public_url", cfg.PublicURL, "startup_ms", time.Since(started).Milliseconds())
	} else {
		log.Info("mercury started", "version", version, "mode", cfg.Mode, "workers", cfg.Workers,
			"startup_ms", time.Since(started).Milliseconds())
	}

	// Hand startup garbage (migrations, embed reads) back to the OS before going idle.
	debug.FreeOSMemory()

	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case err := <-errc:
		stop()
		return err
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if srv != nil {
		stopHTTP(shutdownCtx, srv, baseCancel, streamGrace, log)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-shutdownCtx.Done():
		log.Warn("workers did not stop in time")
	}
	log.Info("stopped")
	return nil
}

func registerMaintenance(q *jobs.Queue, ids *identity.Service, launchSvc *launch.Service, flowSvc *flow.Service, connectorSvc *connector.Service, log *slog.Logger) {
	q.Register("maintenance.cleanup", func(ctx context.Context, _ jobs.Job) error {
		jobsDeleted, err := q.Cleanup(ctx, 7*24*time.Hour)
		if err != nil {
			return err
		}
		sessions, err := ids.CleanupExpiredSessions(ctx)
		if err != nil {
			return err
		}
		logs, err := launchSvc.ApplyRetention(ctx)
		if err != nil {
			return err
		}
		// Runs the retention deleted take their big step outputs with them.
		outputs, err := flowSvc.SweepOutputs(ctx)
		if err != nil {
			return err
		}
		plugins, err := connectorSvc.SweepPlugins(ctx)
		if err != nil {
			return err
		}
		log.Info("maintenance cleanup", "plugin_files_deleted", plugins, "jobs_deleted", jobsDeleted, "sessions_deleted", sessions, "logs_deleted", logs, "output_files_deleted", outputs)
		return nil
	})
}

func newLogger(cfg *config.Config) *slog.Logger {
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: level}
	if cfg.LogFormat == "text" {
		return slog.New(slog.NewTextHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, opts))
}

// toolbox lets assistants use connector tools.
type toolbox struct{ c *connector.Service }

func (t toolbox) Known(ctx context.Context, orbitID, id string) (bool, error) {
	if id == connector.Builtin {
		return true, nil
	}
	_, err := t.c.Lookup(ctx, orbitID, id)
	if errors.Is(err, identity.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (t toolbox) Bind(ctx context.Context, orbitID string, refs []studio.ToolRef) ([]studio.AgentTool, error) {
	in := make([]connector.Ref, len(refs))
	for i, r := range refs {
		in[i] = connector.Ref{Connector: r.Connector, Tools: r.Tools}
	}
	bound, err := t.c.Bind(ctx, orbitID, in)
	if err != nil {
		return nil, err
	}
	out := make([]studio.AgentTool, len(bound))
	for i, b := range bound {
		run := b.Run
		out[i] = studio.AgentTool{Tool: b.Tool, Title: b.Title, Source: b.ConnectorName,
			Run: func(ctx context.Context, args json.RawMessage) (string, bool, error) {
				res, err := run(ctx, args)
				if err != nil {
					if ctx.Err() != nil {
						return "", true, ctx.Err()
					}
					return connector.Describe(err), true, nil
				}
				return res.Text, res.IsError, nil
			}}
	}
	return out, nil
}

// libraryRetriever lets assistants search libraries.
func libraryRetriever(lib *library.Service) studio.Retriever {
	return func(ctx context.Context, orbitID string, o studio.RetrieveOptions) ([]studio.Citation, error) {
		res, err := lib.Retrieve(ctx, orbitID, o.Libraries, library.Query{Text: o.Query, TopK: o.TopK, MinScore: o.MinScore, Filter: o.Filter})
		if err != nil {
			return nil, err
		}
		out := make([]studio.Citation, len(res.Hits))
		for i, h := range res.Hits {
			out[i] = studio.Citation{DocumentID: h.DocumentID, DocumentName: h.DocumentName, LibraryID: h.LibraryID,
				Page: h.Page, Score: h.Score, Content: h.Content}
		}
		return out, nil
	}
}

// openStorage opens the file backend: the data directory (default; existing
// files keep their paths) or an S3-compatible bucket.
func openStorage(cfg *config.Config) (blob.Store, error) {
	st := cfg.Storage
	if st.Kind != "s3" {
		return blob.NewFS(cfg.DataDir), nil
	}
	return blob.NewS3(blob.S3Config{Endpoint: st.S3Endpoint, Bucket: st.S3Bucket, Region: st.S3Region,
		AccessKey: st.S3AccessKey, SecretKey: st.S3SecretKey, Prefix: st.S3Prefix, PathStyle: st.S3PathStyle})
}

// billingClient is the client for Stripe. The real API is public; a private
// address (a proxy, a test double set in MERCURY_STRIPE_API_URL) works only
// when private egress is allowed, and link-local and metadata stay blocked.
func billingClient(allowPrivate bool, roots *x509.CertPool) *http.Client {
	return egress.NewClient(egress.Options{AllowPrivate: allowPrivate, RootCAs: roots})
}
