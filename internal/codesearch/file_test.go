package codesearch

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestFile(t *testing.T) {
	gitDir, sha := newTestRepo(t,
		testFile{path: "a/b.go", body: "package b\n"},
		testFile{path: "bin", body: "x\x00y"},
		testFile{path: "big.txt", body: strings.Repeat("x", 64)},
		testFile{path: "link", body: "a/b.go", mode: "120000"},
	)
	rec := &argvRecorder{}
	e := New(Options{Command: rec.command, MaxBlobBytes: 32})
	defer e.Close()
	ctx := context.Background()
	got, id, err := e.File(ctx, gitDir, sha, "a/b.go")
	if err != nil || string(got) != "package b\n" || !ValidSHA(id) {
		t.Fatalf("File = %q, %q, %v", got, id, err)
	}
	for path, want := range map[string]error{
		"a/b":             ErrNoFile,
		"a":               ErrNoFile,
		"link":            ErrNoFile,
		"bin":             ErrBinaryFile,
		"big.txt":         ErrFileTooLarge,
		"--output=/tmp/x": ErrNoFile,
		"a/b.go\nHEAD":    ErrNoFile,
	} {
		if _, _, err := e.File(ctx, gitDir, sha, path); !errors.Is(err, want) {
			t.Errorf("File(%q) err = %v; want %v", path, err, want)
		}
	}
	if _, _, err := e.File(ctx, gitDir, "HEAD", "a/b.go"); !errors.Is(err, ErrBadRevision) {
		t.Errorf("bad rev err = %v", err)
	}
	assertOnlySafeArgv(t, rec, gitDir)
}

func TestSearch_ExcludePaths(t *testing.T) {
	gitDir, sha := newTestRepo(t,
		testFile{path: "ui/a.go", body: "needle\n"},
		testFile{path: "ui/a_test.go", body: "needle\n"},
		testFile{path: "cmd/b.go", body: "needle\n"},
	)
	e := New(Options{})
	defer e.Close()
	res, err := e.Search(context.Background(), gitDir, sha, Query{Pattern: "needle", Paths: []string{"ui/**"}, ExcludePaths: []string{"*_test.go"}})
	if err != nil || res.FileCount != 1 || res.Files[0].Path != "ui/a.go" {
		t.Fatalf("include ui/**, exclude tests: %+v, %v", res, err)
	}
	res, _ = e.Search(context.Background(), gitDir, sha, Query{Pattern: "needle", ExcludePaths: []string{"ui/**"}})
	if res.FileCount != 1 || res.Files[0].Path != "cmd/b.go" {
		t.Fatalf("exclude only: %+v", res)
	}
	if _, err := e.Search(context.Background(), gitDir, sha, Query{Pattern: "needle", ExcludePaths: []string{"[x"}}); !errors.Is(err, ErrBadGlob) {
		t.Errorf("bad exclude glob err = %v", err)
	}
	many := make([]string, maxGlobs)
	for i := range many {
		many[i] = "x"
	}
	if _, err := e.Search(context.Background(), gitDir, sha, Query{Pattern: "needle", Paths: many, ExcludePaths: []string{"y"}}); !errors.Is(err, ErrBadGlob) {
		t.Errorf("too many globs err = %v", err)
	}
}

func TestMatcherLineRanges(t *testing.T) {
	m, err := CompileQuery(Query{Pattern: "foo", WholeWord: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.LineRanges([]byte("foo food Foo foo")); len(got) != 3 || got[0] != [2]int{0, 3} || got[2] != [2]int{13, 16} {
		t.Errorf("ranges = %v", got)
	}
	if _, err := CompileQuery(Query{Pattern: "(", Regex: true}); !errors.Is(err, ErrBadPattern) {
		t.Errorf("bad regex err = %v", err)
	}
}
