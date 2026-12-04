//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// Issue #302: gs review create (and split, and commit --review) allocate
// the review on the server before the push that gives it a patchset. When
// that push never happens, the server keeps an open review with no
// patchset and no manifest row, which blocked gs cleanup until someone
// abandoned it by hand.

// TestDiscardLocalEditsAbandonsTheDroppedCarve: a split made with
// --no-push allocates R3. The server's stack then moves (another clone
// extends R2), so the split cannot be published, and the author drops
// it with gs sync --discard-local-edits. R3 was this clone's carve and
// never held a commit, so the sync abandons it rather than leaving it open.
func TestDiscardLocalEditsAbandonsTheDroppedCarve(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	buildSplittableStack(t, clone)
	mustGS(t, clone, "review", "split", "R2", "--at", revParse(t, clone, "HEAD~1"), "-t", "R3 = C", "--no-push")
	other := cloneExistingRepo(t, repo)
	mustGitIn(t, other, "checkout", "-q", "feat")
	mustGS(t, other, "sync")
	commitNewFile(t, other, "d.txt", "d\n", "D")
	mustGS(t, other, "push")

	if out, err := runGS(clone, "sync"); err == nil {
		t.Fatalf("sync over the unpublishable split succeeded:\n%s", out)
	}
	out := mustGS(t, clone, "sync", "--discard-local-edits")
	if !strings.Contains(out, "abandoned R3") {
		t.Errorf("sync --discard-local-edits does not say it abandoned R3:\n%s", out)
	}
	if got := reviewStatus(t, repo, "R3"); got != "abandoned" {
		t.Fatalf("R3 status = %q after its carve was discarded; want abandoned", got)
	}

	mustGS(t, clone, "submit", "--stack")
	mustGS(t, clone, "cleanup")
}

// TestCleanupAbandonsAnUnpushedCarve: a second clone carves a review over
// its own commit with --no-push and never pushes it (the shape a refused
// carve push leaves). Once the stack lands, gs cleanup abandons that empty
// review, since it holds no commits, and deletes the branch instead of
// refusing over it.
func TestCleanupAbandonsAnUnpushedCarve(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	branch := buildNReviewStack(t, clone, 2)
	other := cloneExistingRepo(t, repo)
	mustGitIn(t, other, "checkout", "-q", branch)
	commitNewFile(t, other, "late.txt", "late\n", "late")
	mustGS(t, other, "review", "create", "-t", "never pushed", "--no-push")
	if got := reviewStatus(t, repo, "R3"); got != "open" {
		t.Fatalf("R3 status = %q after the --no-push carve; want open", got)
	}

	mustGS(t, clone, "submit", "--stack")
	out, err := runGS(clone, "cleanup", "--dry-run")
	if err != nil {
		t.Fatalf("cleanup --dry-run refused over the unpushed carve: %v\n%s", err, out)
	}
	if !strings.Contains(out, "would abandon R3") {
		t.Errorf("cleanup --dry-run does not predict the abandon:\n%s", out)
	}
	if got := reviewStatus(t, repo, "R3"); got != "open" {
		t.Errorf("dry run changed R3 to %q", got)
	}
	out = mustGS(t, clone, "cleanup")
	if !strings.Contains(out, "abandoned R3") {
		t.Errorf("cleanup does not say it abandoned R3:\n%s", out)
	}
	if got := reviewStatus(t, repo, "R3"); got != "abandoned" {
		t.Errorf("R3 status = %q after cleanup; want abandoned", got)
	}
	if refExists(clone, "refs/heads/"+branch) {
		t.Errorf("cleanup kept the local branch %s", branch)
	}
}
