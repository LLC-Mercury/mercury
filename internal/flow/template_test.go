package flow

import (
	"runtime"
	"strings"
	"testing"
)

func TestTemplate(t *testing.T) {
	vars := map[string]any{
		"name":  "ann",
		"items": []any{"a", "b", "c"},
		"n":     float64(7),
		"user":  map[string]any{"tags": []any{"x", "y"}, "age": float64(30)},
		"empty": "",
	}
	cases := map[string]string{
		"Hi {{ name | capitalize }}":                                    "Hi Ann",
		"{{ items | join(', ') }}":                                      "a, b, c",
		"{% for i in items %}{{ loop.index }}{{ i }}{% endfor %}":       "1a2b3c",
		"{% if n > 5 and name == 'ann' %}big{% else %}small{% endif %}": "big",
		"{% if n < 5 %}a{% elif n < 10 %}b{% else %}c{% endif %}":       "b",
		"{{ user.tags[1] }} {{ user['age'] + 1 }}":                      "y 31",
		"{{ empty | default('none') }}":                                 "none",
		"{{ 'x' in user.tags }} {{ 'z' not in user.tags }}":             "true true",
		"{# note #}{{ items | length }}":                                "3",
		"a  {%- if true %} b {% endif -%}  c":                           "a b c",
		"{% for i in [] %}x{% else %}none{% endfor %}":                  "none",
		"{{ name ~ '!' | upper }}":                                      "ann!",
		"{{ (name ~ '!') | upper }}":                                    "ANN!",
		"{{ 10 / 4 }} {{ 3.14159 | round(2) }}":                         "2.5 3.14",
	}
	for src, want := range cases {
		tpl, err := ParseTemplate(src)
		if err != nil {
			t.Errorf("%q: %v", src, err)
			continue
		}
		got, err := tpl.Render(vars)
		if err != nil || got != want {
			t.Errorf("%q: got %q (%v), want %q", src, got, err, want)
		}
	}
	for _, bad := range []string{"{% if x %}", "{{ x | nosuch }}", "{% for %}", "{{ a ==  }}", "{% endfor %}"} {
		tpl, err := ParseTemplate(bad)
		if err == nil {
			_, err = tpl.Render(vars)
		}
		if err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	// Output is capped.
	tpl, _ := ParseTemplate("{% for a in big %}{% for b in big %}{% for c in big %}xxxxxxxxxxxxxxxxxxxxxxx{% endfor %}{% endfor %}{% endfor %}")
	big := make([]any, 200)
	if _, err := tpl.Render(map[string]any{"big": big}); err == nil || !strings.Contains(err.Error(), "") {
		t.Error("a huge output must fail")
	}
}

func TestScopeValues(t *testing.T) {
	root := newScope(nil)
	root.set("a", map[string]any{"list": []any{float64(1), float64(2)}, "obj": map[string]any{"k": "v"}, "n": float64(3)})
	inner := newScope(root)
	inner.set("loop", map[string]any{"item": "it"})
	if v := inner.value("{{a.list}}"); len(v.([]any)) != 2 {
		t.Fatalf("raw list: %#v", v)
	}
	if v := inner.render("n={{a.n}} k={{ a.obj.k }} item={{loop.item}} none={{a.missing}}"); v != "n=3 k=v item=it none=" {
		t.Fatalf("render: %q", v)
	}
	if v := inner.render("{{a.obj}}"); v != `{"k":"v"}` {
		t.Fatalf("object as text: %q", v)
	}
	if _, ok := root.get("loop"); ok {
		t.Fatal("an inner value leaked out")
	}
}

// replace fails before it builds a result over the output cap: replacing ""
// with a big text inserts it between every rune.
func TestTemplateReplaceTooLarge(t *testing.T) {
	tpl, err := ParseTemplate("{{ s | replace('', big) }}")
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]any{"s": strings.Repeat("a", 100_000), "big": strings.Repeat("b", 100_000)}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err = tpl.Render(vars)
	runtime.ReadMemStats(&after)
	if err == nil || !strings.Contains(err.Error(), "1 MB") {
		t.Fatalf("err %v", err)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 64<<20 {
		t.Fatalf("allocated %d MB before failing", grew>>20)
	}
	tpl, _ = ParseTemplate("{{ s | replace('a', 'bc') }}")
	if got, err := tpl.Render(map[string]any{"s": "aXa"}); err != nil || got != "bcXbc" {
		t.Fatalf("%q %v", got, err)
	}
}
