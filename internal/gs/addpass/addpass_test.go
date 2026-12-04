package addpass

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunForwardsArgsToGitAdd(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	path := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(path, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), dir, []string{"hello.txt"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	out, err := exec.Command("git", "-C", dir, "diff", "--cached", "--name-only").Output()
	if err != nil {
		t.Fatalf("git diff --cached: %v", err)
	}
	if got := string(out); got != "hello.txt\n" {
		t.Fatalf("staged files = %q; want \"hello.txt\\n\"", got)
	}
}

func TestRunSurfacesGitExitCode(t *testing.T) {
	dir := t.TempDir()
	err := Run(context.Background(), dir, []string{"nope.txt"})
	if err == nil {
		t.Fatal("expected error for non-repo, got nil")
	}
}

// A whole-directory ignore (older gs's info/exclude line, or a repo
// .gitignore listing /.gitstack/) must not stop gs add from staging repo
// config, alongside ordinary paths and from a subdirectory.
func TestRunStagesIgnoredRepoConfig(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "info", "exclude"), []byte("/.gitstack/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{".gitstack/policy.toml", ".gitstack/branch-reviews.json", "sub/a.txt"} {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sub := filepath.Join(dir, "sub")
	if err := Run(context.Background(), sub, []string{"../.gitstack/policy.toml", "a.txt"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	out, err := exec.Command("git", "-C", dir, "diff", "--cached", "--name-only").Output()
	if err != nil {
		t.Fatalf("git diff --cached: %v", err)
	}
	if got, want := string(out), ".gitstack/policy.toml\nsub/a.txt\n"; got != want {
		t.Fatalf("staged files = %q; want %q", got, want)
	}
	// Bookkeeping stays ignored: naming it is still refused.
	if err := Run(context.Background(), dir, []string{".gitstack/branch-reviews.json"}); err == nil {
		t.Fatal("staging bookkeeping should still be refused")
	}
}

// initTracked makes a repo with gs's info/exclude lines and commits the
// given files, so rm and mv have tracked paths to work on.
func initTracked(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, ".git", "info", "exclude"), []byte("/.gitstack/*\n!/.gitstack/*.toml\n!/.gitstack/issue_templates/\n!/.gitstack/policy.star\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range append(files, ".gitstack/branch-reviews.json") {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(append([]string{"add", "--"}, files...)...)
	git("commit", "-q", "-m", "init")
	return dir
}

func stagedStatus(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "diff", "--cached", "--name-status").Output()
	if err != nil {
		t.Fatalf("git diff --cached: %v", err)
	}
	return string(out)
}

func TestRemoveStagesDelete(t *testing.T) {
	dir := initTracked(t, "a.txt", "sub/b.txt")
	if err := Remove(context.Background(), filepath.Join(dir, "sub"), []string{"b.txt", "../a.txt"}); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if got, want := stagedStatus(t, dir), "D\ta.txt\nD\tsub/b.txt\n"; got != want {
		t.Fatalf("staged = %q; want %q", got, want)
	}
}

func TestMoveStagesRename(t *testing.T) {
	dir := initTracked(t, "a.txt", ".gitstack/policy.toml")
	if err := Move(context.Background(), dir, []string{"a.txt", "b.txt"}); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if got, want := stagedStatus(t, dir), "R100\ta.txt\tb.txt\n"; got != want {
		t.Fatalf("staged = %q; want %q", got, want)
	}
	// Renaming repo config inside .gitstack/ is ordinary.
	if err := Move(context.Background(), dir, []string{".gitstack/policy.toml", ".gitstack/checks.toml"}); err != nil {
		t.Fatalf("Move config: %v", err)
	}
}

// No verb may stage, delete or move the manifest or the bookkeeping beside
// it, whatever the flags, and moving the whole .gitstack directory would
// carry the manifest along.
func TestBookkeepingRefused(t *testing.T) {
	dir := initTracked(t, "a.txt", "b.json", ".gitstack/policy.toml")
	ctx := context.Background()
	cases := []struct {
		name string
		run  func() error
	}{
		{"add -f", func() error { return Run(ctx, dir, []string{"-f", ".gitstack/branch-reviews.json"}) }},
		{"rm", func() error { return Remove(ctx, dir, []string{"--", ".gitstack/branch-reviews.json"}) }},
		{"rm from subdir", func() error {
			return Remove(ctx, filepath.Join(dir, ".gitstack"), []string{"branch-reviews.json"})
		}},
		{"rm absolute", func() error {
			return Remove(ctx, dir, []string{filepath.Join(dir, ".gitstack", "branch-reviews.json")})
		}},
		{"mv source", func() error { return Move(ctx, dir, []string{".gitstack/branch-reviews.json", "x.json"}) }},
		{"mv dir", func() error { return Move(ctx, dir, []string{".gitstack", "elsewhere"}) }},
		{"mv onto", func() error { return Move(ctx, dir, []string{"-f", "b.json", ".gitstack/branch-reviews.json"}) }},
		{"mv into", func() error { return Move(ctx, dir, []string{"b.json", ".gitstack"}) }},
	}
	for _, tc := range cases {
		err := tc.run()
		if err == nil || !strings.Contains(err.Error(), "bookkeeping") {
			t.Errorf("%s: err = %v; want a bookkeeping refusal", tc.name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".gitstack", "branch-reviews.json")); err != nil {
		t.Fatalf("manifest touched: %v", err)
	}
	if got := stagedStatus(t, dir); got != "" {
		t.Fatalf("staged = %q; want nothing", got)
	}
	// A config file may still move into .gitstack/.
	if err := os.WriteFile(filepath.Join(dir, "checks.toml"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, dir, []string{"checks.toml"}); err != nil {
		t.Fatal(err)
	}
	if err := Move(ctx, dir, []string{"checks.toml", ".gitstack"}); err != nil {
		t.Fatalf("Move config into .gitstack: %v", err)
	}
}

// A repo's issue templates in .gitstack/issue_templates are committed
// like its config: gs add stages the folder, or one template, though
// gs's exclude lines hide the folder from git status.
func TestRunStagesIssueTemplates(t *testing.T) {
	dir := initTracked(t, "README.md")
	for _, p := range []string{".gitstack/issue_templates/bug_report.md", ".gitstack/issue_templates/feature.md"} {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("---\nname: x\n---\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := Run(context.Background(), dir, []string{".gitstack/issue_templates"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := stagedStatus(t, dir); got != "A\t.gitstack/issue_templates/bug_report.md\nA\t.gitstack/issue_templates/feature.md\n" {
		t.Fatalf("staged = %q", got)
	}
}

// policy.star is committed config: gs add stages it, also in a clone
// whose exclude predates its line and still hides it from git.
func TestRunStagesPolicyStar(t *testing.T) {
	dir := initTracked(t, "README.md")
	if err := os.WriteFile(filepath.Join(dir, ".git", "info", "exclude"), []byte("/.gitstack/*\n!/.gitstack/*.toml\n!/.gitstack/issue_templates/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitstack", "policy.star"), []byte("def review(r):\n    return []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), dir, []string{".gitstack/policy.star"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := stagedStatus(t, dir); got != "A\t.gitstack/policy.star\n" {
		t.Fatalf("staged = %q", got)
	}
}

// A state file the repo commits is not gs's (gs ignores it), and gs rm
// --cached is how the repo stops tracking it: git leaves the file on disk.
func TestRemoveCachedUntracksCommittedBookkeeping(t *testing.T) {
	dir := initTracked(t, "a.txt")
	p := filepath.Join(dir, ".gitstack", "pending-force.json")
	if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-f", ".gitstack/pending-force.json"}, {"commit", "-q", "-m", "state"}} {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := Remove(context.Background(), dir, []string{"--cached", ".gitstack/pending-force.json"}); err != nil {
		t.Fatalf("Remove --cached: %v", err)
	}
	if got, want := stagedStatus(t, dir), "D\t.gitstack/pending-force.json\n"; got != want {
		t.Fatalf("staged = %q; want %q", got, want)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("file left the working tree: %v", err)
	}
}
