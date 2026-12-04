//go:build integration

package integration_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStackWorkflowInPartialClone runs the stack verbs in the clone `gs
// clone --partial` makes (--filter=blob:none), on a stack pushed from a
// full clone. The partial clone starts without the old
// version of shared.txt that R1's tip holds, so moving to R1 has to fetch it
// from the server on demand, and the amend, restack, land and revert that
// follow all run with objects arriving that way.
func TestStackWorkflowInPartialClone(t *testing.T) {
	t.Parallel()
	repo, full := newRepoAndClone(t)
	build2ReviewStackSharedFile(t, full)
	oldBlob := strings.TrimSpace(mustGitIn(t, full, "rev-parse", "feat~1:shared.txt"))

	partial := filepath.Join(t.TempDir(), "partial")
	mustGS(t, "", "clone", "--partial", repo, partial)
	mustGitIn(t, partial, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, partial, "config", "user.name", "alice")
	if got := strings.TrimSpace(mustGitIn(t, partial, "config", "--get", "remote.origin.partialclonefilter")); got != "blob:none" {
		t.Fatalf("gs clone --partial made a clone with partialclonefilter %q, want blob:none", got)
	}
	mustGitIn(t, partial, "checkout", "-q", "feat")
	missing := mustGitIn(t, partial, "rev-list", "--objects", "--all", "--missing=print")
	if !strings.Contains(missing, "?"+oldBlob) {
		t.Fatalf("R1's shared.txt (%s) was downloaded by the clone; the test needs it fetched on demand", oldBlob)
	}

	mustGS(t, partial, "checkout", "r1")
	if got := readFile(t, partial, "shared.txt"); got != "v1\n" {
		t.Fatalf("shared.txt at R1 = %q, want v1", got)
	}
	writeFile(t, partial, "r1b.txt", "r1b\n")
	mustGS(t, partial, "add", "r1b.txt")
	mustGS(t, partial, "amend", "--no-edit")
	mustGS(t, partial, "push")
	mustGS(t, partial, "top")
	if got := readFile(t, partial, "shared.txt"); got != "v2\n" {
		t.Fatalf("shared.txt at the restacked top = %q, want v2", got)
	}

	lgtmAs(t, bobToken, repo, "R1")
	lgtmAs(t, bobToken, repo, "R2")
	mustGS(t, partial, "submit", "--stack", "--squash")

	mustGS(t, partial, "revert", "R2")
	m := loadManifest(t, partial)
	if len(m.Reviews) != 1 {
		t.Fatalf("revert stack has %d reviews; want 1 (%s)", len(m.Reviews), manifestJSON(m))
	}
	lgtmAs(t, bobToken, repo, m.Reviews[0].ReviewID)
	mustGS(t, partial, "submit", "--stack", "--squash")

	mustGitIn(t, partial, "checkout", "-q", "main")
	mustGS(t, partial, "sync")
	if got := readFile(t, partial, "shared.txt"); got != "v1\n" {
		t.Errorf("shared.txt on main after reverting R2 = %q, want v1", got)
	}
	if !worktreeHas(t, partial, "r1b.txt") {
		t.Errorf("r1b.txt (R1's amend) missing from main")
	}
}

// TestSparseClone checks `gs clone --sparse <folder>`: only that folder is
// checked out, the clone is partial without asking, and a stack can be
// built and pushed from it.
func TestSparseClone(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndCloneWith(t, map[string]string{
		"svc/a.txt": "a\n",
		"lib/b.txt": "b\n",
	})
	sparse := filepath.Join(t.TempDir(), "sparse")
	mustGS(t, "", "clone", "--sparse", "svc", repo, sparse)
	mustGitIn(t, sparse, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, sparse, "config", "user.name", "alice")
	if !worktreeHas(t, sparse, "svc/a.txt") {
		t.Fatalf("svc/a.txt not checked out")
	}
	if worktreeHas(t, sparse, "lib/b.txt") {
		t.Fatalf("lib/b.txt checked out outside the sparse set")
	}
	if got := strings.TrimSpace(mustGitIn(t, sparse, "config", "--get", "remote.origin.partialclonefilter")); got != "blob:none" {
		t.Fatalf("sparse clone has partialclonefilter %q, want blob:none", got)
	}

	mustGitIn(t, sparse, "checkout", "-q", "-b", "feat")
	writeFile(t, sparse, "svc/c.txt", "c\n")
	mustGS(t, sparse, "add", "svc/c.txt")
	mustGS(t, sparse, "commit", "-m", "add svc/c", "--review", "-t", "svc: add c")
	if out := mustGS(t, sparse, "stack"); !strings.Contains(out, "svc: add c") {
		t.Fatalf("gs stack after the review was created:\n%s", out)
	}
}

func readFile(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}
