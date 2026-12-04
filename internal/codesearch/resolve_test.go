package codesearch

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func lines(src string) [][]byte { return splitLines([]byte(src)) }

// lruSrc is internal/codesearch/lru.go's shape: two structs with a cost
// field, and put, whose cost parameter shadows them. Scopes are what the
// Go block query captures (type and function declarations).
const lruSrc = `package codesearch

type lru[K comparable, V any] struct {
	limit int64
	cost  int64
}

type lruEntry[K comparable, V any] struct {
	key  K
	cost int64
}

func (c *lru[K, V]) put(k K, v V, cost int64) {
	if cost > c.limit {
		return
	}
	if el, ok := c.items[k]; ok {
		ent := el.Value.(*lruEntry[K, V])
		c.cost += cost - ent.cost
		ent.val, ent.cost = v, cost
	}
}
`

var lruScopes = []Scope{{3, 6}, {8, 11}, {13, 22}}

func TestLocalDefinition(t *testing.T) {
	cases := []struct {
		name   string
		src    string
		scopes []Scope
		line   int
		ident  string
		want   int // 0: none
	}{
		// lru.go: the bare cost on line 20 is put's parameter, line 13.
		{"lru.go parameter", lruSrc, lruScopes, 20, "cost", 13},
		{"go receiver", lruSrc, lruScopes, 19, "c", 13},
		{"go := local", lruSrc, lruScopes, 19, "ent", 18},
		{"go if-init local", lruSrc, lruScopes, 18, "el", 17},
		// A type in the signature is not a parameter.
		{"go type in signature", lruSrc, lruScopes, 18, "lruEntry", 0},
		// The function's own name (a recursive call) is its signature.
		{"go recursion", "func fib(n int) int {\n\treturn fib(n-1)\n}\n", []Scope{{1, 3}}, 2, "fib", 1},
		// Results are not parameters.
		{"go result type", "func f(a int) (error, bool) {\n\treturn error(nil), true\n}\n", []Scope{{1, 3}}, 2, "error", 0},
		{"go range var", "func f(xs []int) {\n\tfor _, x := range xs {\n\t\tuse(x)\n\t}\n}\n", []Scope{{1, 5}}, 3, "x", 2},
		{"go closure param", "func f() {\n\tg := func(w int) {\n\t\tuse(w)\n\t}\n}\n", []Scope{{1, 5}, {2, 4}}, 3, "w", 2},
		{"ts parameter", "export function render(code: string, opts?: Options) {\n  return code.trim();\n}\n", []Scope{{1, 3}}, 2, "code", 1},
		{"ts type annotation", "export function render(code: string, opts?: Options) {\n  const o: Options = opts;\n}\n", []Scope{{1, 3}}, 2, "Options", 0},
		{"ts for-of", "function f(xs) {\n  for (const x of xs) {\n    use(x);\n  }\n}\n", []Scope{{1, 5}}, 3, "x", 2},
		{"ts arrow", "const add = (a, b) => {\n  return a + b;\n};\n", []Scope{{1, 3}}, 2, "b", 1},
		{"py param", "def render(self, code):\n    return code.strip()\n", []Scope{{1, 2}}, 2, "code", 1},
		{"py for", "def f(xs):\n    for x in xs:\n        use(x)\n", []Scope{{1, 3}}, 3, "x", 2},
		{"rust param", "fn helper(mut x: u8) -> u8 {\n    x + 1\n}\n", []Scope{{1, 3}}, 2, "x", 1},
		{"rust let", "fn f() {\n    let mut seen = 0;\n    seen += 1;\n}\n", []Scope{{1, 4}}, 3, "seen", 2},
		{"ts wrapped parameters", "export function bootstrap(\n  root: Element,\n  opts: Options = {},\n): Result {\n  const r = opts.resolve;\n}\n", []Scope{{1, 6}}, 5, "opts", 3},
		{"go wrapped parameters", "func f(\n\ta int,\n\tb string,\n) error {\n\treturn use(b)\n}\n", []Scope{{1, 6}}, 5, "b", 3},
		// Outside any function: nothing local.
		{"top level", "var x = 1\n\nfunc f() {}\n", []Scope{{3, 3}}, 1, "x", 0},
	}
	for _, c := range cases {
		got, ok := LocalDefinition(lines(c.src), c.scopes, c.line, c.ident)
		if !ok {
			got = 0
		}
		if got != c.want {
			t.Errorf("%s: LocalDefinition(line %d, %q) = %d, want %d", c.name, c.line, c.ident, got, c.want)
		}
	}
}

func TestFieldDefinitions(t *testing.T) {
	cases := []struct {
		name   string
		src    string
		scopes []Scope
		ident  string
		want   []int
	}{
		{"lru.go struct fields", lruSrc, lruScopes, "cost", []int{5, 10}},
		{"go field not a local", lruSrc, lruScopes, "limit", []int{4}},
		{"ts class field and method", "export class Cache {\n  private hits = 0;\n  readonly size: number;\n  label?: string;\n  get(key: string) {\n    return this.hits;\n  }\n}\n",
			[]Scope{{1, 8}, {5, 7}}, "size", []int{3}},
		{"ts optional field", "export interface Row {\n  label?: string;\n}\n", []Scope{{1, 3}}, "label", []int{2}},
		{"ts method", "export class Cache {\n  get(key: string) {\n    return 1;\n  }\n}\n", []Scope{{1, 5}, {2, 4}}, "get", []int{2}},
		{"ts property initializer", "class A {\n  hits = 0;\n}\n", []Scope{{1, 3}}, "hits", []int{2}},
		{"rust struct field", "pub struct Engine {\n    pub cost: u64,\n}\n", []Scope{{1, 3}}, "cost", []int{2}},
		{"rust impl method", "impl Engine {\n    pub fn cost(&self) -> u64 {\n        1\n    }\n}\n", []Scope{{1, 5}, {2, 4}}, "cost", nil},
		{"py class attr", "class Row:\n    label: str = \"\"\n    def render(self):\n        return self.label\n", []Scope{{1, 4}, {3, 4}}, "label", []int{2}},
		// A statement in a function body is not a field.
		{"statement in func", "func f() {\n\tcost = 4\n}\n", []Scope{{1, 3}}, "cost", nil},
	}
	for _, c := range cases {
		got := FieldDefinitions(lines(c.src), c.scopes, c.ident)
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: FieldDefinitions(%q) = %v, want %v", c.name, c.ident, got, c.want)
		}
	}
}

func TestIsMethodDeclaration(t *testing.T) {
	for line, want := range map[string]bool{
		"func (c *lru[K, V]) put(k K, v V, cost int64) {": true,
		"func put(k K) {":          false,
		"    pub fn cost(&self) {": true,
		"  fetch() {":              true,
		"type put struct {":        false,
		"\tput := func() {}":       false,
		"export function put() {":  false,
		"    def render(self):":    true,
	} {
		if got := isMethodDeclaration(line); got != want {
			t.Errorf("isMethodDeclaration(%q) = %v, want %v", line, got, want)
		}
	}
}

// End to end over a real repo: a bare cost resolves to put's parameter,
// a member cost to the struct fields, and listing_test.go's local
// "n, cost :=" binding is a use, never a definition.
func TestReferencesAtResolvesLocalsAndFields(t *testing.T) {
	other := "package codesearch\n\nfunc TestX(t *T) {\n\tif n, cost := c.size(); n > 0 {\n\t\t_ = cost\n\t}\n}\n"
	dir, sha := newTestRepo(t,
		testFile{path: "lru.go", body: lruSrc},
		testFile{path: "listing_test.go", body: other},
	)
	e := New(Options{})
	defer e.Close()
	scopes := func(path string, content []byte, _ string) []Scope {
		if path == "lru.go" {
			return lruScopes
		}
		return []Scope{{3, 7}}
	}
	ctx := context.Background()

	plain, err := e.References(ctx, dir, sha, "cost", "lru.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range plain.Definitions {
		if d.Path == "listing_test.go" {
			t.Errorf("a := binding in another file counted as a definition: %+v", d)
		}
	}

	local, err := e.ReferencesAt(ctx, dir, sha, "cost", "lru.go", Site{Line: 20}, scopes)
	if err != nil {
		t.Fatal(err)
	}
	if len(local.Definitions) == 0 || local.Definitions[0].Line != 13 || local.Definitions[0].Kind != DefLocal {
		t.Fatalf("bare cost: first definition = %+v, want lru.go:13 (local)", local.Definitions)
	}
	if !strings.Contains(local.Definitions[0].Text, "cost int64") || len(local.Definitions[0].Ranges) == 0 {
		t.Errorf("local definition line not rendered: %+v", local.Definitions[0])
	}

	member, err := e.ReferencesAt(ctx, dir, sha, "cost", "lru.go", Site{Line: 20, Member: true}, scopes)
	if err != nil {
		t.Fatal(err)
	}
	var fields []string
	for _, d := range member.Definitions {
		fields = append(fields, fmt.Sprintf("%s:%d:%s", d.Path, d.Line, d.Kind))
	}
	if want := "[lru.go:5:field lru.go:10:field]"; fmt.Sprint(fields) != want {
		t.Errorf("member cost definitions = %v, want %v", fields, want)
	}
	// Counts follow the moves between definitions and uses.
	uses := 0
	for _, f := range member.Files {
		uses += len(f.Uses)
	}
	if member.UseCount != uses || member.DefinitionCount != len(member.Definitions) {
		t.Errorf("counts out of step: %+v", member)
	}
}

// A reference resolves by its shape and the file's imports: the right
// definition is the best match (usually one) and every other same-named
// one moves aside; an import from outside the repo says so.
func TestReferencesAtShapesAndImports(t *testing.T) {
	highlight := `package server

import (
	"strings"

	"github.com/alecthomas/chroma/v2"

	"github.com/alethi-dev/gitstack/internal/server/config"
)

func run(filename string) string {
	lexer := matchFilenameLexer(filename)
	lang := lexer.Config().Name
	cfg := config.Config{}
	helper()
	lexer = chroma.Coalesce(lexer)
	lang = lexer.Config().Name
	return strings.ToLower(lang) + cfg.Name
}
`
	dir, sha := newTestRepo(t,
		testFile{path: "go.mod", body: "module github.com/alethi-dev/gitstack\n\ngo 1.24\n"},
		testFile{path: "ui/server/highlight.go", body: highlight},
		testFile{path: "ui/server/helper.go", body: "package server\n\nfunc helper() {}\n"},
		testFile{path: "internal/other/helper.go", body: "package other\n\nfunc helper() {}\n"},
		testFile{path: "internal/server/config/config.go", body: "package config\n\ntype Config struct {\n\tName string\n}\n"},
		testFile{path: "internal/review/config.go", body: "package review\n\ntype Config struct{}\n\ntype Options struct {\n\tConfig Config\n}\n"},
		testFile{path: "ui/widgets/app.ts", body: "import { render } from \"./view\";\nimport * as v from \"./view\";\nimport { createSignal } from \"solid-js\";\n\nexport function app() {\n  render();\n  v.render();\n  createSignal(0);\n}\n"},
		testFile{path: "ui/widgets/view.ts", body: "export function render() {}\n"},
		testFile{path: "ui/other/render.ts", body: "export function render() {}\n"},
		testFile{path: "tools/app.py", body: "from pkg.mod import build\n\ndef main():\n    build()\n"},
		testFile{path: "tools/pkg/mod.py", body: "def build():\n    pass\n"},
		testFile{path: "tools/other/x.py", body: "def build():\n    pass\n"},
	)
	e := New(Options{})
	defer e.Close()
	scopes := func(p string, content []byte, _ string) []Scope {
		switch p {
		case "ui/server/highlight.go":
			return []Scope{{11, 20}}
		case "internal/server/config/config.go":
			return []Scope{{3, 5}}
		case "internal/review/config.go":
			return []Scope{{3, 3}, {5, 7}}
		case "ui/widgets/app.ts":
			return []Scope{{5, 9}}
		case "tools/app.py":
			return []Scope{{3, 4}}
		}
		return nil
	}
	defs := func(ds []Reference) string {
		var out []string
		for _, d := range ds {
			out = append(out, fmt.Sprintf("%s:%d", d.Path, d.Line))
		}
		return strings.Join(out, " ")
	}
	cases := []struct {
		name, ident, from string
		site              Site
		best, external    string
		likely            bool
		others            int // at least
	}{
		// lexer is a local, so lexer.Config() is a method call on a value:
		// no method named Config in the repo, and the file imports from
		// outside it. The types and the field named Config are others.
		// lexer is later assigned from chroma (lexer = chroma.Coalesce),
		// so the package is named. The same click above that assignment
		// only knows the file imports from outside the repo.
		{"lexer.Config() method call", "Config", "ui/server/highlight.go",
			Site{Line: 17, Member: true, Call: true, Qual: "lexer"}, "", "github.com/alecthomas/chroma/v2", true, 3},
		{"lexer.Config() before the assignment", "Config", "ui/server/highlight.go",
			Site{Line: 13, Member: true, Call: true, Qual: "lexer"}, "", "", true, 3},
		// config is an import that resolves through go.mod to
		// internal/server/config.
		{"import-qualified Go type", "Config", "ui/server/highlight.go",
			Site{Line: 14, Member: true, Qual: "config"}, "internal/server/config/config.go:3", "", false, 1},
		// chroma is an import from outside the repo.
		{"external Go package", "Coalesce", "ui/server/highlight.go",
			Site{Line: 16, Member: true, Call: true, Qual: "chroma"}, "", "github.com/alecthomas/chroma/v2", false, 0},
		// An unqualified Go call prefers the same package.
		{"same-package Go call", "helper", "ui/server/highlight.go",
			Site{Line: 15, Call: true}, "ui/server/helper.go:3", "", false, 1},
		// TS: a named import from a relative module, and a namespace one.
		{"TS relative named import", "render", "ui/widgets/app.ts",
			Site{Line: 6, Call: true}, "ui/widgets/view.ts:1", "", false, 1},
		{"TS namespace import", "render", "ui/widgets/app.ts",
			Site{Line: 7, Member: true, Call: true, Qual: "v"}, "ui/widgets/view.ts:1", "", false, 1},
		{"TS bare module", "createSignal", "ui/widgets/app.ts",
			Site{Line: 8, Call: true}, "", "solid-js", false, 0},
		// Python: from pkg.mod import build finds tools/pkg/mod.py beside
		// the importing script (its directory is an import root).
		{"Python from-import", "build", "tools/app.py",
			Site{Line: 4, Call: true}, "tools/pkg/mod.py:1", "", false, 1},
	}
	for _, c := range cases {
		refs, err := e.ReferencesAt(context.Background(), dir, sha, c.ident, c.from, c.site, scopes)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := defs(refs.Definitions); got != c.best {
			t.Errorf("%s: best = %q, want %q (others %s)", c.name, got, c.best, defs(refs.OtherDefinitions))
		}
		if refs.External != c.external || refs.ExternalLikely != c.likely {
			t.Errorf("%s: external = %q likely = %v, want %q %v", c.name, refs.External, refs.ExternalLikely, c.external, c.likely)
		}
		if len(refs.OtherDefinitions) < c.others {
			t.Errorf("%s: others = %s, want at least %d", c.name, defs(refs.OtherDefinitions), c.others)
		}
	}
}

func TestParseImports(t *testing.T) {
	goSrc := "package x\n\nimport \"fmt\"\n\nimport (\n\t\"strings\"\n\tcfg \"github.com/a/b/config\"\n\t_ \"embed\"\n\t\"github.com/alecthomas/chroma/v2\"\n\t\"gopkg.in/yaml.v3\"\n)\n\nfunc f() {}\n"
	var got []string
	for _, imp := range ParseImports("x.go", lines(goSrc)) {
		got = append(got, imp.Name+"="+imp.Spec)
	}
	if want := "[fmt=fmt strings=strings cfg=github.com/a/b/config chroma=github.com/alecthomas/chroma/v2 yaml=gopkg.in/yaml.v3]"; fmt.Sprint(got) != want {
		t.Errorf("go imports = %v, want %v", got, want)
	}
	got = nil
	jsSrc := "import React, { useState, type Ref, x as y } from \"react\";\nimport * as api from '../api';\nimport def from \"./def\";\n"
	for _, imp := range ParseImports("a.tsx", lines(jsSrc)) {
		got = append(got, fmt.Sprintf("%s=%s:%v", imp.Name, imp.Spec, imp.Named))
	}
	if want := "[React=react:false useState=react:true Ref=react:true y=react:true api=../api:false def=./def:false]"; fmt.Sprint(got) != want {
		t.Errorf("js imports = %v, want %v", got, want)
	}
	got = nil
	pySrc := "import os\nimport a.b as ab\nfrom .sib import (one, two as three)\n"
	for _, imp := range ParseImports("m.py", lines(pySrc)) {
		got = append(got, fmt.Sprintf("%s=%s:%v", imp.Name, imp.Spec, imp.Named))
	}
	if want := "[os=os:false ab=a.b:false one=.sib:true three=.sib:true]"; fmt.Sprint(got) != want {
		t.Errorf("py imports = %v, want %v", got, want)
	}
}
