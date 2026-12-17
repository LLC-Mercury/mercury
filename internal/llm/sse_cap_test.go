package llm

import (
	"errors"
	"io"
	"strings"
	"testing"
)

// endless yields data lines forever and counts what was taken from it.
type endless struct {
	line string
	rest string
	read int
}

func (e *endless) Read(p []byte) (int, error) {
	if e.rest == "" {
		e.rest = e.line
	}
	n := copy(p, e.rest)
	e.rest = e.rest[n:]
	e.read += n
	return n, nil
}

func TestReadSSECapsOneEvent(t *testing.T) {
	src := &endless{line: "data: " + strings.Repeat("A", 60<<10) + "\n"}
	err := readSSE(src, func(string, string) (bool, error) { return false, nil })
	if err == nil {
		t.Fatal("endless event accepted")
	}
	if src.read > 16<<20 {
		t.Fatalf("read %d MB before giving up", src.read>>20)
	}
}

func TestReadSSENormalEvents(t *testing.T) {
	var got []string
	err := readSSE(strings.NewReader("event: a\ndata: x\ndata: y\n\ndata: z\n\n"), func(e, d string) (bool, error) {
		got = append(got, e+"|"+d)
		return false, nil
	})
	if err != nil && !errors.Is(err, io.EOF) || len(got) != 2 || got[0] != "a|x\ny" || got[1] != "|z" {
		t.Fatalf("%v %q", err, got)
	}
}
