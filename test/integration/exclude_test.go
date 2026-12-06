//go:build integration

package integration_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Issue #166: gs used to write a `.gitignore` (ignoring /.gitstack/) into the
// working tree on its first manifest write and leave it untracked — the tree
// then read as dirty and gs's own guarded verbs refused until the user
// committed gs's bookkeeping file (this suite carried a commitGitignore
// workaround). gs now writes the rule to the machine-local .git/info/exclude
// instead: nothing appears in the working tree, nothing to commit.
func TestFirstUseWritesInfoExcludeAndLeavesTreeClean(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-exclude")
	commitNewFile(t, clone, "feat.txt", "work\n", "feat: work")
	reviewCreate(t, clone, "HEAD~1..HEAD", "exclude regression") // first manifest write + push

	// No working-tree .gitignore, ever.
	if _, err := os.Stat(filepath.Join(clone, ".gitignore")); !os.IsNotExist(err) {
		t.Fatalf("gs wrote a working-tree .gitignore (stat err=%v)", err)
	}
	// The ignore rule landed in the machine-local exclude file.
	body, err := os.ReadFile(filepath.Join(clone, ".git", "info", "exclude"))
	if err != nil || !strings.Contains(string(body), "/.gitstack/*\n!/.gitstack/*.toml\n!/.gitstack/issue_templates/\n!/.gitstack/policy.star\n") {
		t.Fatalf("info/exclude missing the .gitstack rules (err=%v):\n%s", err, body)
	}
	// The tree is fully clean — to gs AND to plain git (the .gitstack/
	// sidecar is excluded, and there is no untracked .gitignore).
	if out := mustGitIn(t, clone, "status", "--porcelain"); strings.TrimSpace(out) != "" {
		t.Fatalf("tree not clean after first use:\n%s", out)
	}
	// The guarded verbs the old workaround existed for succeed with nothing
	// committed beyond the user's own work.
	mustGS(t, clone, "sync")
	mustGS(t, clone, "push")
}

// A .gitignore is user work like any other path: an untracked one, or an
// edit to a tracked one, makes the tree dirty and the push gate refuses it.
func TestUserGitignoreRefused(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-gitignore")
	commitNewFile(t, clone, "feat.txt", "work\n", "feat: work")
	reviewCreate(t, clone, "HEAD~1..HEAD", "user gitignore")

	// An untracked .gitignore is dirty, even one holding only /.gitstack/.
	writeFile(t, clone, ".gitignore", "/.gitstack/\n")
	out, err := runGS(clone, "push")
	if err == nil {
		t.Fatalf("expected gs push to refuse user .gitignore content; got success:\n%s", out)
	}
	if !strings.Contains(out, "uncommitted changes are not pushed") {
		t.Fatalf("push output missing dirty-worktree explanation:\n%s", out)
	}

	// Commit the .gitignore, then edit it: a modification to a tracked
	// .gitignore is user work too.
	mustGS(t, clone, "add", ".gitignore")
	mustGS(t, clone, "commit", "-m", "chore: ignore .gitstack")
	mustGS(t, clone, "push")
	writeFile(t, clone, ".gitignore", "/.gitstack/\nnode_modules\nvendor\n")
	out, err = runGS(clone, "push")
	if err == nil {
		t.Fatalf("expected gs push to refuse tracked .gitignore edit; got success:\n%s", out)
	}
	if !strings.Contains(out, "uncommitted changes are not pushed") {
		t.Fatalf("push output missing dirty-worktree explanation:\n%s", out)
	}
}

// Repo config lives in .gitstack/ beside gs's bookkeeping. A clone from an
// older gs excludes the whole directory, which made `gs add` refuse a new
// policy.toml and pushed agents toward raw `git add -f`. gs add must stage it,
// the next manifest write must migrate the exclude so git sees config again,
// and an uncommitted config edit is user work the push gate refuses.
func TestRepoConfigStagesThroughGSAdd(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	writeFile(t, clone, ".git/info/exclude", "/.gitstack/\n")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-policy")

	writeFile(t, clone, ".gitstack/policy.toml", "[prune]\nkeep = [\"production\"]\n")
	mustGS(t, clone, "add", ".gitstack/policy.toml")
	mustGS(t, clone, "commit", "-m", "policy: keep production from prune")
	reviewCreate(t, clone, "HEAD~1..HEAD", "policy: keep production")
	if out := mustGitIn(t, clone, "show", "--name-status", "--format=", "HEAD"); strings.TrimSpace(out) != "A\t.gitstack/policy.toml" {
		t.Fatalf("commit content = %q; want only the new policy.toml", out)
	}

	body, err := os.ReadFile(filepath.Join(clone, ".git", "info", "exclude"))
	if err != nil || string(body) != "/.gitstack/*\n!/.gitstack/*.toml\n!/.gitstack/issue_templates/\n!/.gitstack/policy.star\n" {
		t.Fatalf("legacy exclude not migrated (err=%v):\n%s", err, body)
	}
	if out := mustGitIn(t, clone, "status", "--porcelain"); strings.TrimSpace(out) != "" {
		t.Fatalf("bookkeeping visible after migration:\n%s", out)
	}

	writeFile(t, clone, ".gitstack/policy.toml", "[prune]\nkeep = [\"production\", \"staging\"]\n")
	out, err := runGS(clone, "push")
	if err == nil {
		t.Fatalf("expected gs push to refuse an uncommitted policy.toml edit; got success:\n%s", out)
	}
	if !strings.Contains(out, "uncommitted changes are not pushed") {
		t.Fatalf("push output missing dirty-worktree explanation:\n%s", out)
	}
}
