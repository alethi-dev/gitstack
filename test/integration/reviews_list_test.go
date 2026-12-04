//go:build integration

package integration_test

import (
	"os/exec"
	"strings"
	"testing"
)

// TestReviewsListDefaultShowsMine verifies the default `gs review list` (no flags)
// lists reviews where the caller is author or reviewer.
func TestReviewsListDefaultShowsMine(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	out := mustGS(t, clone, "review", "list")
	for _, id := range []string{"R1", "R2", "R3"} {
		if !strings.Contains(out, id) {
			t.Errorf("expected default reviews list to include %s; got:\n%s", id, out)
		}
	}
}

// TestReviewsListFilterByStatus verifies --status=landed surfaces only the
// landed reviews; open ones drop out.
func TestReviewsListFilterByStatus(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "bottom")
	reviewCreate(t, clone, "HEAD~1..HEAD", "top")
	mustGS(t, clone, "push")
	lgtmAs(t, bobToken, repo, "R1")
	if out, err := runGS(clone, "submit", "R1", "--squash"); err != nil {
		t.Fatalf("submit R1: %v\n%s", err, out)
	}

	// CLI accepts the user-facing token "merged"; client maps it to the
	// server's "landed" status code.
	out := mustGS(t, clone, "review", "list", "--status", "merged")
	if !strings.Contains(out, "R1") {
		t.Errorf("expected R1 in --status=merged; got:\n%s", out)
	}
	if strings.Contains(out, "R2") {
		t.Errorf("R2 (open) should not appear under --status=merged; got:\n%s", out)
	}
}

// TestReviewsListFilterByBranch verifies --branch narrows the list to one
// branch. Uses two clones of the same repo to keep per-clone manifests
// separate — `gs commit` doesn't tolerate switching branches inside one
// clone today (the manifest is workdir-scoped, not branch-scoped).
func TestReviewsListFilterByBranch(t *testing.T) {
	t.Parallel()
	repo, cloneA := newRepoAndClone(t)
	build3ReviewStack(t, cloneA) // R1,R2,R3 on 'feat'

	// Second clone for the 'other' branch.
	cloneB := t.TempDir()
	cloneURL := serverURL + "/" + repo + ".git"
	if out, err := exec.Command("git", "clone", "-q", cloneURL, cloneB).CombinedOutput(); err != nil {
		t.Fatalf("clone B: %v\n%s", err, out)
	}
	mustGitIn(t, cloneB, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, cloneB, "config", "user.name", "alice")
	mustGitIn(t, cloneB, "checkout", "-q", "-b", "other")
	commitNewFile(t, cloneB, "z.txt", "z\n", "Z")
	mustGS(t, cloneB, "push")
	reviewCreate(t, cloneB, "HEAD~1..HEAD", "Z")
	mustGS(t, cloneB, "push")

	out := mustGS(t, cloneA, "review", "list", "--branch", "feat")
	for _, id := range []string{"R1", "R2", "R3"} {
		if !strings.Contains(out, id) {
			t.Errorf("expected --branch=feat to include %s; got:\n%s", id, out)
		}
	}
	if strings.Contains(out, "R4") {
		t.Errorf("R4 belongs to 'other' branch; should not appear in --branch=feat:\n%s", out)
	}
}

// TestReviewsListEmpty verifies the "no reviews" rendering on a repo with
// none owned by the caller and no --all.
func TestReviewsListEmpty(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	out := mustGS(t, clone, "review", "list")
	if !strings.Contains(out, "no reviews") {
		t.Errorf("expected 'no reviews' message; got:\n%s", out)
	}
}
