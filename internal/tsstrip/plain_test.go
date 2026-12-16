package tsstrip

import (
	"math/rand"
	"strings"
	"testing"
)

// Plain JavaScript must come out exactly as it went in.
var plainJS = []string{
	`function main(input) { const { a, b = 2 } = input; return { sum: a + b, big: a > b ? "a" : "b" }; }`,
	`const x = cond ? (a) : (b); const y = cond ? f(a) : g(b); const z = a ? b ? 1 : 2 : 3;`,
	`const o = { type: "x", interface: 1, as: 2, enum: 3, declare: 4, namespace: 5, abstract: 6, import: 7, export: 8 };`,
	`const type = 1, as = 2, of = 3; if (type < as && as > of) { x = type; }`,
	`a = b < c; d = e > f;`,
	`for (const k in o) { if (!o[k]) continue; } for (const v of [1, 2]) console.log(v);`,
	"outer:\nfor (let i = 0; i < 3; i++) { inner: for (;;) { break outer; } }",
	`switch (n) { case 1: { x = 1; break; } case (2): y = 2; break; default: z = 3; }`,
	`class A extends B { static s = 1; #p = 2; constructor(a, b) { super(a); this.b = b; } get v() { return this.#p; } set v(x) { this.#p = x; } async *gen() { yield 1; } }`,
	`const f = (a, b) => a + b, g = async x => x, h = ({ a }, [b], ...c) => a;`,
	"const t = `a ${b ? `c ${d}` : e} f`; const re = /[/]\\/x/gi; const q = a / b / c;",
	`if (a) /re/.test(b); x = y / 2; z = (1) / 2 / 3;`,
	`let a = 1\nlet b = 2\n;(function () { a++ })()`,
	`const m = new Map(); m.set("k", { a: [1, 2, { b: 3 }] }); const n = m.get("k")?.a?.[2]?.b ?? 0;`,
	`x = a !== b; y = !a; z = !!b; w = a != !c; if (!(a && b)) {}`,
	`var u = typeof x === "undefined" ? void 0 : delete o.p, v = x instanceof Y, w = "a" in o;`,
	`label: { break label; } do { x++ } while (x < 3)`,
	`const big = 10n ** 3n, hex = 0xE+1, flt = 1e+3, n = .5e-2;`,
	`function f(a = (b) => b, { c, d } = {}, e = [1, 2][0]) { return a(e); }`,
	`const o = { get a() { return 1 }, set a(v) {}, async b() {}, *c() {}, [k]: 1, "s": 2, 3: 4 };`,
	`const v = a ? b : c ? d : e; const w = (a ? b : c)(d);`,
	`try { f() } catch { g() } finally { h() }`,
	`promise.then((r) => r.json()).catch(() => null)`,
	`export_ = 1; import_ = 2; type_ = 3; interface_ = 4;`,
}

func TestPlainJavaScriptUnchanged(t *testing.T) {
	for _, src := range plainJS {
		got, err := Strip(src)
		if err != nil {
			t.Errorf("%q: %v", src, err)
			continue
		}
		if got != src {
			t.Errorf("changed:\n in:  %s\n out: %s", src, got)
		}
	}
}

// Whatever the input, Strip returns or reports an error, never panics, and
// never changes the line structure.
func TestNoPanicOnGarbage(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	var pool []string
	for _, c := range plainJS {
		pool = append(pool, strings.Fields(c)...)
	}
	pool = append(pool, "<", ">", "(", ")", "{", "}", "[", "]", ":", "?", "!", "as", "type", "interface", "class", "function",
		"=>", "`", "${", "'", "\"", "/", "enum", "let", "implements", "extends", "keyof", "typeof", "|", "&", "...", ";", ",", "=")
	for i := 0; i < 4000; i++ {
		var b strings.Builder
		for n := rng.Intn(30) + 1; n > 0; n-- {
			b.WriteString(pool[rng.Intn(len(pool))])
			if rng.Intn(5) == 0 {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
		}
		src := b.String()
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panic on %q: %v", src, r)
				}
			}()
			out, err := Strip(src)
			if err == nil && (len(out) != len(src) || strings.Count(out, "\n") != strings.Count(src, "\n")) {
				t.Fatalf("shape changed on %q", src)
			}
		}()
	}
}
