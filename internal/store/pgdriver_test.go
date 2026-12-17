package store

import (
	"database/sql/driver"
	"errors"
	"testing"
)

// PostgreSQL rejects a NUL character in text; the connection drops it so a
// question containing one is stored instead of failing with a 500.
func TestCheckNamedValueDropsNUL(t *testing.T) {
	c := &rebindConn{}
	nv := driver.NamedValue{Ordinal: 1, Value: "hi\x00 there\x00"}
	if err := c.CheckNamedValue(&nv); err != nil && !errors.Is(err, driver.ErrSkip) {
		t.Fatal(err)
	}
	if nv.Value != "hi there" {
		t.Fatalf("value = %q", nv.Value)
	}
	blob := driver.NamedValue{Ordinal: 2, Value: []byte{0, 1}}
	_ = c.CheckNamedValue(&blob)
	if b := blob.Value.([]byte); len(b) != 2 {
		t.Fatalf("a blob must keep its NUL bytes: %v", b)
	}
}
