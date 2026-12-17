// Package pgschema gives tests a private PostgreSQL schema. It does not
// import the store, so the store's own tests can use it.
package pgschema

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// DSN is the PostgreSQL address tests run against (MERCURY_TEST_PG), or "" for SQLite.
func DSN() string { return os.Getenv("MERCURY_TEST_PG") }

var (
	once sync.Once
	adm  *sql.DB
	aerr error
)

func admin() (*sql.DB, error) {
	once.Do(func() {
		cfg, err := pgx.ParseConfig(DSN())
		if err != nil {
			aerr = err
			return
		}
		adm = sql.OpenDB(stdlib.GetConnector(*cfg))
		adm.SetMaxOpenConns(2)
		// citext is created once in public: concurrent test schemas race on it otherwise.
		_, aerr = adm.ExecContext(context.Background(), `CREATE EXTENSION IF NOT EXISTS citext`)
	})
	return adm, aerr
}

// New creates a schema and drops it when the test ends.
func New(t testing.TB) string {
	t.Helper()
	a, err := admin()
	if err != nil {
		t.Fatal(err)
	}
	schema := "t_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:20]
	if _, err := a.ExecContext(t.Context(), fmt.Sprintf(`CREATE SCHEMA %s`, schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = a.ExecContext(context.Background(), fmt.Sprintf(`DROP SCHEMA %s CASCADE`, schema)) })
	return schema
}
