//go:build integration

package integration_test

import (
	"strings"
	"testing"
	"time"
)

// TestAutomergeOnCreateLandsOncePushed drives `gs review create --automerge`
// through the bottom-up carve: the first carve defers its push, so automerge
// waits, and the carve that reaches the tip pushes and turns it on. The stack
// then lands by itself once it has the LGTM the policy asks for.
func TestAutomergeOnCreateLandsOncePushed(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{
		".gitstack/policy.star": starOf("lgtms(1)"),
	})
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")

	out := mustGS(t, clone, "review", "create", "HEAD~2..HEAD~1", "-t", "A", "--automerge")
	if !strings.Contains(out, "push deferred") || !strings.Contains(out, "automerge turns on when the stack is pushed") {
		t.Fatalf("mid-stack carve should defer automerge with the push; got:\n%s", out)
	}
	if out := mustGS(t, clone, "stack", "automerge"); !strings.Contains(out, "turns on for feat at the next push") {
		t.Fatalf("gs stack automerge should report the pending request; got:\n%s", out)
	}

	out = mustGS(t, clone, "review", "create", "-t", "B")
	if !strings.Contains(out, "automerge on:") {
		t.Fatalf("the carve that pushes should turn automerge on; got:\n%s", out)
	}
	if out := mustGS(t, clone, "stack"); !strings.Contains(out, "automerge on") {
		t.Fatalf("gs stack should show automerge on; got:\n%s", out)
	}
	if got := reviewStatus(t, repo, "R1"); got != "open" {
		t.Fatalf("R1 is %s before any LGTM, want open", got)
	}

	lgtmAs(t, bobToken, repo, "R1")
	lgtmAs(t, bobToken, repo, "R2")
	waitForCondition(t, 20*time.Second, "automerge to land the stack", func() bool {
		return reviewStatus(t, repo, "R2") == "landed"
	})
	if got := reviewStatus(t, repo, "R1"); got != "landed" {
		t.Fatalf("R1 is %s, want landed with the stack", got)
	}
}

// TestStackAutomergeOnOff covers `gs commit --review --automerge` on a
// branch's first review (which pushes, so automerge turns on at once) and
// toggling it with `gs stack automerge off|on`.
func TestStackAutomergeOnOff(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndCloneWith(t, map[string]string{
		".gitstack/policy.star": starOf("lgtms(1)"),
	})
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	writeFile(t, clone, "a.txt", "a\n")
	mustGS(t, clone, "add", "a.txt")

	out := mustGS(t, clone, "commit", "-m", "A", "--review", "-t", "A", "--automerge")
	if !strings.Contains(out, "automerge on:") {
		t.Fatalf("commit --review --automerge should turn automerge on; got:\n%s", out)
	}

	if out := mustGS(t, clone, "stack", "automerge", "off"); !strings.Contains(out, "automerge off for feat") {
		t.Fatalf("off: got:\n%s", out)
	}
	if out := mustGS(t, clone, "stack", "automerge"); !strings.Contains(out, "automerge off for feat") {
		t.Fatalf("state after off: got:\n%s", out)
	}
	if out := mustGS(t, clone, "stack"); strings.Contains(out, "automerge") {
		t.Fatalf("gs stack should not mention automerge when off; got:\n%s", out)
	}

	// The stack is pushed, so on applies at once.
	if out := mustGS(t, clone, "stack", "automerge", "on"); !strings.Contains(out, "automerge on for feat") {
		t.Fatalf("on: got:\n%s", out)
	}
	if out := mustGS(t, clone, "stack"); !strings.Contains(out, "automerge on") {
		t.Fatalf("gs stack should show automerge on; got:\n%s", out)
	}

	// --automerge needs --review.
	writeFile(t, clone, "b.txt", "b\n")
	mustGS(t, clone, "add", "b.txt")
	if out, err := runGS(clone, "commit", "-m", "B", "--automerge"); err == nil || !strings.Contains(out, "requires --review") {
		t.Fatalf("commit --automerge without --review should refuse; err=%v out:\n%s", err, out)
	}
}

// TestAutomergeConflictFlagsNeedsRebase turns automerge on for a stack
// whose file a land on main has since changed, so its land cannot replay.
// The refusal flags the review needs_rebase instead of leaving automerge to
// retry in silence; gs sync and the resolved push clear the flag, and
// automerge lands the stack once it has its LGTM again.
func TestAutomergeConflictFlagsNeedsRebase(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{
		".gitstack/policy.star": starOf("lgtms(1)"),
	})
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "shared.txt", "from feat\n", "feat adds shared")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "conflicts later")
	lgtmAs(t, bobToken, repo, "R1")

	// main takes its own shared.txt first.
	landOnMainFromSecondClone(t, repo, "shared.txt")

	mustGS(t, clone, "stack", "automerge", "on")
	waitForCondition(t, 45*time.Second, "automerge to flag R1 needs_rebase", func() bool {
		return reviewNeedsRebase(t, repo, "R1")
	})
	if got := reviewStatus(t, repo, "R1"); got != "open" {
		t.Fatalf("R1 is %s, want open: its land conflicts", got)
	}
	out, err := runGS(clone, "submit", "R1")
	if err == nil {
		t.Fatalf("submit landed a review flagged needs_rebase:\n%s", out)
	}
	for _, want := range []string{"(needs_rebase)", "conflicting files: shared.txt", "next: gs sync"} {
		if !strings.Contains(out, want) {
			t.Errorf("submit output lacks %q:\n%s", want, out)
		}
	}

	out, err = runGS(clone, "sync")
	if err == nil || !strings.Contains(out, "gs sync --continue") {
		t.Fatalf("gs sync did not pause on the conflict: err=%v\n%s", err, out)
	}
	writeFile(t, clone, "shared.txt", "resolved\n")
	mustGS(t, clone, "add", "shared.txt")
	mustGS(t, clone, "sync", "--continue")
	if reviewNeedsRebase(t, repo, "R1") {
		t.Fatal("R1 still needs_rebase after the resolved push")
	}

	// The resolution changed R1, so it needs its LGTM again.
	lgtmAs(t, bobToken, repo, "R1")
	waitForCondition(t, 45*time.Second, "automerge to land the rebased stack", func() bool {
		return reviewStatus(t, repo, "R1") == "landed"
	})
}
