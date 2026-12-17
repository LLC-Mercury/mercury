package tsstrip

import (
	"context"
	"encoding/json"
	"errors"
	"mercury/internal/testenv"
	"strings"
	"testing"
	"time"

	"mercury/internal/sandbox"
)

func norm(s string) string { return strings.Join(strings.Fields(s), "") }

func TestStripCases(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"variable", `let x: number = 1; const s: string = "a"; var u: string | undefined;`, `let x = 1; const s = "a"; var u;`},
		{"object type", `const p: { a: number; b?: string[] } = { a: 1 };`, `const p = { a: 1 };`},
		{"generic type", `const m: Map<string, Array<number>> = new Map();`, `const m = new Map();`},
		{"nested generics close", `let x: Array<Array<number>>= [];`, `let x = [];`},
		{"function type", `const f: (a: number, b: string) => void = () => {};`, `const f = () => {};`},
		{"union lines", "let x:\n  | 'a'\n  | 'b' = 'a';", "let x = 'a';"},
		{"destructure", `const { a, b }: { a: number; b: number } = obj; const [c, d]: number[] = arr;`, `const { a, b } = obj; const [c, d] = arr;`},
		{"definite", `let x!: number;`, `let x;`},
		{"two declarators", `let a: number = 1, b: string = "x";`, `let a = 1, b = "x";`},
		{"for loop", `for (let i: number = 0, n: number = 3; i < n; i++) {}`, `for (let i = 0, n = 3; i < n; i++) {}`},
		{"params", `function f(a: number, b?: string, ...rest: number[]): void { return; }`, `function f(a, b, ...rest) { return; }`},
		{"param default", `function f(a: number = 1, b: string = "x"): string { return b; }`, `function f(a = 1, b = "x") { return b; }`},
		{"param destructure", `function f({ a, b }: { a: number; b: string }, [c]: [number]) {}`, `function f({ a, b }, [c]) {}`},
		{"this param", `function f(this: Window, x: number) { return x; }`, `function f( x) { return x; }`},
		{"return object type", `function f(): { a: number } { return { a: 1 }; }`, `function f() { return { a: 1 }; }`},
		{"return predicate", `function isS(x: unknown): x is string { return typeof x === "string"; }`, `function isS(x) { return typeof x === "string"; }`},
		{"asserts", `function ok(x: unknown): asserts x is string {}`, `function ok(x) {}`},
		{"function generics", `function id<T extends object = {}>(x: T): T { return x; }`, `function id(x) { return x; }`},
		{"arrow", `const f = (a: number, b: number): number => a + b;`, `const f = (a, b) => a + b;`},
		{"async arrow", `const f = async (a: string): Promise<number> => 1;`, `const f = async (a) => 1;`},
		{"arrow generic", `const f = <T,>(x: T): T => x;`, `const f = (x) => x;`},
		{"arrow generic extends", `const f = <T extends string>(x: T) => x;`, `const f = (x) => x;`},
		{"arrow returns function type", `const f = (): ((x: number) => void) => () => {};`, `const f = () => () => {};`},
		{"as", `const n = (x as number) + 1; const y = <any>0;`, `const n = (x) + 1; const y = <any>0;`},
		{"as chain and const", `const a = v as unknown as string[]; const k = ["a", "b"] as const;`, `const a = v; const k = ["a", "b"];`},
		{"as in call", `foo(x as Foo, y as Bar<Baz>);`, `foo(x, y);`},
		{"as in ternary", `const z = c ? a as string : b as string;`, `const z = c ? a : b;`},
		{"as union", `const z = a as string | number;`, `const z = a;`},
		{"satisfies", `const o = { a: 1 } satisfies Rec;`, `const o = { a: 1 };`},
		{"non-null", `const a = x!.y; const b = z![0]; const c = f()!; const d = !e;`, `const a = x.y; const b = z[0]; const c = f(); const d = !e;`},
		{"not equal kept", `if (a !== b && c != d) { x = !y; }`, `if (a !== b && c != d) { x = !y; }`},
		{"bang after if header", `if (a) !b;`, `if (a) !b;`},
		{"interface", "interface A<T> extends B { x: T; y?: () => void }\nconst a = 1;", "\nconst a = 1;"},
		{"export interface", `export interface A { x: number }`, ``},
		{"type alias", "type A = { a: number };\ntype B<T> = T extends string ? 'y' : 'n';\nlet z = 1;", "\n\nlet z = 1;"},
		{"type alias multiline union", "type U =\n  | 'a'\n  | 'b'\nlet z = 1;", "\n\n\nlet z = 1;"},
		{"type alias without semicolon", "type A = number\nconst x = 1", "\nconst x = 1"},
		{"import type", `import type { A } from "./a"; import type B from 'b'; const q = 1;`, `const q = 1;`},
		{"export type", `export type A = number; export type { B } from "x"; const q = 1;`, `const q = 1;`},
		{"call type args", `const m = new Map<string, number>(); const r = f<string>("a"); const s = a < b && c > d;`, `const m = new Map(); const r = f("a"); const s = a < b && c > d;`},
		{"comparison kept", `if (a < b) { x = b > (c); }`, `if (a < b) { x = b > (c); }`},
		{"ternary not return type", `const v = cond ? (a) : b;`, `const v = cond ? (a) : b;`},
		{"ternary arrow alternative", `const v = cond ? (a) : (b);`, `const v = cond ? (a) : (b);`},
		{"object colon kept", `const o = { a: 1, b: (x), c: f(y) };`, `const o = { a: 1, b: (x), c: f(y) };`},
		{"label and case kept", "switch (x) { case 1: break; default: break; }\nouter: for (;;) { break outer; }", "switch (x) { case 1: break; default: break; }\nouter: for (;;) { break outer; }"},
		{"class", `class A<T> extends B<T> implements C, D {
  public x: number = 1;
  private readonly y?: string;
  static z: T[] = [];
  declaredLater!: number;
  constructor(a: number) { super(); this.x = a; }
  get v(): number { return this.x; }
  async run<U>(a: U): Promise<void> {}
}`, `class A extends B {
  x = 1;
  y;
  static z = [];
  declaredLater;
  constructor(a) { super(); this.x = a; }
  get v() { return this.x; }
  async run(a) {}
}`},
		{"object method", `const o = { m(a: number): string { return "x"; }, n: (b: string) => b };`, `const o = { m(a) { return "x"; }, n: (b) => b };`},
		{"catch", `try { f(); } catch (e: unknown) { g(e); }`, `try { f(); } catch (e) { g(e); }`},
		{"template", "const t = `a${x as string}b${y!}`;", "const t = `a${x}b${y}`;"},
		{"template literal type", "type T = `a-${string}`; let z = 1;", " let z = 1;"},
		{"strings and comments untouched", "const s = \"x: number as y\"; // a: number\n/* let q: number */ const r = 'type A = 1';", "const s = \"x: number as y\"; // a: number\n/* let q: number */ const r = 'type A = 1';"},
		{"regex and division", `const r = /a:\s+b/g; const d = a / b / c; const e = (x) / 2;`, `const r = /a:\s+b/g; const d = a / b / c; const e = (x) / 2;`},
		{"optional chaining", `const v = a?.b ?? c?.[0] ?? d?.();`, `const v = a?.b ?? c?.[0] ?? d?.();`},
		{"ternary and optional param mix", `const f = (a?: number) => a ? 1 : 2;`, `const f = (a) => a ? 1 : 2;`},
		{"keyof typeof", `type K = keyof typeof obj; type V = (typeof obj)[K]; let z = 1;`, ` let z = 1;`},
		{"mapped and conditional", `type M<T> = { readonly [K in keyof T]?: T[K] }; type N = [a: string, b?: number]; let z = 1;`, `  let z = 1;`},
		{"function expression", `const f = function (a: number): number { return a; };`, `const f = function (a) { return a; };`},
		{"generator", `function* g(a: number): Generator<number> { yield a; }`, `function* g(a) { yield a; }`},
		{"main", `function main(input: { n: number }): { out: number } {
  return { out: input.n * 2 };
}`, `function main(input) {
  return { out: input.n * 2 };
}`},
	}
	for _, c := range cases {
		got, err := Strip(c.in)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if norm(got) != norm(c.want) {
			t.Errorf("%s:\n in:   %s\n got:  %s\n want: %s", c.name, c.in, norm(got), norm(c.want))
		}
		if strings.Count(got, "\n") != strings.Count(c.in, "\n") {
			t.Errorf("%s: line breaks changed", c.name)
		}
		if len(got) != len(c.in) {
			t.Errorf("%s: length changed %d -> %d", c.name, len(c.in), len(got))
		}
	}
}

func TestRefused(t *testing.T) {
	cases := map[string]string{
		"enum Color { Red, Green }":                     "enum",
		"const enum E { A }":                            "enum",
		"namespace N { export const a = 1; }":           "namespace",
		"declare const x: number;":                      "declare",
		"abstract class A {}":                           "abstract",
		"import fs from 'fs';":                          "import",
		"import { a } from './a';":                      "import",
		"const m = import('x');":                        "import",
		"export const a = 1;":                           "export",
		"export default function f() {}":                "export",
		"class A { constructor(private x: number) {} }": "parameter properties",
		"function f(x: number): number;":                "overload",
		"class A { foo(x: number): void; }":             "without a body",
		"class A { abstract foo(): void }":              "abstract",
		"class A { [key: string]: number }":             "index signatures",
	}
	for src, want := range cases {
		_, err := Strip(src)
		if err == nil {
			t.Errorf("%q accepted", src)
			continue
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v (want mention of %q)", src, err, want)
		}
	}
}

func TestErrorLine(t *testing.T) {
	_, err := Strip("const a = 1;\n\nenum E { A }\n")
	var e *Error
	ok := errors.As(err, &e)
	if !ok || e.Line != 3 {
		t.Fatalf("%v", err)
	}
}

func TestUnbalancedPassesThrough(t *testing.T) {
	src := "function main( { return 1"
	out, err := Strip(src)
	if err != nil || out != src {
		t.Fatalf("%q %v", out, err)
	}
}

func run(t *testing.T, ts string, input map[string]any) map[string]any {
	t.Helper()
	js, err := Strip(ts)
	if err != nil {
		t.Fatal(err)
	}
	box, err := sandbox.New(t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	box.Warm()
	res, err := box.Run(context.Background(), js, input, testenv.Scale(10*time.Second, 5))
	if err != nil {
		t.Fatalf("run: %v\n%s", err, js)
	}
	return res.Output
}

func TestRunsInSandbox(t *testing.T) {
	out := run(t, `
interface Item { name: string; qty?: number }
type Totals = Record<string, number>;

class Cart<T extends Item> {
  private items: T[] = [];
  readonly label: string;
  constructor(label: string) { this.label = label; }
  add(item: T): this { this.items.push(item); return this; }
  total(): number { return this.items.reduce((s: number, i: T) => s + (i.qty ?? 1), 0); }
}

function pick<K extends string>(o: Record<K, number>, k: K): number { return o[k]!; }

async function main(input: { names: string[] }): Promise<{ total: number; label: string; picked: number; cast: string }> {
  const cart = new Cart<Item>("c");
  for (const n of input.names) cart.add({ name: n, qty: n.length });
  const totals: Totals = { a: 2 };
  const m = new Map<string, number>();
  m.set("x", 5);
  const raw = JSON.parse('"hi"') as unknown as string;
  return { total: cart.total(), label: cart.label, picked: pick(totals, "a") + (m.get("x") as number), cast: raw };
}
`, map[string]any{"names": []any{"ab", "cde"}})
	b, _ := json.Marshal(out)
	if string(b) != `{"cast":"hi","label":"c","picked":7,"total":5}` {
		t.Fatalf("got %s", b)
	}
}

func TestRuntimeErrorLineMatches(t *testing.T) {
	ts := "interface A {\n  x: number\n}\n\nfunction main(input: { n: number }): { r: number } {\n  const a: A = { x: 1 };\n  throw new Error('boom');\n}\n"
	js, err := Strip(ts)
	if err != nil {
		t.Fatal(err)
	}
	box, _ := sandbox.New(t.TempDir(), 1)
	_, err = box.Run(context.Background(), js, nil, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(err.Error(), ":7") {
		t.Fatalf("error does not name line 7 of the TypeScript: %v", err)
	}
}
