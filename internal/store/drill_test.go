package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestRetryDrill(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	if _, err := db.W.ExecContext(ctx, `CREATE TABLE drill (n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	count := func() (n int) {
		if err := db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM drill`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	defer SetRetryDrill(SetRetryDrill(false))

	runs := 0
	insert := func(tx *sql.Tx) error {
		runs++
		_, err := tx.Exec(`INSERT INTO drill (n) VALUES (1)`)
		return err
	}

	SetRetryDrill(false)
	if err := db.Tx(ctx, insert); err != nil || runs != 1 || count() != 1 {
		t.Fatalf("drill off: err=%v runs=%d rows=%d", err, runs, count())
	}

	SetRetryDrill(true)
	runs = 0
	if err := db.Tx(ctx, insert); err != nil {
		t.Fatal(err)
	}
	if runs != 2 || count() != 2 {
		t.Fatalf("drill on: runs=%d rows=%d, want 2 runs and the first attempt rolled back (2 rows)", runs, count())
	}

	// An error in the first attempt is returned, with nothing committed.
	boom := errors.New("boom")
	runs = 0
	if err := db.Tx(ctx, func(tx *sql.Tx) error { runs++; return boom }); !errors.Is(err, boom) || runs != 1 {
		t.Fatalf("err=%v runs=%d", err, runs)
	}

	// A closure that is not retry-safe is caught.
	var seen []int
	_ = db.Tx(ctx, func(tx *sql.Tx) error { seen = append(seen, 1); return nil })
	if len(seen) != 2 {
		t.Fatalf("append in closure ran %d times, want 2", len(seen))
	}
}
