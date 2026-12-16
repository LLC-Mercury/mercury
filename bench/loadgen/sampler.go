package main

import (
	"os"
	"sync"
	"time"
)

type reading struct {
	at  time.Time
	rss int64
	cpu float64
}

// sampler reads the memory and CPU time of the benchmark's processes (and its
// own, which includes the mock model) once a second.
type sampler struct {
	mu    sync.Mutex
	pids  map[string]int
	order []string
	data  map[string][]reading
	quit  chan struct{}
	done  sync.WaitGroup
}

func newSampler(procs []*proc) *sampler {
	s := &sampler{pids: map[string]int{}, data: map[string][]reading{}, quit: make(chan struct{})}
	for _, p := range procs {
		s.pids[p.Name] = p.PID
		s.order = append(s.order, p.Name)
	}
	s.pids["loadgen+mock"] = os.Getpid()
	s.order = append(s.order, "loadgen+mock")
	return s
}

func (s *sampler) start() {
	s.done.Add(1)
	go func() {
		defer s.done.Done()
		tk := time.NewTicker(time.Second)
		defer tk.Stop()
		for {
			s.sample()
			select {
			case <-s.quit:
				return
			case <-tk.C:
			}
		}
	}()
}

func (s *sampler) stop() { close(s.quit); s.done.Wait() }

func (s *sampler) sample() {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, pid := range s.pids {
		if rss, cpu, ok := procUsage(pid); ok {
			s.data[name] = append(s.data[name], reading{now, rss, cpu})
		}
	}
}

// window reports each process over [from, to]: mean and peak RSS, and CPU as a
// percentage of one core.
func (s *sampler) window(from, to time.Time) []procStat {
	s.sample()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []procStat
	for _, name := range s.order {
		var n int
		var sum, peak int64
		var first, last *reading
		for i := range s.data[name] {
			u := &s.data[name][i]
			if u.at.Before(from) || u.at.After(to) {
				continue
			}
			n++
			sum += u.rss
			peak = max(peak, u.rss)
			if first == nil {
				first = u
			}
			last = u
		}
		if n == 0 {
			continue
		}
		ps := procStat{Name: name, AvgRSSMB: float64(sum) / float64(n) / (1 << 20), MaxRSSMB: float64(peak) / (1 << 20)}
		if last != first && last.at.After(first.at) {
			ps.CPUPct = (last.cpu - first.cpu) / last.at.Sub(first.at).Seconds() * 100
		}
		out = append(out, ps)
	}
	return out
}
