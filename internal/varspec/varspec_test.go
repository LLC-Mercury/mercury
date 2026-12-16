package varspec

import (
	"errors"
	"testing"
)

func code(err error) (string, string) {
	var e *Error
	if errors.As(err, &e) {
		return e.Code, e.Field
	}
	return "", ""
}

func TestResolve(t *testing.T) {
	specs := []Spec{
		{Name: "who", Required: true},
		{Name: "tone", Type: TypeSelect, Options: []string{"formal", "casual"}, Default: "formal"},
		{Name: "n", Type: TypeNumber},
		{Name: "free"},
	}
	got, err := Resolve(specs, map[string]string{"who": " Ann ", "n": "3.5", "extra": "x"})
	if err != nil || got["who"] != "Ann" || got["tone"] != "formal" || got["n"] != "3.5" || got["free"] != "" {
		t.Fatalf("got %v %v", got, err)
	}
	if _, ok := got["extra"]; ok {
		t.Fatal("unknown name kept")
	}
	if c, f := code(errOf(Resolve(specs, map[string]string{"who": "  "}))); c != "missing_variable" || f != "who" {
		t.Fatalf("blank required: %s %s", c, f)
	}
	if c, f := code(errOf(Resolve(specs, map[string]string{"who": "a", "tone": "rude"}))); c != "invalid_variable" || f != "tone" {
		t.Fatalf("bad option: %s %s", c, f)
	}
	if c, _ := code(errOf(Resolve(specs, map[string]string{"who": "a", "n": "abc"}))); c != "invalid_variable" {
		t.Fatalf("bad number: %s", c)
	}
}

func errOf(_ map[string]string, err error) error { return err }

func TestNormalize(t *testing.T) {
	keep := []string{"a", "b"}
	out, err := Normalize([]Spec{{Name: "b", Required: true}, {Name: "gone", Required: true}, {Name: "a"}}, keep)
	if err != nil || len(out) != 1 || out[0].Name != "b" {
		t.Fatalf("%v %v", out, err)
	}
	for _, bad := range [][]Spec{
		{{Name: "a", Type: "select"}},
		{{Name: "a", Type: "select", Options: []string{"x"}, Default: "y"}},
		{{Name: "a", Type: "number", Default: "x"}},
		{{Name: "a", Type: "weird"}},
		{{Name: "a"}, {Name: "a"}},
	} {
		if _, err := Normalize(bad, keep); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}
