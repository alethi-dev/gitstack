package codesearch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGlob(t *testing.T) {
	cases := []struct {
		glob, path string
		want       bool
	}{
		{"*.go", "main.go", true},
		{"*.go", "a/b/main.go", true}, // no slash: matches the base name
		{"*.go", "main.gox", false},
		{"ui/**", "ui/server/x.go", true},
		{"ui/**", "ui", true},
		{"ui/**/*.go", "ui/x.go", true},
		{"ui/**/*.go", "ui/a/b/x.go", true},
		{"ui/**/*.go", "internal/ui/x.go", false},
		{"**/testdata/*", "a/testdata/f", true},
		{"ui/*.go", "ui/a/x.go", false},
		{"/ui/*.go", "ui/x.go", true},
		{"internal/codesearch/engine.go", "internal/codesearch/engine.go", true},
		{"[ab].txt", "b.txt", true},
		{"**/**/**/**/**/x", "x", true},
		// ".." is only ever a literal segment: it matches no real path and
		// escapes nothing.
		{"../*", "etc/passwd", false},
		{"..", "a", false},
		{"../../**", "a/b/c", false},
		{"ui/../internal/*", "internal/x", false},
		{"ui/../internal/*", "ui/x", false},
	}
	for _, c := range cases {
		g, err := compileGlob(c.glob)
		if err != nil {
			t.Fatalf("compileGlob(%q): %v", c.glob, err)
		}
		if got := g.match(c.path); got != c.want {
			t.Errorf("%q ~ %q = %v; want %v", c.glob, c.path, got, c.want)
		}
	}
	for _, bad := range []string{"", "/", "[", "a/[b", strings.Repeat("a", maxGlobLen+1), "a\x00b"} {
		if _, err := compileGlob(bad); !errors.Is(err, ErrBadGlob) {
			t.Errorf("compileGlob(%q) err = %v", bad, err)
		}
	}
	if _, err := compileGlobs(make([]string, maxGlobs+1)); !errors.Is(err, ErrBadGlob) {
		t.Errorf("too many globs accepted")
	}
}

func searchRepo(t *testing.T) (gitDir, sha string) {
	t.Helper()
	return newTestRepo(t,
		testFile{path: "main.go", body: "package main\n\nfunc main() {\n\tHighlight(\"x\")\n}\n"},
		testFile{path: "ui/highlight.go", body: "package ui\n\n// Highlight colors code.\nfunc Highlight(s string) string {\n\treturn s // highlighter\n}\n"},
		testFile{path: "ui/app.ts", body: "export function highlight() {}\n"},
		testFile{path: "bin.dat", body: "Highlight\x00"},
		testFile{path: "link", body: "ui/highlight.go", mode: "120000"},
		testFile{path: "big.txt", body: "Highlight " + strings.Repeat("x", 2000)},
	)
}

func paths(r *Result) string {
	var out []string
	for _, f := range r.Files {
		out = append(out, f.Path)
	}
	return strings.Join(out, ",")
}

func TestSearch(t *testing.T) {
	gitDir, sha := searchRepo(t)
	rec := &argvRecorder{}
	e := New(Options{Command: rec.command, MaxBlobBytes: 1000})
	defer e.Close()
	ctx := context.Background()

	res, err := e.Search(ctx, gitDir, sha, Query{Pattern: "Highlight", CaseSensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	// Binary, symlink and oversized files are not searched.
	if got := paths(res); got != "main.go,ui/highlight.go" {
		t.Fatalf("files = %q", got)
	}
	if res.MatchCount != 3 || res.FileCount != 2 || res.Truncated || res.TimedOut {
		t.Errorf("result = %+v", res)
	}
	if res.SkippedFiles != 2 || res.SearchedFiles != 3 {
		t.Errorf("searched=%d skipped=%d", res.SearchedFiles, res.SkippedFiles)
	}
	hl := res.Files[1]
	if len(hl.Lines) != 2 || hl.Lines[0].Line != 3 || hl.Lines[1].Text != "func Highlight(s string) string {" {
		t.Errorf("ui/highlight.go lines = %+v", hl.Lines)
	}

	res, _ = e.Search(ctx, gitDir, sha, Query{Pattern: "highlight"})
	if res.MatchCount != 5 {
		t.Errorf("folded matches = %d", res.MatchCount)
	}
	res, _ = e.Search(ctx, gitDir, sha, Query{Pattern: "highlight", WholeWord: true})
	if got := paths(res); got != "main.go,ui/app.ts,ui/highlight.go" {
		t.Errorf("folded whole word files = %q", got)
	}
	res, _ = e.Search(ctx, gitDir, sha, Query{Pattern: `func\w* \w+`, Regex: true, Paths: []string{"ui/**"}})
	if got := paths(res); got != "ui/app.ts,ui/highlight.go" {
		t.Errorf("regex in ui/** files = %q", got)
	}
	res, _ = e.Search(ctx, gitDir, sha, Query{Pattern: "Highlight", Paths: []string{"*.ts"}})
	if got := paths(res); got != "ui/app.ts" {
		t.Errorf("*.ts files = %q", got)
	}
	assertOnlySafeArgv(t, rec, gitDir)
}

func TestSearch_Caps(t *testing.T) {
	var files []testFile
	for i := range 30 {
		files = append(files, testFile{path: fmt.Sprintf("f%02d.txt", i), body: strings.Repeat("hit\n", 10)})
	}
	gitDir, sha := newTestRepo(t, files...)
	e := New(Options{})
	defer e.Close()
	res, err := e.Search(context.Background(), gitDir, sha, Query{Pattern: "hit", MaxResults: 25, MaxPerFile: 4})
	if err != nil {
		t.Fatal(err)
	}
	if res.MatchCount != 25 || !res.Truncated {
		t.Fatalf("matches=%d truncated=%v", res.MatchCount, res.Truncated)
	}
	// The first 25 lines in path order: six full files of four, then one.
	if res.FileCount != 7 || res.Files[0].Path != "f00.txt" || res.Files[6].Path != "f06.txt" ||
		len(res.Files[6].Lines) != 1 || !res.Files[0].Truncated {
		t.Fatalf("files = %+v", res.Files)
	}
	res, _ = e.Search(context.Background(), gitDir, sha, Query{Pattern: "hit", MaxResults: 1 << 30, MaxPerFile: 1 << 30})
	if res.MatchCount != 300 {
		t.Fatalf("uncapped request: %d matches", res.MatchCount)
	}
}

// Nothing a caller passes reaches git: argv- and shell-shaped patterns,
// globs and revisions are searched for, matched in Go, or refused.
func TestSearch_InjectionAttempts(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "pwned")
	gitDir, sha := newTestRepo(t, testFile{path: "a.txt", body: "--open-files-in-pager=touch " + marker + "\n-O\n$(id)\n"})
	rec := &argvRecorder{}
	e := New(Options{Command: rec.command})
	defer e.Close()
	ctx := context.Background()
	attacks := []string{
		"--open-files-in-pager=touch " + marker,
		"-O",
		"-Otouch " + marker,
		"$(touch " + marker + ")",
		"`touch " + marker + "`",
		"; touch " + marker,
		"| touch " + marker,
		"--no-index",
		"-e",
	}
	for _, a := range attacks {
		for _, re := range []bool{false, true} {
			_, _ = e.Search(ctx, gitDir, sha, Query{Pattern: a, Regex: re})
		}
		_, _ = e.Search(ctx, gitDir, sha, Query{Pattern: "x", Paths: []string{a}})
		if _, err := e.Search(ctx, gitDir, a, Query{Pattern: "x"}); !errors.Is(err, ErrBadRevision) {
			t.Errorf("revision %q: err = %v", a, err)
		}
	}
	for _, bad := range []string{"a\nb", "a\x00b", "x\n--open-files-in-pager=touch " + marker} {
		if _, err := e.Search(ctx, gitDir, sha, Query{Pattern: bad}); !errors.Is(err, ErrBadPattern) {
			t.Errorf("pattern %q: err = %v", bad, err)
		}
		if _, err := e.Search(ctx, gitDir, bad, Query{Pattern: "x"}); !errors.Is(err, ErrBadRevision) {
			t.Errorf("revision %q: err = %v", bad, err)
		}
	}
	// The literal attack text is simply found.
	res, err := e.Search(ctx, gitDir, sha, Query{Pattern: "--open-files-in-pager=touch " + marker, CaseSensitive: true})
	if err != nil || res.MatchCount != 1 {
		t.Fatalf("literal search: %+v, %v", res, err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker file exists: %v", err)
	}
	assertOnlySafeArgv(t, rec, gitDir)
	for _, c := range rec.snapshot() {
		for _, a := range c.full {
			for _, attack := range attacks {
				if a == attack || (len(attack) > 3 && strings.Contains(a, attack)) {
					t.Errorf("argv %q carries user input %q", c.full, attack)
				}
			}
		}
	}
}

func TestSearch_OversizedPatternRejected(t *testing.T) {
	gitDir, sha := searchRepo(t)
	rec := &argvRecorder{}
	e := New(Options{Command: rec.command})
	if _, err := e.Search(context.Background(), gitDir, sha, Query{Pattern: strings.Repeat("a", 10_000)}); !errors.Is(err, ErrBadPattern) {
		t.Fatalf("err = %v", err)
	}
	if n := len(rec.snapshot()); n != 0 {
		t.Fatalf("a rejected query ran %d git commands", n)
	}
}

func TestSearch_ReDoSOverRepoFinishesFast(t *testing.T) {
	var files []testFile
	for i := range 8 {
		files = append(files, testFile{path: fmt.Sprintf("f%d", i), body: strings.Repeat(strings.Repeat("a", 3000)+"\n", 100)})
	}
	gitDir, sha := newTestRepo(t, files...)
	e := New(Options{})
	defer e.Close()
	for _, p := range []string{`(a+)+$b`, `(a|aa)+c`, `(.*a){12}x`} {
		start := time.Now()
		if _, err := e.Search(context.Background(), gitDir, sha, Query{Pattern: p, Regex: true}); err != nil {
			t.Fatalf("%q: %v", p, err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%q took %v", p, d)
		}
	}
}

func TestSearch_Deadline(t *testing.T) {
	var files []testFile
	for i := range 40 {
		files = append(files, testFile{path: fmt.Sprintf("f%02d", i), body: strings.Repeat("abcdefghij\n", 20_000)})
	}
	gitDir, sha := newTestRepo(t, files...)
	e := New(Options{SearchTimeout: time.Millisecond})
	defer e.Close()
	res, err := e.Search(context.Background(), gitDir, sha, Query{Pattern: `(\w+\s?)+q`, Regex: true})
	if errors.Is(err, ErrBusy) {
		return // the deadline passed before the slot was even taken
	}
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || !res.Truncated {
		t.Fatalf("result = %+v; want timed out", res)
	}
}

func TestSearch_Busy(t *testing.T) {
	gitDir, sha := searchRepo(t)
	e := New(Options{MaxConcurrentSearches: 1, SearchTimeout: 50 * time.Millisecond})
	defer e.Close()
	release, err := e.acquireSearch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Search(context.Background(), gitDir, sha, Query{Pattern: "x"}); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v; want ErrBusy", err)
	}
	release()
	if _, err := e.Search(context.Background(), gitDir, sha, Query{Pattern: "x"}); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

// Searching a public repo never surfaces a private repo's cached content,
// even for a commit or blob id the two share.
func TestSearch_CacheIsolation(t *testing.T) {
	secret := testFile{path: "secret.txt", body: "token=hunter2\n"}
	private, psha := newTestRepo(t, secret)
	public, _ := newTestRepo(t, testFile{path: "readme.txt", body: "hello\n"})
	e := New(Options{})
	defer e.Close()
	res, err := e.Search(context.Background(), private, psha, Query{Pattern: "hunter2"})
	if err != nil || res.MatchCount != 1 {
		t.Fatalf("private search: %+v, %v", res, err)
	}
	// The private commit id against the public repo: not in its object
	// store, and not served from the private repo's cached listing.
	if res, err := e.Search(context.Background(), public, psha, Query{Pattern: "hunter2"}); err == nil {
		t.Fatalf("public search of the private commit: %+v", res)
	}
}
