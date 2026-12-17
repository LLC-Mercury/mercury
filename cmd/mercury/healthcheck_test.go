package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthURL(t *testing.T) {
	for in, want := range map[string]string{
		":8080":          "http://127.0.0.1:8080/healthz",
		"0.0.0.0:9000":   "http://127.0.0.1:9000/healthz",
		"[::]:9000":      "http://127.0.0.1:9000/healthz",
		"127.0.0.1:7000": "http://127.0.0.1:7000/healthz",
		"[::1]:7000":     "http://[::1]:7000/healthz",
		"10.1.2.3:80":    "http://10.1.2.3:80/healthz",
		"8080":           "http://127.0.0.1:8080/healthz",
	} {
		if got := healthURL(in); got != want {
			t.Errorf("healthURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCheckHealth(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer ok.Close()
	if err := checkHealth(context.Background(), ok.URL+"/healthz"); err != nil {
		t.Fatal(err)
	}
	if err := checkHealth(context.Background(), ok.URL+"/other"); err == nil {
		t.Fatal("a 404 must fail the check")
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer bad.Close()
	if err := checkHealth(context.Background(), bad.URL+"/healthz"); err == nil {
		t.Fatal("a 503 must fail the check")
	}
	url := ok.URL + "/healthz"
	ok.Close()
	if err := checkHealth(context.Background(), url); err == nil {
		t.Fatal("a closed server must fail the check")
	}
}

func TestHealthcheckUsesMercuryAddr(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()
	t.Setenv("MERCURY_ADDR", srv.Listener.Addr().String())
	if err := healthcheck(); err != nil {
		t.Fatal(err)
	}
	srv.Close()
	if err := healthcheck(); err == nil {
		t.Fatal("expected a failure with no server")
	}
}
