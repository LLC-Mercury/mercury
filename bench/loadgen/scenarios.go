package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// target is the set of API replicas the client spreads requests over,
// round-robin, the way a balancer would. With eject on, a replica that
// refuses a connection is skipped for a few seconds (a balancer's health check).
type target struct {
	bases []string
	hc    *http.Client
	fx    *fixture
	rr    atomic.Uint64
	eject bool
	until []atomic.Int64 // unix nano until which a replica is skipped
}

func newTarget(bases []string, fx *fixture, eject bool) *target {
	return &target{bases: bases, hc: newHTTPClient(), fx: fx, eject: eject, until: make([]atomic.Int64, len(bases))}
}

func (t *target) pick() (int, string) {
	n := uint64(len(t.bases))
	for try := uint64(0); try < n; try++ {
		i := int(t.rr.Add(1) % n) //nolint:gosec // bench helper: the value is bounded by the modulus or slice length
		if t.eject && time.Now().UnixNano() < t.until[i].Load() {
			continue
		}
		return i, t.bases[i]
	}
	i := int(t.rr.Add(1) % n) //nolint:gosec // bench helper: the value is bounded by the modulus or slice length
	return i, t.bases[i]
}

func (t *target) failed(i int, err error) {
	if t.eject && err != nil && strings.Contains(err.Error(), "refused") {
		t.until[i].Store(time.Now().Add(5 * time.Second).UnixNano())
	}
}

type op func(t *target, rng *rand.Rand) sample

func words(rng *rand.Rand, n int) string {
	w := make([]string, n)
	for i := range w {
		w[i] = vocab[rng.IntN(len(vocab))]
	}
	return strings.Join(w, " ")
}

// chatOp is one Service API chat turn, streamed; it ends at the final event.
func chatOp(t *target, rng *rand.Rand) sample {
	i, base := t.pick()
	user := fmt.Sprintf("u%d", rng.IntN(500))
	key := t.fx.ChatKeys[rng.IntN(len(t.fx.ChatKeys))]
	body, _ := json.Marshal(map[string]any{"query": words(rng, 8), "user": user, "stream": true})
	s := sample{op: "chat", replica: i}
	start := time.Now()
	req, _ := http.NewRequestWithContext(context.Background(), "POST", base+"/api/v1/service/chat?user="+user, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	resp, err := t.hc.Do(req.WithContext(ctx))
	if err != nil {
		t.failed(i, err)
		s.err, s.dur = errKind(err), time.Since(start)
		return s
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		s.err, s.dur = fmt.Sprintf("http %d %s", resp.StatusCode, errCode(b)), time.Since(start)
		return s
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	ev := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			ev = line[7:]
			if ev == "message" && s.ttfb == 0 {
				s.ttfb = time.Since(start)
			}
		case strings.HasPrefix(line, "data: "):
			switch ev {
			case "message_end":
				s.ok, s.dur = true, time.Since(start)
				_, _ = io.Copy(io.Discard, resp.Body)
				return s
			case "error":
				s.err, s.dur = "sse error "+errCode([]byte(line[6:])), time.Since(start)
				return s
			}
		}
	}
	s.err, s.dur = "stream ended without final event", time.Since(start)
	return s
}

// searchOp is one library search through the console API.
func searchOp(t *target, rng *rand.Rand) sample {
	i, base := t.pick()
	body, _ := json.Marshal(map[string]any{"query": words(rng, 3), "top_k": 5})
	s := sample{op: "search", replica: i}
	start := time.Now()
	req, _ := http.NewRequestWithContext(context.Background(), "POST", base+"/api/v1/orbits/"+t.fx.OrbitID+"/libraries/"+t.fx.LibraryID+"/search", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+t.fx.Token)
	resp, err := t.hc.Do(req)
	if err != nil {
		t.failed(i, err)
		s.err, s.dur = errKind(err), time.Since(start)
		return s
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	s.dur = time.Since(start)
	if resp.StatusCode != 200 {
		s.err = fmt.Sprintf("http %d %s", resp.StatusCode, errCode(b))
		return s
	}
	var out struct {
		Hits []json.RawMessage `json:"hits"`
	}
	if json.Unmarshal(b, &out) != nil || len(out.Hits) == 0 {
		s.err = "search returned no hits"
		return s
	}
	s.ok = true
	return s
}

// flowOp runs the published flow (start -> model -> end) through the Service API, blocking.
func flowOp(t *target, rng *rand.Rand) sample {
	i, base := t.pick()
	key := t.fx.FlowKeys[rng.IntN(len(t.fx.FlowKeys))]
	body, _ := json.Marshal(map[string]any{"inputs": map[string]any{"text": words(rng, 8)}, "user": fmt.Sprintf("u%d", rng.IntN(500)), "stream": false})
	s := sample{op: "flow", replica: i}
	start := time.Now()
	req, _ := http.NewRequestWithContext(context.Background(), "POST", base+"/api/v1/service/flows/run", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	resp, err := t.hc.Do(req.WithContext(ctx))
	if err != nil {
		t.failed(i, err)
		s.err, s.dur = errKind(err), time.Since(start)
		return s
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	s.dur = time.Since(start)
	if resp.StatusCode != 200 {
		s.err = fmt.Sprintf("http %d %s", resp.StatusCode, errCode(b))
		return s
	}
	var out struct {
		Status  string         `json:"status"`
		Outputs map[string]any `json:"outputs"`
	}
	if json.Unmarshal(b, &out) != nil || out.Status != "succeeded" && out.Status != "done" || out.Outputs["result"] == nil {
		s.err = "flow status " + out.Status
		return s
	}
	s.ok = true
	return s
}

// mixedOp picks chat, search or flow per request: 50/35/15.
func mixedOp(t *target, rng *rand.Rand) sample {
	switch n := rng.IntN(100); {
	case n < 50:
		return chatOp(t, rng)
	case n < 85:
		return searchOp(t, rng)
	default:
		return flowOp(t, rng)
	}
}

func errKind(err error) string {
	m := err.Error()
	switch {
	case strings.Contains(m, "refused"):
		return "connection refused"
	case strings.Contains(m, "deadline") || strings.Contains(m, "timeout"):
		return "timeout"
	case strings.Contains(m, "EOF") || strings.Contains(m, "reset") || strings.Contains(m, "closed") || strings.Contains(m, "forcibly"):
		return "connection broken"
	}
	if len(m) > 60 {
		m = m[:60]
	}
	return m
}

func errCode(b []byte) string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		Code string `json:"code"`
	}
	if json.Unmarshal(b, &e) == nil {
		if e.Error.Code != "" {
			return e.Error.Code
		}
		return e.Code
	}
	return ""
}

// runLoad runs fn from conc workers for warmup+dur and returns the samples of
// the measured part (after warmup). at is relative to the start of the run;
// onTick, when set, is called once a second with the elapsed time.
func runLoad(t *target, fn op, conc int, warmup, dur time.Duration, onTick func(time.Duration)) []sample {
	start := time.Now()
	end := start.Add(warmup + dur)
	var wg sync.WaitGroup
	parts := make([][]sample, conc)
	for w := 0; w < conc; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(w)+1, uint64(time.Now().UnixNano()))) //nolint:gosec // load generator data: reproducible pseudo-random numbers, not security-sensitive
			for time.Now().Before(end) {
				s := fn(t, rng)
				s.at = time.Since(start)
				// A request that began before the measured part is not counted in it.
				if s.at-s.dur >= warmup {
					parts[w] = append(parts[w], s)
				}
				if !s.ok {
					time.Sleep(50 * time.Millisecond) // a client that gets an error does not retry at once
				}
			}
		}()
	}
	if onTick != nil {
		done := make(chan struct{})
		go func() {
			tk := time.NewTicker(time.Second)
			defer tk.Stop()
			for {
				select {
				case <-done:
					return
				case <-tk.C:
					onTick(time.Since(start))
				}
			}
		}()
		defer close(done)
	}
	wg.Wait()
	var all []sample
	for _, p := range parts {
		all = append(all, p...)
	}
	return all
}
