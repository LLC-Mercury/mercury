package library

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestScale checks the stage goal: 1000 documents, 100k passages, search
// under 150 ms and a small process. It writes ~100k rows, so it runs only
// when asked: MERCURY_SCALE=1 go test -run TestScale -v ./internal/library
func TestScale(t *testing.T) {
	if os.Getenv("MERCURY_SCALE") == "" {
		t.Skip("set MERCURY_SCALE=1 to run")
	}
	const docs, perDoc, dims = 1000, 100, 1024
	e := setup(t)
	e.models.emb.dims = dims
	ctx := context.Background()
	lib, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Scale", CredentialID: e.cred, EmbeddingModel: "text-embedding-3-small"})
	if err != nil {
		t.Fatal(err)
	}

	// A vocabulary of made-up Russian-looking words, so word search has
	// realistic posting lists: common words in many passages, rare in few.
	syll := []string{"ка", "ро", "ми", "ст", "на", "ве", "до", "лу", "пре", "зо", "ти", "гра", "мо", "се", "ль", "фу"}
	rng := rand.New(rand.NewPCG(1, 2))
	vocab := make([]string, 6000)
	for i := range vocab {
		var b strings.Builder
		for range 2 + rng.IntN(3) {
			b.WriteString(syll[rng.IntN(len(syll))])
		}
		vocab[i] = b.String()
	}
	word := func() string { // Zipf-like: low indices far more often
		return vocab[int(float64(len(vocab))*rng.Float64()*rng.Float64()*rng.Float64())]
	}

	start := time.Now()
	libTerm := libraryTerm(lib.ID)
	err = e.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE libraries SET dims = ? WHERE id = ?`, dims, lib.ID); err != nil {
			return err
		}
		ins, _ := tx.PrepareContext(ctx, `INSERT INTO passages(document_id, library_id, position, page, content, tokens, hash, vec, bits, scale)
			VALUES (?, ?, ?, 1, ?, 300, '', ?, ?, ?)`)
		defer ins.Close()
		fts, _ := tx.PrepareContext(ctx, `INSERT INTO passages_fts(rowid, terms) VALUES (?, ?)`)
		defer fts.Close()
		v := make([]float32, dims)
		for d := range docs {
			id := fmt.Sprintf("doc-%04d", d)
			if _, err := tx.ExecContext(ctx, `INSERT INTO documents(id, library_id, orbit_id, name, size, sha256, status, pages, passages, done, created_by, created_at, updated_at)
				VALUES (?, ?, ?, ?, 1000, ?, 'ready', 1, ?, ?, 'owner', 0, 0)`, id, lib.ID, e.orbit, id+".pdf", id, perDoc, perDoc); err != nil {
				return err
			}
			for p := range perDoc {
				words := make([]string, 60)
				for i := range words {
					words[i] = word()
				}
				text := strings.Join(words, " ")
				for i := range v {
					v[i] = float32(rng.NormFloat64())
				}
				q, scale, signs := quantize(v)
				res, err := ins.ExecContext(ctx, id, lib.ID, p, text, q, signs, scale)
				if err != nil {
					return err
				}
				pid, _ := res.LastInsertId()
				if _, err := fts.ExecContext(ctx, pid, libTerm+" "+strings.Join(terms(text), " ")); err != nil {
					return err
				}
			}
		}
		return bumpIndex(ctx, tx, lib.ID)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d passages of %d dims in %s", docs*perDoc, dims, time.Since(start).Round(time.Millisecond))

	query := func() string { return word() + " " + vocab[rng.IntN(len(vocab))] + " " + word() }
	for _, mode := range []string{"hybrid", "vector", "keyword"} {
		var took []time.Duration
		for i := range 31 {
			t0 := time.Now()
			res, err := e.s.Search(ctx, e.orbit, "owner", []string{lib.ID}, Query{Text: query(), Mode: mode, TopK: 5, MinScore: 0.01})
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				t.Logf("%s: first search (loads the index) %s, %d hits", mode, time.Since(t0).Round(time.Millisecond), len(res.Hits))
				continue
			}
			took = append(took, time.Since(t0))
		}
		slices.Sort(took)
		p50, p95 := took[len(took)/2], took[len(took)*95/100]
		t.Logf("%s: p50 %s, p95 %s", mode, p50.Round(100*time.Microsecond), p95.Round(100*time.Microsecond))
		if p95 > 150*time.Millisecond {
			t.Errorf("%s search p95 %s, want under 150 ms", mode, p95)
		}
	}

	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	t.Logf("Go heap in use %d MB, Go runtime total %d MB, process RSS %s",
		ms.HeapInuse>>20, ms.Sys>>20, rss())
}

// rss reads the resident memory of this process: SQLite's own cache lives
// outside the Go heap, so the heap alone understates what the server costs.
func rss() string {
	if b, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				return strings.TrimSpace(strings.TrimPrefix(line, "VmRSS:"))
			}
		}
	}
	if runtime.GOOS == "windows" {
		out, err := exec.Command("powershell", "-NoProfile", "-Command",
			"(Get-Process -Id "+strconv.Itoa(os.Getpid())+").WorkingSet64").Output()
		if err == nil {
			if n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); err == nil {
				return strconv.FormatInt(n>>20, 10) + " MB"
			}
		}
	}
	return "unknown"
}
