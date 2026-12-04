package codesearch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestHeadDeclaration(t *testing.T) {
	cases := []struct {
		line, name, keyword string
	}{
		{"func Highlight(s string) string {", "Highlight", "func"},
		{"func (h *Highlighter) Render() {", "Render", "func"},
		{"type Cache struct {", "Cache", "type"},
		{"export default function highlight() {", "highlight", "function"},
		{"export const MAX = 3", "MAX", "const"},
		{"pub(crate) fn render(x: u8) {}", "render", "fn"},
		{"let mut count = 0;", "count", "mut"},
		{"    def method(self):", "method", "def"},
		{"class Highlight(Base):", "Highlight", "class"},
		{"setup() {", "setup", KeywordShellFunc},
		{"\tx := f()", "", ""},
		{"\treturn Highlight(s)", "", ""},
		{"// func Commented() {}", "", ""},
	}
	for _, c := range cases {
		d, ok := HeadDeclaration([]byte(c.line))
		if ok != (c.name != "") || d.Name != c.name || d.Keyword != c.keyword {
			t.Errorf("HeadDeclaration(%q) = %+v, %v; want %q %q", c.line, d, ok, c.name, c.keyword)
		}
	}
	// Declarations keeps the short variable form, every name of it.
	got := Declarations([]byte("\tif a, b := f(); a {"))
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" || got[1].Keyword != KeywordShortVar {
		t.Errorf("Declarations short var = %+v", got)
	}
}

func TestFileSymbols(t *testing.T) {
	src := strings.Join([]string{
		"package ui",                             // 1
		"",                                       // 2
		"const Top = 1",                          // 3
		"type HighlightCache struct {",           // 4
		"\tmu sync.Mutex",                        // 5
		"}",                                      // 6
		"func (c *HighlightCache) Highlight() {", // 7
		"\tconst local = 2",                      // 8
		"\tvar inner int",                        // 9
		"\tx := 3",                               // 10
		"\tif() {",                               // 11
		"}",                                      // 12
		"var " + strings.Repeat("x", maxSymbolLine) + " = 1", // 13
	}, "\n")
	var got []string
	for _, s := range fileSymbols([]byte(src), "ui/h.go") {
		if s.Path != "ui/h.go" {
			t.Errorf("path = %q", s.Path)
		}
		got = append(got, fmt.Sprintf("%s:%s:%d", s.Kind, s.Name, s.Line))
	}
	want := "const:Top:3 type:HighlightCache:4 func:Highlight:7"
	if strings.Join(got, " ") != want {
		t.Fatalf("symbols = %v\nwant      %s", got, want)
	}
}

func symbolRepo(t *testing.T) (string, string) {
	return newTestRepo(t,
		testFile{path: "ui/server/highlight.go", body: "package server\n\ntype HighlightCache struct{}\n\nfunc Highlight() {}\n\nfunc SharedHighlightCache() *HighlightCache { return nil }\n"},
		testFile{path: "ui/server/highlight_lines.go", body: "package server\n\nfunc (c *HighlightCache) HighlightLines() {}\n"},
		testFile{path: "web/hl.ts", body: "export function highlight(code: string) {}\nexport const HIGHLIGHT_MAX = 3\n"},
		testFile{path: "bin/blob", body: "func Highlight() {}\x00\n"},
		testFile{path: "link", body: "ui/server/highlight.go", mode: "120000"},
	)
}

func TestSymbolSearch_RanksExactThenPrefixThenContains(t *testing.T) {
	gitDir, sha := symbolRepo(t)
	e := New(Options{})
	defer e.Close()
	res, err := e.SymbolSearch(context.Background(), gitDir, sha, "HIGHLIGHT", 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range res.Symbols {
		got = append(got, fmt.Sprintf("%s@%s:%d", s.Name, s.Path, s.Line))
	}
	// Exact names (either case) first, in path order; then prefixes,
	// shorter first; then names that only contain it. The binary file
	// and the symlink add nothing.
	want := []string{
		"Highlight@ui/server/highlight.go:5",
		"highlight@web/hl.ts:1",
		"HIGHLIGHT_MAX@web/hl.ts:2",
		"HighlightCache@ui/server/highlight.go:3",
		"HighlightLines@ui/server/highlight_lines.go:3",
		"SharedHighlightCache@ui/server/highlight.go:7",
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("symbols = %v\nwant      %v", got, want)
	}
	if res.Total != 6 || res.Truncated || res.SHA != sha {
		t.Errorf("result = %+v", res)
	}

	// The limit keeps the best, and Total still counts every match.
	res, _ = e.SymbolSearch(context.Background(), gitDir, sha, "cache", 1)
	if len(res.Symbols) != 1 || res.Symbols[0].Name != "HighlightCache" || res.Total != 2 {
		t.Errorf("limited = %+v", res)
	}
	if res, _ := e.SymbolSearch(context.Background(), gitDir, sha, "nothing", 5); res.Total != 0 || len(res.Symbols) != 0 {
		t.Errorf("no match = %+v", res)
	}
}

// The index is built once per (repo, commit): later queries read no blobs
// and start no git, and another repo gets its own index.
func TestSymbolSearch_CachedPerRepoAndCommit(t *testing.T) {
	gitDir, sha := symbolRepo(t)
	rec := &argvRecorder{}
	e := New(Options{Command: rec.command})
	defer e.Close()
	if _, err := e.SymbolSearch(context.Background(), gitDir, sha, "high", 5); err != nil {
		t.Fatal(err)
	}
	e.Close()
	calls := len(rec.snapshot())
	for _, q := range []string{"cache", "lines", "h"} {
		if _, err := e.SymbolSearch(context.Background(), gitDir, sha, q, 5); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(rec.snapshot()); n != calls {
		t.Errorf("cached queries ran %d more git commands", n-calls)
	}
	if n, _ := e.symbols.lru.size(); n != 1 {
		t.Errorf("symbol cache holds %d indexes", n)
	}
	other, osha := newTestRepo(t, testFile{path: "x.go", body: "func Highlight() {}\n"})
	res, err := e.SymbolSearch(context.Background(), other, osha, "highlight", 5)
	if err != nil || res.Total != 1 || res.Symbols[0].Path != "x.go" {
		t.Fatalf("other repo: %+v, %v", res, err)
	}
	assertOnlySafeArgv(t, rec, gitDir, other)
}

func TestSymbolSearch_RefusesBadInput(t *testing.T) {
	gitDir, sha := symbolRepo(t)
	rec := &argvRecorder{}
	e := New(Options{Command: rec.command})
	defer e.Close()
	for _, rev := range []string{"main", "HEAD", "--output=/tmp/x", strings.ToUpper(sha), sha[:12]} {
		if _, err := e.SymbolSearch(context.Background(), gitDir, rev, "x", 5); !errors.Is(err, ErrBadRevision) {
			t.Errorf("rev %q: err = %v", rev, err)
		}
	}
	for _, q := range []string{"", strings.Repeat("a", MaxPatternBytes+1), "\xff"} {
		if _, err := e.SymbolSearch(context.Background(), gitDir, sha, q, 5); !errors.Is(err, ErrBadPattern) {
			t.Errorf("query %q: err = %v", q, err)
		}
	}
	if n := len(rec.snapshot()); n != 0 {
		t.Fatalf("refused queries ran git: %+v", rec.snapshot())
	}
}
