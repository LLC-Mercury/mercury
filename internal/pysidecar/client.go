// Package pysidecar is the client of the optional Python sidecar: a small
// HTTP service (sidecar/python/mercury_sidecar.py is the reference one) that
// runs the code of a "Python" flow step. The protocol is in docs/python.md.
//
// The address is set by the server's operator, so the client is a plain one:
// it may reach private networks, and it never follows redirects.
package pysidecar

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// DefaultTimeout is used when a step gives none; MaxTimeout is the most
	// a step may ask for.
	DefaultTimeout = 5 * time.Second
	MaxTimeout     = 30 * time.Second
	// grace is how much longer than the step's timeout the client waits, so
	// the sidecar can report its own timeout.
	grace = 5 * time.Second
	// maxResponse bounds what is read back from the sidecar.
	maxResponse = 32 << 20
)

// Error codes, stable for traces and error branches.
const (
	CodeUnavailable = "python_unavailable"
	CodeTimeout     = "python_timeout"
	CodeError       = "python_error"
)

// Error is a failed Python run.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string     { return e.Message }
func (e *Error) ErrorCode() string { return e.Code }

// Client talks to one sidecar.
type Client struct {
	url   string
	token string
	http  *http.Client
}

// New returns a client for the sidecar at baseURL. The token, when not
// empty, is sent as a bearer token.
func New(baseURL, token string) *Client {
	return &Client{
		url: strings.TrimRight(baseURL, "/"), token: token,
		http: &http.Client{
			// No overall timeout here: each call sets its own deadline.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Health is what the sidecar reports about itself.
type Health struct {
	OK       bool     `json:"ok"`
	Python   string   `json:"python"`
	Platform string   `json:"platform,omitempty"`
	Packages []string `json:"packages,omitempty"`
	Limits   struct {
		MemoryMB       int `json:"memory_mb"`
		MaxJobs        int `json:"max_jobs"`
		MaxTimeoutMS   int `json:"max_timeout_ms"`
		MaxOutputBytes int `json:"max_output_bytes"`
	} `json:"limits"`
}

// Health asks GET /health.
func (c *Client) Health(ctx context.Context) (*Health, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := c.request(ctx, http.MethodGet, "/health", nil)
	if err != nil {
		return nil, err
	}
	body, status, err := c.do(req)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, unavailable(status, body)
	}
	var h Health
	if err := json.Unmarshal(body, &h); err != nil {
		return nil, &Error{CodeUnavailable, "the Python sidecar answered with something that is not its health report"}
	}
	return &h, nil
}

type runRequest struct {
	Code      string         `json:"code"`
	Inputs    map[string]any `json:"inputs"`
	TimeoutMS int            `json:"timeout_ms"`
}

type runResponse struct {
	Outputs map[string]any `json:"outputs"`
	Logs    string         `json:"logs"`
	Error   *struct {
		Kind    string `json:"kind"` // timeout | error
		Message string `json:"message"`
	} `json:"error"`
}

// Run runs code (it defines main(inputs)) with the inputs. It returns the
// dict main returned and what the code printed. A timeout of 0 means
// DefaultTimeout; one over MaxTimeout is cut to it.
func (c *Client) Run(ctx context.Context, code string, inputs map[string]any, timeout time.Duration) (map[string]any, string, error) {
	switch {
	case timeout <= 0:
		timeout = DefaultTimeout
	case timeout > MaxTimeout:
		timeout = MaxTimeout
	}
	if inputs == nil {
		inputs = map[string]any{}
	}
	payload, err := json.Marshal(runRequest{Code: code, Inputs: inputs, TimeoutMS: int(timeout.Milliseconds())})
	if err != nil {
		return nil, "", &Error{CodeError, "the inputs cannot be sent to Python: " + err.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+grace)
	defer cancel()
	req, err := c.request(ctx, http.MethodPost, "/run", bytes.NewReader(payload))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	body, status, err := c.do(req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, "", &Error{CodeTimeout, fmt.Sprintf("the Python sidecar did not answer within %s", timeout+grace)}
		}
		return nil, "", err
	}
	if status != http.StatusOK {
		return nil, "", unavailable(status, body)
	}
	var out runResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, "", &Error{CodeUnavailable, "the Python sidecar answered with something that is not its reply"}
	}
	if out.Error != nil {
		code := CodeError
		if out.Error.Kind == "timeout" {
			code = CodeTimeout
		}
		return nil, out.Logs, &Error{code, out.Error.Message}
	}
	if out.Outputs == nil {
		return nil, out.Logs, &Error{CodeError, "main did not return a dict"}
	}
	return out.Outputs, out.Logs, nil
}

func (c *Client) request(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, body)
	if err != nil {
		return nil, &Error{CodeUnavailable, "the Python sidecar address is not valid"}
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	req.Header.Set("Accept", "application/json")
	return req, nil
}

func (c *Client) do(req *http.Request) ([]byte, int, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(req.Context().Err(), context.Canceled) {
			return nil, 0, req.Context().Err()
		}
		if errors.Is(req.Context().Err(), context.DeadlineExceeded) {
			return nil, 0, context.DeadlineExceeded
		}
		return nil, 0, &Error{CodeUnavailable, "the Python sidecar cannot be reached: " + shortErr(err)}
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, 0, &Error{CodeUnavailable, "reading the Python sidecar's answer failed"}
	}
	if len(body) > maxResponse {
		return nil, 0, &Error{CodeError, "the Python result is over 32 MB"}
	}
	return body, resp.StatusCode, nil
}

// unavailable describes a reply that is not a result.
func unavailable(status int, body []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return &Error{CodeUnavailable, "the Python sidecar refused the token (MERCURY_PYTHON_SIDECAR_TOKEN)"}
	case http.StatusTooManyRequests:
		return &Error{CodeUnavailable, "the Python sidecar is busy: too many jobs at once"}
	case http.StatusRequestEntityTooLarge:
		return &Error{CodeError, "the code and inputs are too big for the Python sidecar"}
	}
	msg := fmt.Sprintf("the Python sidecar answered with status %d", status)
	if e.Error != "" {
		msg += ": " + e.Error
	}
	return &Error{CodeUnavailable, msg}
}

// shortErr drops the URL from a transport error, keeping the cause.
func shortErr(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 {
		s = s[i+2:]
	}
	return s
}
