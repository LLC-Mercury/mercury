package sandbox

import "testing"

func TestUsesImport(t *testing.T) {
	pass := []string{
		`function main() { return { a: "import duty" } }`,
		"function main() { // import rows\n return {} }",
		`function main() { /* import */ return {} }`,
		"function main(x) { return { a: `import ${x} and ${ `import(` } done` } }",
		`function main() { const obj = { import: 1 }; return { a: obj.import, b: obj?.import } }`,
		`function main() { return { a: 'it\'s import(', b: 1 } }`,
		`function main() { return { a: /import\(/.test("x") } }`,
		`function main() { const important = 1; return { important } }`,
	}
	for _, c := range pass {
		if usesImport(c) {
			t.Errorf("should pass: %s", c)
		}
	}
	refuse := []string{
		`async function main() { return await import('qjs:os') }`,
		`async function main() { return await import /*x*/ ('qjs:os') }`,
		"async function main() { return await import\n('qjs:std') }",
		`function main() { return import.meta }`,
		`import * as os from 'qjs:os'; function main() { return {} }`,
		`import {sleep} from "qjs:os"; function main() { return {} }`,
		"function main(x) { return `${ import('qjs:os') }` }",
		`function main() { return {a: "x"}; } // c` + "\n" + `import('qjs:os')`,
		// regex-vs-division confusion must not hide an import
		`if (x) /'/.test(y); import('qjs:os')`,
	}
	for _, c := range refuse {
		if !usesImport(c) {
			t.Errorf("should refuse: %s", c)
		}
	}
}

func TestRunAllowsImportWord(t *testing.T) {
	s := newBox(t)
	res, err := s.Run(t.Context(), "function main() { // import rows\n return { a: \"import duty\" } }", nil, 0)
	if err != nil || res.Output["a"] != "import duty" {
		t.Fatalf("%v %#v", err, res.Output)
	}
}
