package pysidecar

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func fake(t *testing.T, token string, run func(w http.ResponseWriter, r runRequest)) *Client {
	t.Helper()
	mux := http.NewServeMux()
	auth := func(w http.ResponseWriter, r *http.Request) bool {
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		return true
	}
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if auth(w, r) {
			_, _ = w.Write([]byte(`{"ok":true,"python":"3.12.1","packages":["numpy 2.0"],"limits":{"memory_mb":512}}`))
		}
	})
	mux.HandleFunc("POST /run", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		var in runRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		run(w, in)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return New(srv.URL+"/", token)
}

func code(t *testing.T, err error) string {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("not a sidecar error: %v", err)
	}
	return e.Code
}

func TestRunSuccess(t *testing.T) {
	c := fake(t, "s3cret", func(w http.ResponseWriter, r runRequest) {
		if r.TimeoutMS != 2000 || r.Inputs["n"] != float64(3) {
			t.Errorf("request: %+v", r)
		}
		_, _ = w.Write([]byte(`{"outputs":{"v":6},"logs":"hi\n","error":null}`))
	})
	c.token = "s3cret"
	out, logs, err := c.Run(context.Background(), "def main(i): ...", map[string]any{"n": 3}, 2*time.Second)
	if err != nil || out["v"] != float64(6) || logs != "hi\n" {
		t.Fatalf("%v %v %q", out, err, logs)
	}
}

func TestRunErrors(t *testing.T) {
	cases := map[string]struct {
		body, want string
	}{
		"python error": {`{"outputs":null,"logs":"x","error":{"kind":"error","message":"boom"}}`, CodeError},
		"timeout":      {`{"outputs":null,"logs":"","error":{"kind":"timeout","message":"too slow"}}`, CodeTimeout},
		"no dict":      {`{"outputs":null,"logs":"","error":null}`, CodeError},
		"garbage":      {`<html>`, CodeUnavailable},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := fake(t, "", func(w http.ResponseWriter, _ runRequest) { _, _ = w.Write([]byte(tc.body)) })
			_, _, err := c.Run(context.Background(), "x", nil, 0)
			if got := code(t, err); got != tc.want {
				t.Fatalf("code %s, want %s (%v)", got, tc.want, err)
			}
		})
	}
}

func TestRunLogsOnFailure(t *testing.T) {
	c := fake(t, "", func(w http.ResponseWriter, _ runRequest) {
		_, _ = w.Write([]byte(`{"logs":"before","error":{"kind":"error","message":"boom"}}`))
	})
	_, logs, err := c.Run(context.Background(), "x", nil, 0)
	if err == nil || logs != "before" {
		t.Fatalf("%v %q", err, logs)
	}
}

func TestWrongTokenAndBusyAndDown(t *testing.T) {
	c := fake(t, "right", func(w http.ResponseWriter, _ runRequest) {})
	c.token = "wrong"
	_, _, err := c.Run(context.Background(), "x", nil, 0)
	if code(t, err) != CodeUnavailable {
		t.Fatalf("%v", err)
	}
	busy := fake(t, "", func(w http.ResponseWriter, _ runRequest) { w.WriteHeader(http.StatusTooManyRequests) })
	if _, _, err := busy.Run(context.Background(), "x", nil, 0); code(t, err) != CodeUnavailable {
		t.Fatalf("%v", err)
	}
	down := New("http://127.0.0.1:1", "")
	if _, _, err := down.Run(context.Background(), "x", nil, 0); code(t, err) != CodeUnavailable {
		t.Fatalf("%v", err)
	}
}

func TestRunStopsWithContext(t *testing.T) {
	c := fake(t, "", func(w http.ResponseWriter, _ runRequest) { time.Sleep(2 * time.Second) })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := c.Run(ctx, "x", nil, 0)
	if err == nil || time.Since(start) > time.Second {
		t.Fatalf("%v after %s", err, time.Since(start))
	}
}

func TestHealth(t *testing.T) {
	c := fake(t, "", func(http.ResponseWriter, runRequest) {})
	h, err := c.Health(context.Background())
	if err != nil || h.Python != "3.12.1" || len(h.Packages) != 1 || h.Limits.MemoryMB != 512 {
		t.Fatalf("%+v %v", h, err)
	}
}
