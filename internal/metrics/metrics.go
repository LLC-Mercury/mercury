// Package metrics exposes a small Prometheus text endpoint without the client library.
package metrics

import (
	"fmt"
	"io"
	"runtime"
	"runtime/metrics"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Gauge is a callback evaluated at scrape time.
type Gauge func() float64

// Registry holds HTTP counters and named gauges.
type Registry struct {
	start time.Time

	mu       sync.Mutex
	requests map[string]*atomic.Int64 // key: method|class
	durSumMs atomic.Int64
	durCount atomic.Int64
	gauges   map[string]Gauge
	help     map[string]string
}

// New creates a registry.
func New() *Registry {
	return &Registry{start: time.Now(), requests: map[string]*atomic.Int64{}, gauges: map[string]Gauge{}, help: map[string]string{}}
}

// ObserveHTTP records one request.
func (r *Registry) ObserveHTTP(method string, status int, d time.Duration) {
	key := method + "|" + fmt.Sprintf("%dxx", status/100)
	r.mu.Lock()
	c, ok := r.requests[key]
	if !ok {
		c = new(atomic.Int64)
		r.requests[key] = c
	}
	r.mu.Unlock()
	c.Add(1)
	r.durSumMs.Add(d.Milliseconds())
	r.durCount.Add(1)
}

// AddGauge registers a gauge (or counter) read at scrape time.
func (r *Registry) AddGauge(name, help string, g Gauge) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gauges[name] = g
	r.help[name] = help
}

var runtimeSamples = []struct{ metric, name, help string }{
	{"/memory/classes/heap/objects:bytes", "mercury_go_heap_objects_bytes", "Bytes in live heap objects."},
	{"/memory/classes/total:bytes", "mercury_go_memory_total_bytes", "All memory mapped by the Go runtime."},
	{"/sched/goroutines:goroutines", "mercury_go_goroutines", "Live goroutines."},
	{"/gc/cycles/total:gc-cycles", "mercury_go_gc_cycles_total", "Completed GC cycles."},
}

// Write renders all metrics in Prometheus text format.
func (r *Registry) Write(w io.Writer) {
	_, _ = fmt.Fprintf(w, "# HELP mercury_uptime_seconds Process uptime.\n# TYPE mercury_uptime_seconds gauge\nmercury_uptime_seconds %.0f\n",
		time.Since(r.start).Seconds())

	samples := make([]metrics.Sample, len(runtimeSamples))
	for i, s := range runtimeSamples {
		samples[i].Name = s.metric
	}
	metrics.Read(samples)
	for i, s := range runtimeSamples {
		var v float64
		switch samples[i].Value.Kind() {
		case metrics.KindUint64:
			v = float64(samples[i].Value.Uint64())
		case metrics.KindFloat64:
			v = samples[i].Value.Float64()
		}
		_, _ = fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n%s %.0f\n", s.name, s.help, s.name, s.name, v)
	}
	_, _ = fmt.Fprintf(w, "# TYPE mercury_go_maxprocs gauge\nmercury_go_maxprocs %d\n", runtime.GOMAXPROCS(0))

	r.mu.Lock()
	keys := make([]string, 0, len(r.requests))
	for k := range r.requests {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	_, _ = fmt.Fprint(w, "# HELP mercury_http_requests_total HTTP requests by method and status class.\n# TYPE mercury_http_requests_total counter\n")
	for _, k := range keys {
		var method, class string
		for i := range k {
			if k[i] == '|' {
				method, class = k[:i], k[i+1:]
				break
			}
		}
		_, _ = fmt.Fprintf(w, "mercury_http_requests_total{method=%q,status=%q} %d\n", method, class, r.requests[k].Load())
	}
	names := make([]string, 0, len(r.gauges))
	for n := range r.gauges {
		names = append(names, n)
	}
	sort.Strings(names)
	gauges := make([]Gauge, len(names))
	helps := make([]string, len(names))
	for i, n := range names {
		gauges[i], helps[i] = r.gauges[n], r.help[n]
	}
	r.mu.Unlock()

	_, _ = fmt.Fprintf(w, "# TYPE mercury_http_request_duration_ms_sum counter\nmercury_http_request_duration_ms_sum %d\n", r.durSumMs.Load())
	_, _ = fmt.Fprintf(w, "# TYPE mercury_http_request_duration_ms_count counter\nmercury_http_request_duration_ms_count %d\n", r.durCount.Load())
	for i, n := range names {
		_, _ = fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n%s %g\n", n, helps[i], n, n, gauges[i]())
	}
}
