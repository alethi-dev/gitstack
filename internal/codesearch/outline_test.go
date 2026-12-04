package codesearch

import (
	"fmt"
	"strings"
	"testing"
)

// The outline lists one declaration per line across the common languages,
// with its kind, and everything it lists IsDeclaration calls a definition:
// the rail and find-references never disagree about a name.
func TestOutlineAcrossLanguages(t *testing.T) {
	cases := []struct {
		line string
		name string
		kind string
	}{
		// Go
		{"func Highlight(body []byte) string {", "Highlight", SymbolFunc},
		{"func (c *HighlightCache) Highlight(blobSHA string) {", "Highlight", SymbolFunc},
		{"func (HighlightCache) Hits() int64 {", "Hits", SymbolFunc},
		{"func Map[T any](xs []T) []T {", "Map", SymbolFunc},
		{"type HighlightCache struct {", "HighlightCache", SymbolType},
		{"const chromaTabWidth = 4", "chromaTabWidth", SymbolConst},
		{"var sharedHighlightCache = NewHighlightCache(1000)", "sharedHighlightCache", SymbolVar},
		// TypeScript / JavaScript
		{"export function renderRow(row: Row): string {", "renderRow", SymbolFunc},
		{"export default function App() {", "App", SymbolFunc},
		{"function* walk() {", "walk", SymbolFunc},
		{"export const maxHighlightLineLength = 2048;", "maxHighlightLineLength", SymbolConst},
		{"export interface DiffLine {", "DiffLine", SymbolType},
		{"export type Side = \"left\" | \"right\";", "Side", SymbolType},
		{"export default class Viewer extends Base {", "Viewer", SymbolType},
		{"  render() {", "render", SymbolFunc},
		// Python
		{"async def fetch(url):", "fetch", SymbolFunc},
		{"    def render(self):", "render", SymbolFunc},
		{"class Parser(Base):", "Parser", SymbolType},
		// Rust
		{"pub(crate) fn helper(x: u8) {", "helper", SymbolFunc},
		{"pub const fn limit() -> u8 {", "limit", SymbolFunc},
		{"    pub async unsafe fn raw(&self) {", "raw", SymbolFunc},
		{"pub trait Render {", "Render", SymbolType},
		{"let mut seen = vec![];", "seen", SymbolVar},
		// Kotlin, Ruby, Java, shell
		{"fun main(args: Array<String>) {", "main", SymbolFunc},
		{"internal fun helper() {", "helper", SymbolFunc},
		{"data class Point(val x: Int)", "Point", SymbolType},
		{"def self.build(opts)", "build", SymbolFunc},
		{"public final class Server {", "Server", SymbolType},
		{"deploy() {", "deploy", SymbolFunc},
	}
	for _, c := range cases {
		got := Outline([]byte(c.line))
		if len(got) != 1 || got[0].Name != c.name || got[0].Kind != c.kind || got[0].Line != 1 {
			t.Errorf("Outline(%q) = %+v, want %q %q on line 1", c.line, got, c.name, c.kind)
			continue
		}
		if !IsDeclaration([]byte(c.line), c.name) {
			t.Errorf("IsDeclaration(%q, %q) = false, but the outline lists it", c.line, c.name)
		}
	}
}

func TestOutlineSkips(t *testing.T) {
	for _, line := range []string{
		"// func commentedOut() {}",
		"# def not_code():",
		"return funcName(x)",
		"\tvar out string",      // indented var: a local
		"    const x = 1;",      // indented const: a local
		"\tlexer := newLexer()", // short variable declarations are locals
		"type (",                // Go grouped declaration: no name on the line
		"functional(true)",      // keyword prefix of a longer word
		"export default function() {}",
		"impl Highlight for Code {",
		"  if (ready) {",
		strings.Repeat("x", 2000) + " func Long() {}",
	} {
		if got := Outline([]byte(line)); len(got) != 0 {
			t.Errorf("Outline(%q) = %+v, want nothing", line, got)
		}
	}
}

func TestOutlineLines(t *testing.T) {
	src := "package demo\r\n" +
		"\n" +
		"const limit = 3\n" +
		"\n" +
		"type Cache struct {\n" +
		"\tn int\n" +
		"}\n" +
		"\n" +
		"func (c *Cache) Get() int {\n" +
		"\tvar local int\n" +
		"\treturn c.n + local\n" +
		"}\n" +
		"\n" +
		"func main() {}"
	var got []string
	for _, s := range Outline([]byte(src)) {
		got = append(got, fmt.Sprintf("%s %s %d", s.Kind, s.Name, s.Line))
	}
	want := []string{"const limit 3", "type Cache 5", "func Get 9", "func main 14"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("Outline = %v, want %v", got, want)
	}
	if got := Outline(nil); len(got) != 0 {
		t.Errorf("Outline(nil) = %v, want none", got)
	}
}

func TestOutlineCapsDeclarations(t *testing.T) {
	var b strings.Builder
	for i := range MaxOutlineDecls + 50 {
		fmt.Fprintf(&b, "const c%d = %d\n", i, i)
	}
	if got := len(Outline([]byte(b.String()))); got != MaxOutlineDecls {
		t.Errorf("len(Outline) = %d, want the %d cap", got, MaxOutlineDecls)
	}
}
