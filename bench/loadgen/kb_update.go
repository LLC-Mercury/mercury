package main

// loadgen kb update: what a person sees while documents are added to a big
// library. Each round uploads one small document with words that occur
// nowhere else, then searches (meaning mode) for them every 20 ms until the
// document is the top hit. Reported: time from the start of the upload to the
// first search that finds it, how long the searches during that wait took, and
// how long the other searchers (-clients, ordinary queries, all the time) waited.

import (
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func kbUpdate(args []string) {
	fs := flag.NewFlagSet("kb update", flag.ExitOnError)
	fxPath := fs.String("fixture", "fixture.json", "fixture written by build")
	base := fs.String("mercury", "", "Mercury URL (default: from the fixture)")
	pid := fs.Int("pid", 0, "Mercury PID to sample")
	rounds := fs.Int("rounds", 10, "documents to add")
	clients := fs.Int("clients", 4, "background searchers while documents are added")
	gap := fs.Duration("gap", 3*time.Second, "pause between rounds")
	mode := fs.String("mode", "vector", "search mode of the polling searches")
	remove := fs.Bool("remove", false, "delete each document after it was found, and time the next search")
	timeout := fs.Duration("timeout", 120*time.Second, "give up on a document after this")
	_ = fs.Parse(args)

	fx, err := readFixture(*fxPath)
	if err != nil {
		fatal(err)
	}
	if *base != "" {
		fx.Base = *base
	}
	c := &client{hc: newHTTPClient()}
	if err := fx.login(c); err != nil {
		fatal(err)
	}
	o := fx.Base + "/api/v1/orbits/" + fx.OrbitID + "/libraries/" + fx.LibraryID
	url := o + "/search"
	vocab := newKBVocab()
	search := func(cl *client, q, mode string) (string, time.Duration, error) {
		var out struct {
			Hits []struct {
				DocumentName string `json:"document_name"`
			}
		}
		t := time.Now()
		err := cl.call("POST", url, map[string]any{"query": q, "top_k": 1, "mode": mode, "min_score": 0.01}, &out)
		d := time.Since(t)
		if err != nil || len(out.Hits) == 0 {
			return "", d, err
		}
		return out.Hits[0].DocumentName, d, nil
	}
	rss := func() int64 {
		if *pid == 0 {
			return 0
		}
		r, _, _ := procUsage(*pid)
		return r >> 20
	}
	t := time.Now()
	_, _, err = search(c, "договор клиент оплата", *mode)
	fmt.Printf("first search (index load): %.0f ms, err=%v, working set %d MB\n", ms(time.Since(t)), err, rss())

	stop := make(chan struct{})
	var mu sync.Mutex
	var bg []time.Duration
	var bgErr atomic.Int64
	var wg sync.WaitGroup
	for k := 0; k < *clients; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(k)+7, 1)) //nolint:gosec // load generator data: reproducible pseudo-random numbers, not security-sensitive
			cl := &client{hc: newHTTPClient(), token: c.token}
			for {
				select {
				case <-stop:
					return
				default:
				}
				w := make([]string, 3)
				for i := range w {
					w[i] = vocab.ru[zipf(rng, len(vocab.ru))]
				}
				_, d, err := search(cl, strings.Join(w, " "), *mode)
				mu.Lock()
				if err != nil {
					bgErr.Add(1)
				} else {
					bg = append(bg, d)
				}
				mu.Unlock()
				time.Sleep(20 * time.Millisecond)
			}
		}(k)
	}

	var visible, firstAfter, polls, afterDelete []time.Duration
	var peak int64
	var missed [][2]string
	run := rand.Uint32() //nolint:gosec // load generator data: reproducible pseudo-random numbers, not security-sensitive
	for r := 0; r < *rounds; r++ {
		a, b := fmt.Sprintf("zqx%dalpha%d", run, r), fmt.Sprintf("zqx%dbeta%d", run, r)
		// Only the made-up words, so the document's meaning is the query's and the
		// approximate first pass cannot rank it out (with prose around them it
		// sometimes does: about 7 in 100).
		body := []byte(strings.Repeat(a+" "+b+" ", 40))
		name := fmt.Sprintf("upd-%d-%d.txt", run, r)
		q := a + " " + b
		t0 := time.Now()
		up, err := c.upload(o+"/documents", name, body)
		if err != nil {
			fmt.Printf("round %d: upload failed: %v\n", r, err)
			continue
		}
		var found time.Duration
		lastTop := ""
		for time.Since(t0) < *timeout {
			top, d, err := search(c, q, *mode)
			if err == nil {
				lastTop = top
				polls = append(polls, d)
				if top == name {
					found = time.Since(t0)
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		if found == 0 {
			missed = append(missed, [2]string{name, q})
			fmt.Printf("round %d: not searchable after %s (top hit %q)\n", r, *timeout, lastTop)
			continue
		}
		visible = append(visible, found)
		// The first search after the document is findable is not special; take a
		// fresh one with other words to see what a person asking right now gets.
		_, d, _ := search(c, vocab.ru[r%50]+" "+vocab.en[r%50], *mode)
		firstAfter = append(firstAfter, d)
		peak = max(peak, rss())
		if *remove {
			if err := c.call("DELETE", o+"/documents/"+str(up, "id"), nil, nil); err != nil {
				fmt.Printf("round %d: delete failed: %v\n", r, err)
			}
			top, d, _ := search(c, q, *mode)
			afterDelete = append(afterDelete, d)
			if top == name {
				fmt.Printf("round %d: the deleted document is still the top hit\n", r)
			}
		}
		fmt.Printf("round %d: searchable after %.0f ms, next search %.0f ms\n", r, ms(found), ms(d))
		time.Sleep(*gap)
	}
	close(stop)
	wg.Wait()
	// A document the meaning search did not return may rank below the first pass's
	// candidates (approximate, by sign bits); if it shows up now, the index was behind.
	for _, m := range missed {
		top, _, _ := search(c, m[1], *mode)
		hy, _, _ := search(c, m[1], "hybrid")
		fmt.Printf("missed %s: %s search now finds %q, hybrid finds %q\n", m[0], *mode, top, hy)
	}
	pr := func(name string, ds []time.Duration) {
		if len(ds) == 0 {
			fmt.Printf("%s: no samples\n", name)
			return
		}
		ds = append([]time.Duration(nil), ds...)
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		fmt.Printf("%s: n=%d p50 %.0f ms, p95 %.0f ms, max %.0f ms\n", name, len(ds), ms(pct(ds, .5)), ms(pct(ds, .95)), ms(ds[len(ds)-1]))
	}
	fmt.Println("RESULT")
	pr("upload to searchable", visible)
	pr("searches while waiting for the new document", polls)
	pr("first search after it is found", firstAfter)
	if *remove {
		pr("first search after deleting a document", afterDelete)
	}
	pr(fmt.Sprintf("background searchers (%d, errors %d)", *clients, bgErr.Load()), bg)
	b, _ := json.Marshal(map[string]any{"working_set_mb_peak": peak})
	fmt.Println(string(b))
}
