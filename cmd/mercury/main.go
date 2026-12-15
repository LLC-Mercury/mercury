// Command mercury runs the Mercury platform: API, console, background workers and cron
// in one process (mode "all"), or split into "api" and "worker" processes for scale.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"mercury/internal/config"
	"mercury/internal/egress"
	"mercury/internal/events"
	"mercury/internal/httpapi"
	"mercury/internal/identity"
	"mercury/internal/jobs"
	"mercury/internal/memlimit"
	"mercury/internal/metrics"
	"mercury/internal/secrets"
	"mercury/internal/store"
	"mercury/internal/studio"
	"mercury/internal/web"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println("mercury", version)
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

	db, err := store.Open(ctx, cfg.DatabasePath)
	if err != nil {
		return err
	}
	defer db.Close()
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
	bus := events.NewBus(1024)
	reg := metrics.New()
	queue := jobs.NewQueue(db, log)
	registerMaintenance(queue, ids, log)

	reg.AddGauge("mercury_generations_active", "Model answers being generated.", func() float64 { return float64(studioSvc.Active.Load()) })
	reg.AddGauge("mercury_sse_subscribers", "Open SSE subscriptions.", func() float64 { return float64(bus.Subscribers()) })
	reg.AddGauge("mercury_jobs_done_total", "Jobs completed.", func() float64 { return float64(queue.Stats.Done.Load()) })
	reg.AddGauge("mercury_jobs_failed_total", "Jobs failed permanently.", func() float64 { return float64(queue.Stats.Failed.Load()) })
	reg.AddGauge("mercury_jobs_retried_total", "Job attempts scheduled for retry.", func() float64 { return float64(queue.Stats.Retried.Load()) })

	var wg sync.WaitGroup
	errc := make(chan error, 1)

	if cfg.RunsWorkers() {
		sched := jobs.NewScheduler(queue, log)
		if err := sched.Add("maintenance.cleanup", "@every 1h", "maintenance.cleanup", nil); err != nil {
			return err
		}
		wg.Add(2)
		go func() { defer wg.Done(); queue.Run(ctx, cfg.Workers) }()
		go func() { defer wg.Done(); sched.Run(ctx) }()
	}

	var srv *http.Server
	if cfg.RunsHTTP() {
		handler := httpapi.New(httpapi.Deps{
			Log: log, DB: db, Identity: ids, Studio: studioSvc, Bus: bus, Metrics: reg, SPA: web.Handler(),
			Version: version, PublicURL: cfg.PublicURL, AllowSignup: cfg.AllowSignup,
			TrustProxy: cfg.TrustProxy, Secure: cfg.SecureCookies, MetricsToken: cfg.MetricsToken,
		})
		srv = &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    64 << 10,
			// No WriteTimeout: SSE and LLM streams are long-lived.
		}
		ln, err := net.Listen("tcp", cfg.Addr)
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

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if srv != nil {
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Warn("http shutdown", "err", err)
		}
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

func registerMaintenance(q *jobs.Queue, ids *identity.Service, log *slog.Logger) {
	q.Register("maintenance.cleanup", func(ctx context.Context, _ jobs.Job) error {
		jobsDeleted, err := q.Cleanup(ctx, 7*24*time.Hour)
		if err != nil {
			return err
		}
		sessions, err := ids.CleanupExpiredSessions(ctx)
		if err != nil {
			return err
		}
		log.Info("maintenance cleanup", "jobs_deleted", jobsDeleted, "sessions_deleted", sessions)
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
