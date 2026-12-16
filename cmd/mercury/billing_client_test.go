package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"mercury/internal/egress"
)

func TestBillingClientHonoursPrivateEgress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	if _, err := billingClient(false, nil).Get(srv.URL); !errors.Is(err, egress.ErrBlocked) {
		t.Fatalf("private address without the flag: %v", err)
	}
	resp, err := billingClient(true, nil).Get(srv.URL)
	if err != nil {
		t.Fatalf("private address with the flag: %v", err)
	}
	resp.Body.Close()
	if _, err := billingClient(true, nil).Get("http://169.254.169.254/"); !errors.Is(err, egress.ErrBlocked) {
		t.Fatalf("metadata address must stay blocked: %v", err)
	}
}
