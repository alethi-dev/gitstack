package server

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
)

func TestCleanHistoryPath(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"ui/views/history.templ": "ui/views/history.templ",
		"/docs/":                 "docs",
		"a b/c.txt":              "a b/c.txt",
	} {
		if got, ok := cleanHistoryPath(in); !ok || got != want {
			t.Errorf("cleanHistoryPath(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "/", "-rf", "--output=x", "a/../b", "./a", "a/./b", "a//b", "a\\b", "a\nb", ".."} {
		if got, ok := cleanHistoryPath(bad); ok {
			t.Errorf("cleanHistoryPath(%q) = %q, accepted", bad, got)
		}
	}
}

// TestPathCommitsLiteral lists the commits that touch a path, and treats
// the path literally: a glob character is not magic.
func TestPathCommitsLiteral(t *testing.T) {
	t.Parallel()
	bare, shas := fixtures.RepoLinearHistoryWithLanding(t, 3)
	ctx := context.Background()
	got, err := pathCommits(ctx, testLocal(t, bare), testRepo(t, bare), "main", "file3.txt", 100)
	if err != nil || len(got) != 1 || !got[shas[2]] {
		t.Fatalf("file3.txt commits = %v, %v; want just the newest", got, err)
	}
	got, err = pathCommits(ctx, testLocal(t, bare), testRepo(t, bare), "main", "file*.txt", 100)
	if err != nil || len(got) != 0 {
		t.Fatalf("a glob matched as a pattern: %v, %v", got, err)
	}
	if got, _ := pathCommits(ctx, testLocal(t, bare), testRepo(t, bare), "no-such-branch", "file3.txt", 100); len(got) != 0 {
		t.Fatalf("unknown branch = %v", got)
	}
}

func TestSplitPathToken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in, rest, path string
		finished       bool
	}{
		{"repo home", "repo home", "", false},
		{"path:ui/views repo home", "repo home", "ui/views", true},
		{"repo path:ui/views", "repo", "ui/views", false},
		{`path:"dir with space" x`, "x", "dir with space", true},
		{"xpath:ui", "xpath:ui", "", false},
	} {
		rest, p, finished := splitPathToken(tc.in)
		if rest != tc.rest || p != tc.path || finished != tc.finished {
			t.Errorf("splitPathToken(%q) = %q, %q, %v; want %q, %q, %v", tc.in, rest, p, finished, tc.rest, tc.path, tc.finished)
		}
	}
	// A token still being typed applies on a page load, not a keystroke.
	f := parseHistoryFilter(map[string][]string{"q": {"landed path:ui"}})
	if f.Q != "landed" || f.Path != "" || f.settle(true).Path != "" || f.settle(false).Path != "ui" {
		t.Fatalf("filter = %+v", f)
	}
}

func TestSuggestHistoryPaths(t *testing.T) {
	t.Parallel()
	var entries []historyPathEntry
	for _, p := range []struct {
		path string
		dir  bool
	}{{"ui", true}, {"ui/views", true}, {"docs", true}, {"ui/views/repo.templ", false}, {"ui/views/history.templ", false}, {"README.md", false}} {
		entries = append(entries, historyPathEntry{path: p.path, lower: strings.ToLower(p.path), dir: p.dir})
	}
	names := func(es []historyPathEntry) []string {
		var out []string
		for _, e := range es {
			out = append(out, e.path)
		}
		return out
	}
	if got := names(suggestHistoryPaths(entries, "", 10)); strings.Join(got, ",") != "ui,docs,README.md" {
		t.Errorf("top level = %v", got)
	}
	if got := names(suggestHistoryPaths(entries, "views", 10)); strings.Join(got, ",") != "ui/views,ui/views/repo.templ,ui/views/history.templ" {
		t.Errorf("views = %v", got)
	}
	// Fuzzy: letters in order.
	if got := names(suggestHistoryPaths(entries, "uvht", 10)); strings.Join(got, ",") != "ui/views/history.templ" {
		t.Errorf("fuzzy = %v", got)
	}
}
