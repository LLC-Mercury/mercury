package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// healthcheck is the subcommand "mercury healthcheck". It asks the server on
// this machine for /healthz and fails if the answer is not 200 within a few
// seconds. The container image has no shell and no curl, so Docker and
// Kubernetes call the binary itself. MERCURY_ADDR names the port, as for the
// server; a missing host or a wildcard host means this machine.
func healthcheck() error {
	addr := os.Getenv("MERCURY_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	return checkHealth(ctx, healthURL(addr))
}

// healthURL is the /healthz address for a listen address such as ":8080",
// "0.0.0.0:8080", "[::]:8080" or "127.0.0.1:9000".
func healthURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		// Only a port, or something unusable: let the request fail with a clear message.
		host, port = "", strings.TrimPrefix(addr, ":")
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz"
}

func checkHealth(ctx context.Context, target string) error {
	//nolint:gosec // the address is this machine's own listen address from MERCURY_ADDR, set by the operator
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	//nolint:gosec // see above
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", target, resp.Status)
	}
	return nil
}
