package codesearch

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsDeclaration(t *testing.T) {
	cases := []struct {
		lang, line, name string
		want             bool
	}{
		// Go
		{"go", "func Highlight(s string) string {", "Highlight", true},
		{"go", "func (h *Highlighter) Highlight(s string) {", "Highlight", true},
		{"go", "func (Highlighter) Highlight() {}", "Highlight", true},
		{"go", "type Highlight struct {", "Highlight", true},
		{"go", "type Highlight[T any] interface {", "Highlight", true},
		{"go", "var Highlight = 3", "Highlight", true},
		{"go", "const Highlight = \"x\"", "Highlight", true},
		{"go", "\tHighlight := newHighlighter()", "Highlight", true},
		{"go", "\tfor _, Highlight := range xs {", "Highlight", true},
		{"go", "\tif err, Highlight := f(); err != nil {", "Highlight", true},
		{"go", "\tx := Highlight(y)", "Highlight", false},
		{"go", "\treturn Highlight(s)", "Highlight", false},
		{"go", "func (h *Highlighter) Render() { Highlight() }", "Highlight", false},
		{"go", "func Highlighter() {}", "Highlight", false},
		{"go", "// Highlight colors code.", "Highlight", false},
		{"go", "\tHighlight = 4", "Highlight", false},
		// TS / JS
		{"ts", "export function highlight(code: string) {", "highlight", true},
		{"ts", "export default function highlight() {", "highlight", true},
		{"ts", "export async function highlight() {", "highlight", true},
		{"ts", "function* highlight() {", "highlight", true},
		{"ts", "export const highlight = (s) => s", "highlight", true},
		{"ts", "let highlight = 1", "highlight", true},
		{"ts", "export class Highlight extends Base {", "Highlight", true},
		{"ts", "export default class Highlight {", "Highlight", true},
		{"ts", "export interface Highlight {", "Highlight", true},
		{"ts", "export type Highlight = { a: 1 }", "Highlight", true},
		{"ts", "declare const highlight: Fn", "highlight", true},
		{"ts", "export enum Highlight { A }", "Highlight", true},
		{"ts", "import { highlight } from './x'", "highlight", false},
		{"ts", "const x = highlight(code)", "highlight", false},
		{"ts", "  highlight() {", "highlight", true}, // method shorthand
		{"ts", "  highlight(code);", "highlight", false},
		// Python
		{"py", "def highlight(code):", "highlight", true},
		{"py", "async def highlight(code):", "highlight", true},
		{"py", "    def highlight(self):", "highlight", true},
		{"py", "class Highlight(Base):", "Highlight", true},
		{"py", "    return highlight(code)", "highlight", false},
		{"py", "from x import highlight", "highlight", false},
		// Rust
		{"rs", "fn highlight(code: &str) -> String {", "highlight", true},
		{"rs", "pub fn highlight() {", "highlight", true},
		{"rs", "pub(crate) async fn highlight() {", "highlight", true},
		{"rs", "pub const fn highlight() {", "highlight", true},
		{"rs", "unsafe fn highlight() {", "highlight", true},
		{"rs", "pub struct Highlight {", "Highlight", true},
		{"rs", "pub enum Highlight {", "Highlight", true},
		{"rs", "pub trait Highlight {", "Highlight", true},
		{"rs", "let mut highlight = vec![];", "highlight", true},
		{"rs", "const HIGHLIGHT: u8 = 1;", "HIGHLIGHT", true},
		{"rs", "impl Highlight for Code {", "Highlight", false},
		{"rs", "    highlight(&code);", "highlight", false},
		// Shell
		{"sh", "highlight() {", "highlight", true},
		{"sh", "function highlight {", "highlight", true},
		{"sh", "function highlight() {", "highlight", true},
		{"sh", "  highlight \"$1\"", "highlight", false},
		{"sh", "highlight", "highlight", false},
		// Kotlin, Ruby
		{"kt", "fun highlight(code: String) {", "highlight", true},
		{"kt", "data class Highlight(val code: String)", "Highlight", true},
		{"kt", "internal fun highlight() {", "highlight", true},
		{"rb", "def self.highlight(code)", "highlight", true},
		{"rb", "def self.highlight(code)", "self", false},
		// A keyword is never the declared name
		{"go", "type Highlight struct {", "type", false},
		// Non-ASCII identifiers
		{"go", "func Größe() int {", "Größe", true},
		{"go", "x := Größe()", "Größe", false},
	}
	for _, c := range cases {
		if got := IsDeclaration([]byte(c.line), c.name); got != c.want {
			t.Errorf("[%s] IsDeclaration(%q, %q) = %v; want %v", c.lang, c.line, c.name, got, c.want)
		}
	}
}

func TestValidIdentifier(t *testing.T) {
	for _, ok := range []string{"x", "_", "Highlight", "_private", "a1", "Größe", "变量", strings.Repeat("a", MaxIdentifierBytes)} {
		if !ValidIdentifier(ok) {
			t.Errorf("ValidIdentifier(%q) = false", ok)
		}
	}
	for _, bad := range []string{
		"", "1a", "a-b", "a b", "a.b", "-O", "--open-files-in-pager=touch", "$(id)", "a;b", "a\nb", "a\x00", "\xff",
		strings.Repeat("a", MaxIdentifierBytes+1),
	} {
		if ValidIdentifier(bad) {
			t.Errorf("ValidIdentifier(%q) = true", bad)
		}
	}
}

func refsRepo(t *testing.T) (string, string) {
	t.Helper()
	return newTestRepo(t,
		testFile{path: "a/util.go", body: "package a\n\nfunc g() { Highlight(nil) }\n"},
		testFile{path: "ui/view.go", body: "package ui\n\nfunc v() {\n\tHighlight(x)\n\tHighlight(y)\n}\n"},
		testFile{path: "ui/highlight.go", body: "package ui\n\n// Highlight colors code.\nfunc Highlight(s string) string { return s }\n\nvar HighlightStyle = 1\n"},
		testFile{path: "web/hl.ts", body: "export function Highlight() {}\nHighlight()\n"},
	)
}

func TestReferences(t *testing.T) {
	gitDir, sha := refsRepo(t)
	e := New(Options{})
	defer e.Close()
	refs, err := e.References(context.Background(), gitDir, sha, "Highlight", "ui/view.go")
	if err != nil {
		t.Fatal(err)
	}
	var defs []string
	for _, d := range refs.Definitions {
		defs = append(defs, d.Path)
	}
	// Definitions first: the same directory before elsewhere.
	if got := strings.Join(defs, ","); got != "ui/highlight.go,web/hl.ts" {
		t.Fatalf("definitions = %q", got)
	}
	var files []string
	for _, f := range refs.Files {
		files = append(files, f.Path)
	}
	// Uses: the reader's file, then its directory, then the rest by path.
	// HighlightStyle is not a whole-word hit.
	if got := strings.Join(files, ","); got != "ui/view.go,ui/highlight.go,a/util.go,web/hl.ts" {
		t.Fatalf("use files = %q", got)
	}
	if refs.DefinitionCount != 2 || refs.UseCount != 5 || refs.FileCount != 4 || refs.Truncated {
		t.Errorf("counts = %+v", refs)
	}
	d := refs.Definitions[0]
	if d.Line != 4 || d.Text[d.Ranges[0][0]:d.Ranges[0][1]] != "Highlight" {
		t.Errorf("definition = %+v", d)
	}

	// The cached hits are re-ranked for another reader without being
	// reordered underneath the first.
	other, _ := e.References(context.Background(), gitDir, sha, "Highlight", "web/hl.ts")
	if other.Definitions[0].Path != "web/hl.ts" || other.Files[0].Path != "web/hl.ts" {
		t.Errorf("ranked for web/hl.ts: %+v", other)
	}
	again, _ := e.References(context.Background(), gitDir, sha, "Highlight", "ui/view.go")
	if again.Definitions[0].Path != "ui/highlight.go" || again.Files[0].Path != "ui/view.go" {
		t.Errorf("cached result was reordered: %+v", again)
	}
}

func TestReferences_Cached(t *testing.T) {
	gitDir, sha := refsRepo(t)
	e := New(Options{})
	defer e.Close()
	if _, err := e.References(context.Background(), gitDir, sha, "Highlight", ""); err != nil {
		t.Fatal(err)
	}
	if n, _ := e.refs.size(); n != 1 {
		t.Fatalf("refs cache holds %d", n)
	}
	// A second repo with the same name gets its own entry.
	other, osha := newTestRepo(t, testFile{path: "x.go", body: "Highlight\n"})
	r, err := e.References(context.Background(), other, osha, "Highlight", "")
	if err != nil || r.UseCount != 1 || r.Files[0].Path != "x.go" {
		t.Fatalf("other repo: %+v, %v", r, err)
	}
}

// Identifier and revision injection attempts are refused before any git
// command runs, and nothing reaches a shell.
func TestReferences_InjectionAttempts(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "pwned")
	gitDir, sha := refsRepo(t)
	rec := &argvRecorder{}
	e := New(Options{Command: rec.command})
	defer e.Close()
	for _, name := range []string{
		"--open-files-in-pager=touch " + marker, "-O", "-Otouch " + marker, "$(touch " + marker + ")",
		"`touch " + marker + "`", "a;touch " + marker, "a\ntouch", "a\x00b", "a|b", ".*",
	} {
		if _, err := e.References(context.Background(), gitDir, sha, name, ""); !errors.Is(err, ErrBadIdentifier) {
			t.Errorf("name %q: err = %v", name, err)
		}
		if _, err := e.References(context.Background(), gitDir, name, "Highlight", ""); !errors.Is(err, ErrBadRevision) {
			t.Errorf("revision %q: err = %v", name, err)
		}
	}
	if n := len(rec.snapshot()); n != 0 {
		t.Fatalf("refused requests ran git: %+v", rec.snapshot())
	}
	// The from path only ranks; it never reaches git.
	if _, err := e.References(context.Background(), gitDir, sha, "Highlight", "--open-files-in-pager=touch "+marker); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker exists: %v", err)
	}
	assertOnlySafeArgv(t, rec, gitDir)
}

// benchRepo returns this repository's object store and HEAD commit, or
// skips when the test is not running inside a git checkout.
func benchRepo(b *testing.B) (gitDir, sha string) {
	b.Helper()
	out, err := exec.Command("git", "rev-parse", "--path-format=absolute", "--git-common-dir", "HEAD").Output()
	if err != nil {
		b.Skipf("not in a git checkout: %v", err)
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		b.Skip("unexpected rev-parse output")
	}
	return f[0], f[1]
}

// BenchmarkReferencesCold measures References("Highlight") over this
// repo with every cache and process cold.
func BenchmarkReferencesCold(b *testing.B) {
	gitDir, sha := benchRepo(b)
	for b.Loop() {
		e := New(Options{SearchTimeout: time.Minute})
		if _, err := e.References(context.Background(), gitDir, sha, "Highlight", "ui/server/highlight.go"); err != nil {
			b.Fatal(err)
		}
		e.Close()
	}
}

// BenchmarkReferencesWarm measures References("Highlight") with the
// listing and blob caches warm but the References cache bypassed.
func BenchmarkReferencesWarm(b *testing.B) {
	gitDir, sha := benchRepo(b)
	e := New(Options{SearchTimeout: time.Minute})
	defer e.Close()
	ctx := context.Background()
	if _, err := e.referenceHits(ctx, gitDir, sha, "Highlight"); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		e.refs = newLRU[refsKey, *refHits](refsCacheBytes)
		if _, err := e.References(ctx, gitDir, sha, "Highlight", "ui/server/highlight.go"); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkReferencesCached measures a References cache hit.
func BenchmarkReferencesCached(b *testing.B) {
	gitDir, sha := benchRepo(b)
	e := New(Options{SearchTimeout: time.Minute})
	defer e.Close()
	if _, err := e.References(context.Background(), gitDir, sha, "Highlight", ""); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := e.References(context.Background(), gitDir, sha, "Highlight", "ui/server/highlight.go"); err != nil {
			b.Fatal(err)
		}
	}
}

var benchRegex = Query{Pattern: `func \(s \*Server\) handle\w+`, Regex: true, CaseSensitive: true, MaxResults: MaxResultsCap}

// BenchmarkRegexCold measures a regex search over this repo, all cold.
func BenchmarkRegexCold(b *testing.B) {
	gitDir, sha := benchRepo(b)
	for b.Loop() {
		e := New(Options{SearchTimeout: time.Minute})
		if _, err := e.Search(context.Background(), gitDir, sha, benchRegex); err != nil {
			b.Fatal(err)
		}
		e.Close()
	}
}

// BenchmarkRegexWarm measures the same regex search with warm caches.
func BenchmarkRegexWarm(b *testing.B) {
	gitDir, sha := benchRepo(b)
	e := New(Options{SearchTimeout: time.Minute})
	defer e.Close()
	if _, err := e.Search(context.Background(), gitDir, sha, benchRegex); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := e.Search(context.Background(), gitDir, sha, benchRegex); err != nil {
			b.Fatal(err)
		}
	}
}
