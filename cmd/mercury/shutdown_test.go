package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"
)

// An open event stream (SSE) must not hold the stop until its timeout.
func TestStopHTTPCutsOpenStreams(t *testing.T) {
	base, baseCancel := context.WithCancel(context.Background())
	defer baseCancel()
	started := make(chan struct{})
	srv := &http.Server{
		BaseContext: func(net.Listener) context.Context { return base },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "retry: 3000\n\n")
			w.(http.Flusher).Flush()
			close(started)
			<-r.Context().Done() // like the console's event stream
		}),
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()

	resp, err := http.Get("http://" + ln.Addr().String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	t0 := time.Now()
	stopHTTP(ctx, srv, baseCancel, 100*time.Millisecond, slog.New(slog.DiscardHandler))
	if d := time.Since(t0); d > 3*time.Second {
		t.Fatalf("stop took %v with a stream open", d)
	}
	if ctx.Err() != nil {
		t.Fatal("stop used the whole timeout")
	}
	// The client sees the stream end.
	_, _ = bufio.NewReader(resp.Body).ReadString(0)
}

// A handler that ignores its context is cut when the timeout ends.
func TestStopHTTPClosesStubbornRequests(t *testing.T) {
	base, baseCancel := context.WithCancel(context.Background())
	defer baseCancel()
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	srv := &http.Server{
		BaseContext: func(net.Listener) context.Context { return base },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			<-release
		}),
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	errc := make(chan error, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/")
		if err == nil {
			_ = resp.Body.Close()
		}
		errc <- err
	}()
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	stopHTTP(ctx, srv, baseCancel, 50*time.Millisecond, slog.New(slog.DiscardHandler))
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("the request should have been cut")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the connection stayed open")
	}
}
