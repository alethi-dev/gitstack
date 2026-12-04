package treesitter_test

import (
	stdhtml "html"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
)

func TestHighlightPythonStructural(t *testing.T) {
	src := []byte("def area(self, factor: float) -> float:\n    return self.radius * factor\n")
	html, err := treesitter.Highlight("python", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []string{"ts-function", "ts-type", "ts-variable-parameter"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q: %s", want, html)
		}
	}
	if !strings.Contains(html, "area") {
		t.Errorf("missing source text: %s", html)
	}
}

func TestHighlightPythonProperty(t *testing.T) {
	// self.radius -> radius is an attribute access => @property
	src := []byte("def area(self) -> float:\n    return self.radius\n")
	html, err := treesitter.Highlight("python", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	if !strings.Contains(html, "ts-property") {
		t.Errorf("missing ts-property: %s", html)
	}
}

func TestHighlightGoStructural(t *testing.T) {
	src := []byte("package main\n\nfunc Add(a int) int {\n\treturn a\n}\n")
	html, err := treesitter.Highlight("go", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []string{"ts-keyword", "ts-function", "ts-type", "ts-variable-parameter"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q: %s", want, html)
		}
	}
	if !strings.Contains(html, "Add") {
		t.Errorf("missing source text: %s", html)
	}
}

func TestHighlightJavaScriptStructural(t *testing.T) {
	src := []byte("function greet(name) {\n  return \"hi \" + name;\n}\n")
	html, err := treesitter.Highlight("javascript", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []string{"ts-keyword", "ts-function", "ts-string", "ts-variable-parameter"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q: %s", want, html)
		}
	}
}

func TestHighlightBashStructural(t *testing.T) {
	src := []byte("greet() {\n  local name=\"world\"\n  echo \"hi $name\"\n}\n")
	html, err := treesitter.Highlight("bash", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []string{"ts-function", "ts-string"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q: %s", want, html)
		}
	}
}

func TestHighlightCSSStructural(t *testing.T) {
	src := []byte("body {\n  color: #fff;\n  margin: 0;\n}\n")
	html, err := treesitter.Highlight("css", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []string{"ts-tag", "ts-property"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q: %s", want, html)
		}
	}
}

func TestHighlightHTMLStructural(t *testing.T) {
	src := []byte("<div class=\"a\" id=\"b\">text</div>\n")
	html, err := treesitter.Highlight("html", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []string{"ts-tag", "ts-attribute"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q: %s", want, html)
		}
	}
}

func TestHighlightRustStructural(t *testing.T) {
	src := []byte("fn add(a: i32, b: i32) -> i32 {\n    a + b\n}\n")
	html, err := treesitter.Highlight("rust", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []string{"ts-keyword", "ts-function", "ts-type", "ts-variable-parameter"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q: %s", want, html)
		}
	}
	if !strings.Contains(html, "add") {
		t.Errorf("missing source text: %s", html)
	}
}

func TestHighlightJSONStructural(t *testing.T) {
	src := []byte("{\n  \"name\": \"gitstack\",\n  \"count\": 42,\n  \"ok\": true\n}\n")
	html, err := treesitter.Highlight("json", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []string{"ts-string", "ts-number", "ts-constant"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q: %s", want, html)
		}
	}
}

func TestHighlightTypeScriptStructural(t *testing.T) {
	src := []byte("function greet(name: string): string {\n  const x: number = 1;\n  return name;\n}\n")
	html, err := treesitter.Highlight("typescript", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []string{"ts-keyword", "ts-type", "ts-function", "ts-variable-parameter"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q: %s", want, html)
		}
	}
}

func TestHighlightTSXStructural(t *testing.T) {
	src := []byte("const App = (name: string) => {\n  return <div className=\"a\">{name}</div>;\n};\n")
	html, err := treesitter.Highlight("tsx", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []string{"ts-keyword", "ts-tag"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q: %s", want, html)
		}
	}
}

func TestHighlightYAMLStructural(t *testing.T) {
	src := []byte("name: gitstack\nport: 8080\nenabled: true\n# a comment\n")
	html, err := treesitter.Highlight("yaml", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []string{"ts-property", "ts-string"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q: %s", want, html)
		}
	}
}

func TestHighlightMarkdownStructural(t *testing.T) {
	// The bundled block grammar is coarse: it captures heading/list markers and
	// fenced code blocks. Assert it renders without error and fires at least one
	// sensible class (heading marker -> ts-punctuation).
	src := []byte("# Title\n\n- item one\n- item two\n\n```go\nx := 1\n```\n")
	html, err := treesitter.Highlight("markdown", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	if !strings.Contains(html, "ts-punctuation") {
		t.Errorf("missing ts-punctuation (heading/list markers): %s", html)
	}
	if !strings.Contains(html, "Title") {
		t.Errorf("missing source text: %s", html)
	}
}

func TestHighlightEscapesSource(t *testing.T) {
	// A comparison operator must be HTML-escaped, never emitted raw.
	src := []byte("x = a < b\n")
	html, err := treesitter.Highlight("python", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	if strings.Contains(html, "a < b") || strings.Contains(html, "a <b") {
		t.Errorf("source '<' not HTML-escaped: %s", html)
	}
	if !strings.Contains(html, "&lt;") {
		t.Errorf("expected escaped '&lt;': %s", html)
	}
}

func TestHighlightLineNumberGutterMatchesChroma(t *testing.T) {
	html, err := treesitter.Highlight("python", []byte("x = 1\n"), treesitter.Options{LineNumbers: true, LineAnchorPrefix: "L"})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []string{`class="lntable"`, `class="lnt"`, `id="L1"`, `class="lnlinks" href="#L1"`} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q: %s", want, html)
		}
	}
}

func TestHighlightLineNumberGutterMultiLine(t *testing.T) {
	html, err := treesitter.Highlight("python", []byte("x = 1\ny = 2\n"), treesitter.Options{LineNumbers: true, LineAnchorPrefix: "L"})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []string{`id="L1"`, `id="L2"`, `href="#L2"`} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q: %s", want, html)
		}
	}
}

func TestHighlightMultiLineSpanStaysBalancedPerLine(t *testing.T) {
	// A capture that spans multiple lines (a triple-quoted docstring) must not
	// produce a single <span class="ts-string"> straddling several line cells:
	// wrapLineTable splits on '\n', which would cut through the open span and
	// mis-nest the per-line line/cl wrappers. The fix re-opens the token span
	// per line, so every line cell stays balanced.
	src := []byte("def f():\n    \"\"\"line one\n    line two\n    line three\"\"\"\n    return 1\n")
	out, err := treesitter.Highlight("python", src, treesitter.Options{LineNumbers: true, LineAnchorPrefix: "L"})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}

	// Extract the code column: everything after the final <code> open tag.
	idx := strings.Index(out, "<code>")
	if idx == -1 {
		t.Fatalf("no <code> in output: %s", out)
	}
	code := out[idx+len("<code>"):]
	if end := strings.Index(code, "</code>"); end != -1 {
		code = code[:end]
	}

	// Split into per-line cells. Each cell is `<span class="line"><span
	// class="cl">...\n</span></span>`. Split on the cell-open marker, then
	// restore the marker on each fragment so the open <span class="line"> is
	// counted in the per-cell balance check.
	const cellOpen = `<span class="line">`
	parts := strings.Split(code, cellOpen)
	if len(parts) < 2 {
		t.Fatalf("expected per-line cells, got: %s", code)
	}
	var cells []string
	for _, p := range parts[1:] { // drop the empty prefix before the first cell.
		cells = append(cells, cellOpen+p)
	}
	if len(cells) != 5 {
		t.Fatalf("expected 5 line cells, got %d: %#v", len(cells), cells)
	}

	for i, cell := range cells {
		opens := strings.Count(cell, "<span")
		closes := strings.Count(cell, "</span>")
		if opens != closes {
			t.Errorf("line cell %d unbalanced: %d <span vs %d </span>: %q", i+1, opens, closes, cell)
		}
	}

	// The docstring occupies lines 2, 3, and 4 (1-indexed). Each must carry its
	// own ts-string span (the span is re-opened per line, not left straddling).
	for _, line := range []int{2, 3, 4} {
		cell := cells[line-1]
		if !strings.Contains(cell, `class="ts-string"`) {
			t.Errorf("docstring line %d missing ts-string span: %q", line, cell)
		}
	}
}

func TestHighlightUnsupportedLangErrors(t *testing.T) {
	if _, err := treesitter.Highlight("cobol", []byte("x"), treesitter.Options{}); err == nil {
		t.Fatal("expected error for unbundled language")
	}
}

func TestHighlightConcurrent(t *testing.T) {
	// The engine is driven from a process-wide shared cache concurrently;
	// parser/cursor state is not goroutine-safe, so each call must use its own
	// instance. Run with -race to prove no shared mutable state.
	src := []byte("def f(a: int) -> int:\n    return a\n")
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			html, err := treesitter.Highlight("python", src, treesitter.Options{})
			if err != nil {
				t.Errorf("highlight: %v", err)
				return
			}
			if !strings.Contains(html, "ts-function") {
				t.Errorf("concurrent highlight missing ts-function: %s", html)
			}
		}()
	}
	wg.Wait()
}

// spanText reports whether html wraps text in a span of class.
func spanText(html, class, text string) bool {
	return strings.Contains(html, `<span class="`+class+`">`+text+`</span>`)
}

func TestHighlightTemplStructural(t *testing.T) {
	src := []byte("package v\n\ntempl Card(title string, n int) {\n" +
		"\t<div class=\"card\">\n\t\t{ title }\n\t\t@Badge(n)\n\t</div>\n}\n")
	html, err := treesitter.Highlight("templ", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []struct{ class, text string }{
		{"ts-keyword", "templ"},
		{"ts-function", "Card"},
		{"ts-variable-parameter", "title"},
		{"ts-type", "string"},
		{"ts-tag", "div"},
		{"ts-attribute", "class"},
		{"ts-function", "Badge"},
		// Tag brackets read as markup, not as Go's < and > operators.
		{"ts-punctuation", "&lt;"},
		{"ts-punctuation", "&lt;/"},
	} {
		if !spanText(html, want.class, want.text) {
			t.Errorf("missing %s %q: %s", want.class, want.text, html)
		}
	}
	if spanText(html, "ts-operator", "&lt;") {
		t.Errorf("tag bracket classed as an operator: %s", html)
	}
}

func TestHighlightGsxStructural(t *testing.T) {
	src := []byte("package v\n\ntempl Card(title string) {\n" +
		"\t<box class=\"p-1\">\n\t\t<text>{title}</text>\n\t</box>\n}\n")
	html, err := treesitter.Highlight("gsx", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []struct{ class, text string }{
		{"ts-keyword", "templ"},
		{"ts-function", "Card"},
		{"ts-variable-parameter", "title"},
		{"ts-tag", "box"},
		{"ts-property", "class"},
		{"ts-string", "&#34;p-1&#34;"},
	} {
		if !spanText(html, want.class, want.text) {
			t.Errorf("missing %s %q: %s", want.class, want.text, html)
		}
	}
}

// The gsx grammar keeps Go function bodies and { } expressions as opaque
// text; the engine highlights them with the Go grammar.
func TestHighlightGsxInjectsGo(t *testing.T) {
	src := []byte("package v\n\nfunc label(n int) string {\n\tif n > 0 {\n\t\treturn fmt.Sprint(n)\n\t}\n\treturn \"\"\n}\n\n" +
		"templ Row(n int) {\n\t<text>{label(n + 1)}</text>\n}\n")
	html, err := treesitter.Highlight("gsx", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	for _, want := range []struct{ class, text string }{
		// Body: keywords, a method call, a number.
		{"ts-keyword", "if"},
		{"ts-keyword", "return"},
		{"ts-function", "Sprint"},
		{"ts-number", "0"},
		// Expression: a call and a number.
		{"ts-function", "label"},
		{"ts-number", "1"},
	} {
		if !spanText(html, want.class, want.text) {
			t.Errorf("missing %s %q: %s", want.class, want.text, html)
		}
	}
	// The injected parse is shifted back onto the host source exactly.
	if got := stripTags(html); got != string(src) {
		t.Errorf("rendered text differs from the source:\n%q\nwant\n%q", got, src)
	}
}

// A body the Go grammar cannot make sense of still renders, text intact.
func TestHighlightGsxInjectedGarbageStillRenders(t *testing.T) {
	src := []byte("package v\n\nfunc f() {\n\t)))( ][ <<< \"x\n}\n\ntempl A() {\n\t<text>{ ]] }</text>\n}\n")
	html, err := treesitter.Highlight("gsx", src, treesitter.Options{})
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	if got := stripTags(html); got != string(src) {
		t.Errorf("rendered text differs from the source:\n%q\nwant\n%q", got, src)
	}
}

// stripTags drops the span markup and unescapes, recovering the source text.
func stripTags(html string) string {
	var b strings.Builder
	in := false
	for _, r := range html {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return stdhtml.UnescapeString(b.String())
}
