package main

import (
	"sort"
	"time"
)

// sample is one finished request.
type sample struct {
	op      string
	replica int
	at      time.Duration // since the start of the run
	dur     time.Duration
	ttfb    time.Duration // chat: first answer text
	ok      bool
	err     string
}

// summary is what a scenario reports.
type summary struct {
	Name     string         `json:"name"`
	Requests int            `json:"requests"`
	Errors   int            `json:"errors"`
	ErrRate  float64        `json:"error_rate"`
	RPS      float64        `json:"rps"`
	P50      float64        `json:"p50_ms"`
	P95      float64        `json:"p95_ms"`
	P99      float64        `json:"p99_ms"`
	Max      float64        `json:"max_ms"`
	TTFTP50  float64        `json:"ttft_p50_ms,omitempty"`
	TTFTP95  float64        `json:"ttft_p95_ms,omitempty"`
	ErrKinds map[string]int `json:"error_kinds,omitempty"`
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func pct(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := int(float64(len(sorted)-1) * p)
	return sorted[i]
}

// summarize reports the samples of the measured window (length window).
// Latencies are of successful requests; errors count toward the rate only.
func summarize(name string, ss []sample, window time.Duration) summary {
	s := summary{Name: name, Requests: len(ss)}
	var lat, ttft []time.Duration
	for _, x := range ss {
		if !x.ok {
			s.Errors++
			if s.ErrKinds == nil {
				s.ErrKinds = map[string]int{}
			}
			s.ErrKinds[x.err]++
			continue
		}
		lat = append(lat, x.dur)
		if x.ttfb > 0 {
			ttft = append(ttft, x.ttfb)
		}
	}
	if s.Requests > 0 {
		s.ErrRate = float64(s.Errors) / float64(s.Requests)
	}
	s.RPS = float64(len(lat)) / window.Seconds()
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	sort.Slice(ttft, func(i, j int) bool { return ttft[i] < ttft[j] })
	s.P50, s.P95, s.P99 = ms(pct(lat, .5)), ms(pct(lat, .95)), ms(pct(lat, .99))
	if len(lat) > 0 {
		s.Max = ms(lat[len(lat)-1])
	}
	if len(ttft) > 0 {
		s.TTFTP50, s.TTFTP95 = ms(pct(ttft, .5)), ms(pct(ttft, .95))
	}
	return s
}
