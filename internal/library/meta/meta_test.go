package meta

import (
	"reflect"
	"testing"
)

func TestCoerceAndSplit(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want Value
	}{
		{"2024", Value{Text: "2024", Num: 2024, HasNum: true}},
		{" 1,5 ", Value{Text: " 1,5 ", Num: 1.5, HasNum: true}},
		{"TRUE", Value{Text: "TRUE", Bool: true, HasBool: true}},
		{"false", Value{Text: "false", HasBool: true}},
		{"Москва", Value{Text: "Москва"}},
		{3.0, Value{Text: "3", Num: 3, HasNum: true}},
		{true, Value{Text: "true", Bool: true, HasBool: true}},
	} {
		if got := Coerce(tc.in); got != tc.want {
			t.Fatalf("%v: %+v", tc.in, got)
		}
	}
	if got := SplitList(` hr, policy ,,`); !reflect.DeepEqual(got, []any{"hr", "policy"}) {
		t.Fatalf("commas %v", got)
	}
	if got := SplitList(`["a", 2]`); !reflect.DeepEqual(got, []any{"a", 2.0}) {
		t.Fatalf("json %v", got)
	}
}

func TestTemplateValidation(t *testing.T) {
	f := &Filter{All: []Cond{{Key: "year", Op: "gt", Value: "{{start.year}}"}, {Key: "tag", Op: "in", Value: "a, b"}}}
	if err := f.ValidateTemplate(); err != nil {
		t.Fatal(err)
	}
	if err := f.Validate(); err == nil {
		t.Fatal("a text list passed strict validation")
	}
	f = &Filter{All: []Cond{{Key: " dept ", Op: "exists", Value: "ignored"}}}
	if err := f.Validate(); err != nil || f.All[0].Key != "dept" || f.All[0].Value != nil {
		t.Fatalf("%+v %v", f.All[0], err)
	}
}
