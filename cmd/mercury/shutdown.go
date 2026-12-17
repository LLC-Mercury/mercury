package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

// Shutdown timing. Docker waits 10 s after SIGTERM before it kills the
// container, so the whole stop (HTTP, then workers) must fit under that.
const (
	// shutdownTimeout bounds the whole stop.
	shutdownTimeout = 8 * time.Second
	// streamGrace is how long open requests may finish on their own. After
	// that the streams still open (the console's event stream never ends by
	// itself) are cut so the stop does not wait for them.
	streamGrace = 3 * time.Second
)

// stopHTTP stops the server: it refuses new connections at once, lets
// requests in flight finish for streamGrace, then cancels the request
// contexts of the rest (baseCancel) and, if they still do not leave before
// ctx ends, closes their connections.
func stopHTTP(ctx context.Context, srv *http.Server, baseCancel context.CancelFunc, grace time.Duration, log *slog.Logger) {
	cut := time.AfterFunc(grace, baseCancel)
	defer cut.Stop()
	err := srv.Shutdown(ctx)
	baseCancel()
	if err == nil {
		return
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		log.Warn("http shutdown", "err", err)
	}
	_ = srv.Close()
}
