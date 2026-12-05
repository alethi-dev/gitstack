package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNewEntryFiles(t *testing.T) {
	before := []string{
		"2026-11-01-old.md",
		"2026-11-02-moved.md",
		"changelog.go",
	}
	after := []string{
		"2026-11-01-old.md",
		"2026-11-03-moved.md", // same entry, date corrected
		"2026-12-01-new-a.md",
		"2026-12-02-new-b.md",
		"README.md",
		"changelog.go",
		"changelog_test.go",
	}
	got := NewEntryFiles(before, after)
	if want := []string{"2026-12-01-new-a.md", "2026-12-02-new-b.md"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// A rollback: the newer commit's entries are gone, nothing is new.
	if got := NewEntryFiles(after, before); len(got) != 0 {
		t.Errorf("rollback: got %v, want none", got)
	}
	if got := NewEntryFiles(nil, after); len(got) != 4 {
		t.Errorf("from nothing: got %v, want every entry", got)
	}
}

func TestDeployEntriesFromGit(t *testing.T) {
	dir := t.TempDir()
	g := gitRepo{dir: dir}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	ctx := context.Background()
	gitDo := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, surface, extra string) {
		t.Helper()
		body := "---\ntitle: " + name + "\ndate: " + name[:10] + "\nsummary: About " + name + ".\nsurface: " + surface + "\n" + extra + "---\n"
		if err := os.MkdirAll(filepath.Join(dir, "changelog"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "changelog", name+".md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitDo("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitDo("add", "-A")
	gitDo("commit", "-q", "-m", "no changelog yet")
	empty := gitDo("rev-parse", "HEAD")
	write("2026-11-01-first", "web", "")
	gitDo("add", "-A")
	gitDo("commit", "-q", "-m", "first")
	first := gitDo("rev-parse", "HEAD")
	write("2026-12-01-web-new", "web", "")
	write("2026-12-02-web-quiet", "web", "quiet: true\n")
	write("2026-12-01-cli-new", "cli", "gs_version: 1.0.0\n")
	write("2026-12-01-both-new", "both", "gs_version: 1.0.0\n")
	gitDo("add", "-A")
	gitDo("commit", "-q", "-m", "second")
	second := gitDo("rev-parse", "HEAD")

	got, err := deployEntries(ctx, g, first, second)
	if err != nil {
		t.Fatal(err)
	}
	if s := slugs(got); s != "web-quiet web-new" {
		t.Errorf("first..second = %q, want the two new web entries, newest first", s)
	}
	if got, err = deployEntries(ctx, g, second, first); err != nil || len(got) != 0 {
		t.Errorf("rollback = %q, %v; want nothing", slugs(got), err)
	}
	if got, err = deployEntries(ctx, g, empty, first); err != nil || slugs(got) != "first" {
		t.Errorf("from a commit with no changelog = %q, %v; want first", slugs(got), err)
	}
	if _, err = deployEntries(ctx, g, "0123456789abcdef0123456789abcdef01234567", second); err == nil {
		t.Error("a commit the clone lacks was not an error")
	}
	// An invalid new entry fails rather than posting half a changelog.
	write("2026-12-03-broken", "nowhere", "")
	gitDo("add", "-A")
	gitDo("commit", "-q", "-m", "broken")
	if _, err = deployEntries(ctx, g, second, "HEAD"); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("broken entry: err = %v", err)
	}
}
