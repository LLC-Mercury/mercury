package main

// loadgen kb: measurements on a large knowledge base.
//
//	loadgen kb build  -mercury URL -mock-url URL -out fixture.json -docs 200 -doc-kb 1000 [-pdf-pages 200]
//	loadgen kb search -mercury URL -fixture fixture.json [-pid N] [-conc 1,8,32] [-dur 20s]
//	loadgen kb update -fixture fixture.json [-rounds 10] [-clients 4]
//
// build registers a person, adds a provider that points at the mock model, creates
// a library, uploads generated documents (Russian and English prose, optionally
// PDFs) through the ordinary upload API and waits until they are indexed,
// printing progress, passages per second and the memory and CPU of the Mercury
// process (-pid). search measures library search latency per retrieval mode and
// client count.

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

func kbMain(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: loadgen kb build|search|update [flags]")
		os.Exit(2)
	}
	switch args[0] {
	case "build":
		kbBuild(args[1:])
	case "search":
		kbSearch(args[1:])
	case "update":
		kbUpdate(args[1:])
	default:
		fmt.Fprintln(os.Stderr, "usage: loadgen kb build|search|update [flags]")
		os.Exit(2)
	}
}

// --- text generation ---

var ruBase = strings.Fields(`договор клиент оплата возврат доставка склад накладная тариф отчёт аудит бюджет поставщик гарантия обновление
	сервер кластер хранилище резерв пароль доступ роль журнал событие очередь задача расписание уведомление сотрудник
	отпуск зарплата заявка документ подпись печать приказ проект этап срок результат риск решение собрание протокол
	комиссия лицензия сертификат стандарт процесс регламент инструкция требование нагрузка ошибка версия сборка релиз
	тестирование мониторинг сеть маршрут шлюз канал трафик пакет соединение запрос ответ сессия токен ключ шифрование
	организация подразделение руководитель менеджер заказчик исполнитель партнёр контракт счёт платёж налог скидка
	цена количество качество поставка закупка продажа выручка прибыль расход склад остаток партия номенклатура`)
var ruFunc = strings.Fields(`и в не на что с по для как это из к от при за или но если то так же его все только также после перед между
	должен может будет были является используется необходимо согласно настоящий данный каждый любой другой новый основной`)
var ruEnd = []string{"", "а", "у", "ы", "е", "ом", "ов", "ам", "ами", "ах", "ой", "ия", "ию", "ии"}

var enBase = strings.Fields(`river mountain engine contract invoice shipping warranty battery network cluster storage backup compiler kernel
	thread buffer packet router gateway cache index query schema record ledger payment refund tariff customer manager account policy
	report audit budget forecast supplier warehouse pallet freight customs employee vacation salary request document signature order
	project stage deadline result risk decision meeting protocol committee license certificate standard process regulation instruction
	requirement load error version build release testing monitoring route channel traffic connection response session token key
	encryption department director partner price quantity quality delivery purchase revenue profit expense balance batch catalogue`)
var enFunc = strings.Fields(`the of and to in is that for with as on by this are from or be at an not which have has been will can should must
	each any other new main according following general common`)
var enEnd = []string{"", "s", "ed", "ing", "er", "ers", "ly", "ion", "ions", "al"}

// kbVocab is the fixed word list: real words with endings first (they are
// drawn far more often), then a long tail of made-up terms (names, codes).
type kbVocab struct {
	ru, en   []string
	ruF, enF []string
}

func newKBVocab() *kbVocab {
	rng := rand.New(rand.NewPCG(7, 11)) //nolint:gosec // load generator data: reproducible pseudo-random numbers, not security-sensitive
	v := &kbVocab{ruF: ruFunc, enF: enFunc}
	for _, w := range ruBase {
		for _, e := range ruEnd {
			v.ru = append(v.ru, w+e)
		}
	}
	for _, w := range enBase {
		for _, e := range enEnd {
			v.en = append(v.en, w+e)
		}
	}
	rng.Shuffle(len(v.ru), func(i, j int) { v.ru[i], v.ru[j] = v.ru[j], v.ru[i] })
	rng.Shuffle(len(v.en), func(i, j int) { v.en[i], v.en[j] = v.en[j], v.en[i] })
	syll := []string{"ка", "ро", "ми", "ст", "на", "ве", "до", "лу", "пре", "зо", "ти", "гра", "мо", "се", "ль", "фу"}
	esyll := []string{"ka", "ro", "mi", "st", "na", "ve", "do", "lu", "pre", "zo", "ti", "gra", "mo", "se", "lt", "fu"}
	for i := 0; i < 4000; i++ {
		var a, b strings.Builder
		for range 2 + rng.IntN(3) {
			a.WriteString(syll[rng.IntN(len(syll))])
			b.WriteString(esyll[rng.IntN(len(esyll))])
		}
		v.ru = append(v.ru, a.String())
		v.en = append(v.en, b.String())
	}
	return v
}

// zipf draws an index in [0, n): low indices far more often.
func zipf(rng *rand.Rand, n int) int {
	return int(float64(n) * rng.Float64() * rng.Float64() * rng.Float64())
}

func (v *kbVocab) word(rng *rand.Rand, en bool) string {
	list, fn := v.ru, v.ruF
	if en {
		list, fn = v.en, v.enF
	}
	if rng.IntN(100) < 35 {
		return fn[rng.IntN(len(fn))]
	}
	return list[zipf(rng, len(list))]
}

// prose writes about n bytes of paragraphs.
func (v *kbVocab) prose(rng *rand.Rand, n int, en bool) []byte {
	var b bytes.Buffer
	for b.Len() < n {
		for s := 3 + rng.IntN(5); s > 0; s-- {
			for i, k := 0, 6+rng.IntN(13); i < k; i++ {
				w := v.word(rng, en)
				if i == 0 {
					r := []rune(w)
					r[0] = unicode.ToUpper(r[0])
					w = string(r)
				} else {
					b.WriteByte(' ')
				}
				b.WriteString(w)
			}
			b.WriteString(". ")
		}
		b.WriteString("\n\n")
	}
	return b.Bytes()
}

// minimalPDF builds a text PDF (Helvetica, Latin text only) with the given
// number of pages, ~45 lines per page, no compression.
func (v *kbVocab) minimalPDF(rng *rand.Rand, pages int) []byte {
	var out bytes.Buffer
	var offs []int
	obj := func(body string) {
		offs = append(offs, out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", len(offs), body)
	}
	out.WriteString("%PDF-1.4\n")
	kids := make([]string, pages)
	for i := range kids {
		kids[i] = fmt.Sprintf("%d 0 R", 4+2*i)
	}
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), pages))
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	for p := 0; p < pages; p++ {
		obj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", 5+2*p))
		var c bytes.Buffer
		c.WriteString("BT /F1 10 Tf 14 TL 40 800 Td\n")
		for l := 0; l < 54; l++ {
			var line []string
			for n := 0; n < 13; n++ {
				line = append(line, v.word(rng, true))
			}
			c.WriteString("(" + strings.Join(line, " ") + ") Tj T*\n")
		}
		c.WriteString("ET")
		obj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", c.Len(), c.String()))
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(offs)+1)
	for _, o := range offs {
		fmt.Fprintf(&out, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offs)+1, xref)
	return out.Bytes()
}

// --- fixture ---

type kbFixture struct {
	Base      string `json:"base"`
	Email     string `json:"email"`
	Password  string `json:"password"`
	OrbitID   string `json:"orbit_id"`
	LibraryID string `json:"library_id"`
}

func (f *kbFixture) login(c *client) error {
	var s map[string]any
	if err := c.call("POST", f.Base+"/api/v1/auth/login", map[string]string{"email": f.Email, "password": f.Password}, &s); err != nil {
		return err
	}
	c.token = str(s, "access_token")
	return nil
}

func readFixture(path string) (*kbFixture, error) {
	b, err := os.ReadFile(path) //nolint:gosec // path comes from the operator's command line
	if err != nil {
		return nil, err
	}
	f := &kbFixture{}
	return f, json.Unmarshal(b, f)
}

// --- build ---

func kbBuild(args []string) {
	fs := flag.NewFlagSet("kb build", flag.ExitOnError)
	base := fs.String("mercury", "http://127.0.0.1:18141", "Mercury URL")
	mockURL := fs.String("mock-url", "http://127.0.0.1:18195/v1", "mock model URL")
	outPath := fs.String("out", "fixture.json", "where to write the fixture (account and library)")
	docs := fs.Int("docs", 100, "text documents to upload")
	docKB := fs.Int("doc-kb", 1000, "size of a text document, KB")
	pdfPages := fs.Int("pdf-pages", 0, "if > 0: upload PDFs of this many pages instead of text")
	conc := fs.Int("upload-conc", 4, "parallel uploads")
	pid := fs.Int("pid", 0, "Mercury PID to sample (memory, CPU)")
	maxTokens := fs.Int("chunk-tokens", 0, "if > 0: library chunk size in tokens (default 400)")
	existing := fs.String("fixture", "", "add to the library of this fixture instead of creating one")
	seed := fs.Uint64("seed", 1, "document generator seed")
	_ = fs.Parse(args)

	c := &client{hc: newHTTPClient()}
	fx := &kbFixture{Base: *base}
	if *existing != "" {
		var err error
		if fx, err = readFixture(*existing); err != nil {
			fatal(err)
		}
		fx.Base = *base
		if err := fx.login(c); err != nil {
			fatal(err)
		}
	} else {
		fx.Email = fmt.Sprintf("kb-%d@mercury.test", time.Now().UnixNano()%1e9)
		fx.Password = fmt.Sprintf("Kb-%d-Pass-2026!", rand.Int64()) //nolint:gosec // load generator data: reproducible pseudo-random numbers, not security-sensitive
		var sess map[string]any
		if err := c.call("POST", *base+"/api/v1/auth/register", map[string]string{"email": fx.Email, "password": fx.Password, "name": "KB", "orbit_name": "kb"}, &sess); err != nil {
			fatal(err)
		}
		c.token = str(sess, "access_token")
		var orbits struct{ Data []struct{ ID string } }
		if err := c.call("GET", *base+"/api/v1/orbits", nil, &orbits); err != nil || len(orbits.Data) == 0 {
			fatal(fmt.Errorf("orbits: %w", err))
		}
		fx.OrbitID = orbits.Data[0].ID
		o := *base + "/api/v1/orbits/" + fx.OrbitID
		var prov map[string]any
		if err := c.call("POST", o+"/providers", map[string]any{"kind": "openai_compatible", "name": "mock", "base_url": *mockURL, "api_key": "mock-key"}, &prov); err != nil {
			fatal(err)
		}
		in := map[string]any{"name": "Big library", "credential_id": str(prov, "provider", "id"), "embedding_model": "mock-embed"}
		if *maxTokens > 0 {
			in["chunks"] = map[string]any{"mode": "plain", "max_tokens": *maxTokens, "overlap": *maxTokens / 8}
		}
		var lib map[string]any
		if err := c.call("POST", o+"/libraries", in, &lib); err != nil {
			fatal(err)
		}
		fx.LibraryID = str(lib, "id")
		b, _ := json.MarshalIndent(fx, "", " ") //nolint:gosec // fixture file for the load generator's own synthetic accounts
		_ = os.WriteFile(*outPath, b, 0o600)
	}
	o := fx.Base + "/api/v1/orbits/" + fx.OrbitID + "/libraries/" + fx.LibraryID
	vocab := newKBVocab()

	libInfo := func() (docsN, passages, pending int) {
		var l struct{ Documents, Passages, Pending int }
		if err := c.call("GET", o, nil, &l); err != nil {
			return -1, -1, -1
		}
		return l.Documents, l.Passages, l.Pending
	}
	_, p0, _ := libInfo()
	smp := &sampler{pids: map[string]int{}, data: map[string][]reading{}, quit: make(chan struct{})}
	if *pid > 0 {
		smp.pids["mercury"] = *pid
		smp.order = []string{"mercury"}
	}
	var peak atomic.Int64
	var peakMu sync.Mutex
	var cpuFirst, cpuLast float64
	t0 := time.Now()
	stop := make(chan struct{})
	var mon sync.WaitGroup
	if *pid > 0 {
		mon.Add(1)
		go func() {
			defer mon.Done()
			first := true
			tk := time.NewTicker(2 * time.Second)
			defer tk.Stop()
			for {
				if rss, cpu, ok := procUsage(*pid); ok {
					if rss > peak.Load() {
						peak.Store(rss)
					}
					peakMu.Lock()
					if first {
						cpuFirst, first = cpu, false
					}
					cpuLast = cpu
					peakMu.Unlock()
				}
				select {
				case <-stop:
					return
				case <-tk.C:
				}
			}
		}()
	}
	status := time.NewTicker(20 * time.Second)
	go func() {
		for range status.C {
			d, p, pend := libInfo()
			fmt.Printf("[%5.0fs] documents %d, passages %d, pending %d, %.0f passages/s, mercury peak %d MB\n",
				time.Since(t0).Seconds(), d, p, pend, float64(p-p0)/time.Since(t0).Seconds(), peak.Load()>>20)
		}
	}()

	var next atomic.Int64
	var wg sync.WaitGroup
	var upBytes atomic.Int64
	var upErr atomic.Int64
	for w := 0; w < *conc; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cl := &client{hc: newHTTPClient(), token: c.token}
			for {
				i := int(next.Add(1)) - 1
				if i >= *docs {
					return
				}
				rng := rand.New(rand.NewPCG(*seed, uint64(i)+1)) //nolint:gosec // load generator data: reproducible pseudo-random numbers, not security-sensitive
				var body []byte
				name := ""
				switch {
				case *pdfPages > 0:
					body, name = vocab.minimalPDF(rng, *pdfPages), fmt.Sprintf("pdf-%05d.pdf", i)
				case i%2 == 0:
					body, name = vocab.prose(rng, *docKB*1024, false), fmt.Sprintf("ru-%05d.txt", i)
				default:
					body, name = vocab.prose(rng, *docKB*1024, true), fmt.Sprintf("en-%05d.txt", i)
				}
				for try := 0; ; try++ {
					_, err := cl.upload(o+"/documents", name, body)
					if err == nil {
						break
					}
					if try == 5 {
						fmt.Printf("upload %s failed: %v\n", name, err)
						upErr.Add(1)
						break
					}
					time.Sleep(time.Duration(try+1) * 2 * time.Second)
				}
				upBytes.Add(int64(len(body)))
			}
		}()
	}
	wg.Wait()
	uploaded := time.Since(t0)
	fmt.Printf("uploaded %d documents (%.0f MB) in %.1f s, %d errors\n", *docs, float64(upBytes.Load())/(1<<20), uploaded.Seconds(), upErr.Load())
	for {
		d, p, pend := libInfo()
		if pend == 0 && d >= *docs {
			var list struct {
				Data []struct{ Status, Error string }
			}
			bad := 0
			if err := c.call("GET", o+"/documents", nil, &list); err == nil {
				for _, x := range list.Data {
					if x.Status != "ready" {
						bad++
						if bad <= 3 {
							fmt.Printf("document not ready: %s %s\n", x.Status, x.Error)
						}
					}
				}
			}
			total := time.Since(t0)
			status.Stop()
			close(stop)
			mon.Wait()
			fmt.Printf("INDEXED documents=%d passages=%d not_ready=%d seconds=%.1f passages_per_s=%.1f peak_mb=%d cpu_s=%.0f\n",
				d, p, bad, total.Seconds(), float64(p-p0)/total.Seconds(), peak.Load()>>20, cpuLast-cpuFirst)
			return
		}
		time.Sleep(2 * time.Second)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "kb:", err)
	os.Exit(1)
}

// --- search ---

func kbSearch(args []string) {
	fs := flag.NewFlagSet("kb search", flag.ExitOnError)
	fxPath := fs.String("fixture", "fixture.json", "fixture written by build")
	base := fs.String("mercury", "", "Mercury URL (default: from the fixture)")
	pid := fs.Int("pid", 0, "Mercury PID to sample")
	concs := fs.String("conc", "1,8,32", "client counts")
	modes := fs.String("modes", "hybrid,vector,keyword", "retrieval modes")
	dur := fs.Duration("dur", 20*time.Second, "measured time per cell")
	warm := fs.Duration("warmup", 3*time.Second, "warmup per cell")
	filterKind := fs.String("filter", "none", "metadata filter: none | half (document_name contains ru-: half of the documents) | one (a single document)")
	cold := fs.Bool("cold", false, "skip the serial first searches: the measured cells then start on a cold index (the first cell shows what 32 clients see right after a restart)")
	queryKind := fs.String("queries", "zipf", "zipf (3 words as in prose) | common (3 most frequent real words) | rare (3 tail words)")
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
	url := fx.Base + "/api/v1/orbits/" + fx.OrbitID + "/libraries/" + fx.LibraryID + "/search"
	vocab := newKBVocab()
	query := func(rng *rand.Rand) string {
		w := make([]string, 3)
		for i := range w {
			en := rng.IntN(2) == 0
			list := vocab.ru
			if en {
				list = vocab.en
			}
			switch *queryKind {
			case "common":
				w[i] = list[rng.IntN(20)]
			case "rare":
				w[i] = list[len(list)-1-rng.IntN(4000)]
			default:
				w[i] = list[zipf(rng, len(list))]
			}
		}
		return strings.Join(w, " ")
	}
	one := func(rng *rand.Rand, cl *client, mode string) sample {
		req := map[string]any{"query": query(rng), "top_k": 5, "mode": mode, "min_score": 0.01}
		switch *filterKind {
		case "half":
			req["filter"] = map[string]any{"all": []any{map[string]any{"key": "document_name", "op": "contains", "value": "ru-"}}}
		case "one":
			req["filter"] = map[string]any{"all": []any{map[string]any{"key": "document_name", "op": "eq", "value": "ru-00004.txt"}}}
		}
		body, _ := json.Marshal(req)
		s := sample{op: "search"}
		t := time.Now()
		var out struct{ Hits []json.RawMessage }
		err := cl.call("POST", url, json.RawMessage(body), &out)
		s.dur = time.Since(t)
		if err != nil {
			s.err = err.Error()
			if len(s.err) > 80 {
				s.err = s.err[:80]
			}
			return s
		}
		s.ok = true
		return s
	}
	var pm = func() int64 {
		if *pid == 0 {
			return 0
		}
		r, _, _ := procUsage(*pid)
		return r >> 20
	}
	fmt.Printf("idle working set before the first search: %d MB\n", pm())
	// First search per mode loads the in-memory index.
	for _, m := range strings.Split(*modes, ",") {
		if *cold {
			break
		}
		t := time.Now()
		s := one(rand.New(rand.NewPCG(1, 1)), c, m) //nolint:gosec // load generator data: reproducible pseudo-random numbers, not security-sensitive
		fmt.Printf("first %s search: %.0f ms ok=%v %s; working set %d MB\n", m, ms(time.Since(t)), s.ok, s.err, pm())
	}
	fmt.Println("| mode | clients | requests/s | p50 ms | p95 ms | p99 ms | max ms | errors | peak MB | CPU % of a core |")
	fmt.Println("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, m := range strings.Split(*modes, ",") {
		for _, cs := range strings.Split(*concs, ",") {
			n, _ := strconv.Atoi(cs)
			var mu sync.Mutex
			var all []sample
			var peak int64
			var cpu0, cpu1 float64
			var tStart, tEnd time.Time
			deadline := time.Now().Add(*warm + *dur)
			measureFrom := time.Now().Add(*warm)
			var wg sync.WaitGroup
			for k := 0; k < n; k++ {
				wg.Add(1)
				go func(k int) {
					defer wg.Done()
					rng := rand.New(rand.NewPCG(uint64(k)+100, uint64(time.Now().UnixNano()))) //nolint:gosec // load generator data: reproducible pseudo-random numbers, not security-sensitive
					cl := &client{hc: newHTTPClient(), token: c.token}
					for time.Now().Before(deadline) {
						s := one(rng, cl, m)
						if time.Now().After(measureFrom) {
							mu.Lock()
							all = append(all, s)
							mu.Unlock()
						}
					}
				}(k)
			}
			if *pid > 0 {
				go func() {
					for time.Now().Before(deadline) {
						if rss, cpu, ok := procUsage(*pid); ok {
							mu.Lock()
							peak = max(peak, rss)
							if time.Now().After(measureFrom) {
								if tStart.IsZero() {
									tStart, cpu0 = time.Now(), cpu
								}
								tEnd, cpu1 = time.Now(), cpu
							}
							mu.Unlock()
						}
						time.Sleep(500 * time.Millisecond)
					}
				}()
			}
			wg.Wait()
			time.Sleep(600 * time.Millisecond)
			mu.Lock()
			sm := summarize(m, all, *dur)
			if *cold && len(all) > 0 {
				fmt.Printf("(cold) %d requests finished, slowest %.0f ms\n", len(all), sm.Max)
			}
			cpuPct := 0.0
			if tEnd.After(tStart) {
				cpuPct = (cpu1 - cpu0) / tEnd.Sub(tStart).Seconds() * 100
			}
			fmt.Printf("| %s | %d | %.0f | %.1f | %.1f | %.1f | %.0f | %d | %d | %.0f |\n", m, n, sm.RPS, sm.P50, sm.P95, sm.P99, sm.Max, sm.Errors, peak>>20, cpuPct)
			for k, v := range sm.ErrKinds {
				fmt.Printf("  error x%d: %s\n", v, k)
			}
			mu.Unlock()
		}
	}
}
