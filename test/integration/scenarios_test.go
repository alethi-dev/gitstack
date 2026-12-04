//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestScenarioQuickstart mirrors the README quickstart: build a 3-commit
// feature branch, carve it into two reviews, push, LGTM both, submit
// bottom-up. Run with `-v` to see the full transcript.
func TestScenarioQuickstart(t *testing.T) {
	t.Parallel()
	s := NewScenario(t)

	s.Git("checkout", "-q", "-b", "feat").MustSucceed()
	s.Commit("a.txt", "A\n", "A")
	s.Commit("b.txt", "B\n", "B")
	s.Commit("c.txt", "C\n", "C")

	// Vanilla branch push so the server knows feat exists before we carve.
	s.GS("push").MustSucceed()

	// Two reviews: R1 = {A, B}, R2 = {C}. The mid-stack carve defers its
	// push; the create that reaches the branch tip auto-pushes and
	// allocates patchset 1 for the whole stack.
	s.GS("review", "create", "HEAD~3..HEAD~1", "-t", "A+B").
		MustSucceed().
		ExpectStdout("created R1").
		ExpectStdout("push deferred")
	s.GS("review", "create", "HEAD~1..HEAD", "-t", "C").
		MustSucceed().
		ExpectStdout("created R2").
		ExpectStdout("R1 patchset 1").
		ExpectStdout("R2 patchset 1")

	// Bob LGTMs both, then alice submits the whole stack.
	s.LGTMAs("bob", "R1")
	s.LGTMAs("bob", "R2")

	s.GS("submit", "--stack").
		MustSucceed().
		ExpectStdout("submitted R1").
		ExpectStdout("submitted R2")
}

// TestScenarioLowercaseR verifies lowercase r<n> parses on every input site
// where review ids are accepted (checkout, submit, abandon). Display side
// keeps capital R per the design call.
func TestScenarioLowercaseR(t *testing.T) {
	t.Parallel()
	s := NewScenario(t)

	s.Git("checkout", "-q", "-b", "feat").MustSucceed()
	s.Commit("a.txt", "A\n", "A")
	s.GS("push").MustSucceed()
	s.GS("review", "create", "HEAD~1..HEAD", "-t", "one").MustSucceed()
	s.GS("push").MustSucceed()

	// Both cases accepted on checkout.
	s.GS("checkout", "R1").MustSucceed()
	s.GS("top").MustSucceed()
	s.GS("checkout", "r1").MustSucceed()
	s.GS("top").MustSucceed()

	// Submit with lowercase id as a non-owner writer — reaches the policy
	// gate, proving the lowercase id parsed.
	// (The failure proves the lowercase id parsed.)
	s.As("bob")
	s.GS("submit", "r1").
		MustFail().
		ExpectStderr("forbidden")

	// LGTM, then abandon with lowercase id. Confirmation output uses
	// capital R for display.
	s.As("alice")
	s.LGTMAs("bob", "R1")
	s.GS("review", "abandon", "r1", "--reason", "scrap").
		MustSucceed().
		ExpectStdout("abandoned R1")
}

// TestScenarioOverlapError covers the friendly error for `gs review create`
// pointed at commits already inside an existing review's slice. Regression
// coverage for the fix in commit ebc9c30: the error now names the
// containing review and suggests `gs review split <r> --at` instead of the
// misleading `gs sync` hint.
func TestScenarioOverlapError(t *testing.T) {
	t.Parallel()
	s := NewScenario(t)

	s.Git("checkout", "-q", "-b", "feat").MustSucceed()
	s.Commit("a.txt", "A\n", "A")
	s.Commit("b.txt", "B\n", "B")
	s.Commit("c.txt", "C\n", "C")
	s.GS("push").MustSucceed()

	// One review covering all three commits.
	s.GS("review", "create", "HEAD~3..HEAD", "-t", "all three").MustSucceed()
	s.GS("push").MustSucceed()

	// Try to create another review at c2 (inside R1's slice). New error path:
	// names R1, suggests split, does NOT mention gs sync.
	s.GS("review", "create", "c2", "-t", "should fail").
		MustFail().
		ExpectStderr("already in R1").
		ExpectStderr("gs review split R1 --at").
		ExpectNoStderr("gs sync")
}

// TestScenarioMidStackAmend exercises the differentiating feature: navigate
// to a middle review, edit a file, gs amend, push. The slice changed for
// the amended review (revised), the review above rebases (unchanged slice
// content), and the review below stays silent.
func TestScenarioMidStackAmend(t *testing.T) {
	t.Parallel()
	s := NewScenario(t)

	// Three-review stack, one commit each.
	s.Git("checkout", "-q", "-b", "feat").MustSucceed()
	s.Commit("a.txt", "A\n", "A")
	s.Commit("b.txt", "B\n", "B")
	s.Commit("c.txt", "C\n", "C")
	s.GS("push").MustSucceed()
	s.GS("review", "create", "HEAD~3..HEAD~2", "-t", "A").MustSucceed()
	s.GS("review", "create", "HEAD~2..HEAD~1", "-t", "B").MustSucceed()
	s.GS("review", "create", "HEAD~1..HEAD", "-t", "C").MustSucceed()
	s.GS("push").MustSucceed()

	// Navigate to R2, modify B's file, amend.
	s.GS("checkout", "r2").MustSucceed()
	s.WriteFile("b.txt", "B revised\n")
	s.Git("add", "b.txt").MustSucceed()
	s.GS("amend", "-m", "B revised").MustSucceed()

	// Push: R2 = revised (slice changed), R3 = rebased (slice unchanged but
	// base moved), R1 = silent (untouched).
	s.GS("push").MustSucceed().
		ExpectStdout("R2 patchset 2 (revised").
		ExpectStdout("R3 patchset 2 (rebased").
		ExpectNoStdout("R1 patchset")
}

// TestScenarioCarveFromUncoveredDefault verifies the default range when
// `gs review create` is called with no positional and no --last: it carves
// every uncovered commit from the top of the stack up to HEAD.
func TestScenarioCarveFromUncoveredDefault(t *testing.T) {
	t.Parallel()
	s := NewScenario(t)

	// Four commits, no reviews yet — uncovered region = all of them.
	s.Git("checkout", "-q", "-b", "feat").MustSucceed()
	s.Commit("a.txt", "A\n", "A")
	s.Commit("b.txt", "B\n", "B")
	s.Commit("c.txt", "C\n", "C")
	s.Commit("d.txt", "D\n", "D")
	s.GS("push").MustSucceed()

	// No positional, no --last: takes the full uncovered range. The
	// auto-push allocates the patchset; the integration tests pin slice
	// counts via the manifest, here we just confirm the patchset line.
	s.GS("review", "create", "-t", "all four").
		MustSucceed().
		ExpectStdout("created R1").
		ExpectStdout("R1 patchset 1")

	// Sanity: gs stack --commits should now show all four commits under R1
	// with no uncovered section.
	s.GS("stack", "--commits").MustSucceed().
		ExpectStdout("R1").
		ExpectNoStdout("uncovered")
}

// TestScenarioSplitAndResubmit covers the surgery flow: one review with
// three commits, split it into two (split pushes the new manifest itself),
// and confirm the manifest reflects the split.
func TestScenarioSplitAndResubmit(t *testing.T) {
	t.Parallel()
	s := NewScenario(t)

	s.Git("checkout", "-q", "-b", "feat").MustSucceed()
	s.Commit("a.txt", "A\n", "A")
	s.Commit("b.txt", "B\n", "B")
	s.Commit("c.txt", "C\n", "C")
	s.GS("push").MustSucceed()
	s.GS("review", "create", "HEAD~3..HEAD", "-t", "all three").
		MustSucceed().
		ExpectStdout("R1 patchset 1")

	// Split R1 at c2 (the middle commit). Lower keeps {A,B}, upper gets {C}.
	// The split pushes, allocating a new patchset for both.
	s.GS("review", "split", "r1", "--at", "c2").
		MustSucceed().
		ExpectStdout("split R1").
		ExpectStdout("R1 patchset 2").
		ExpectStdout("R2 patchset 1")

	// Nothing is left for a manual push to publish.
	s.GS("push").MustSucceed().
		ExpectNoStdout("patchset")

	// Top of the stack is now R2 with a single commit; gs stack --commits
	// shows the rearrangement.
	out := s.GS("stack", "--commits").MustSucceed().Stdout()
	if !strings.Contains(out, "R1") || !strings.Contains(out, "R2") {
		t.Errorf("expected both R1 and R2 in stack output:\n%s", out)
	}
}

// TestScenarioLastNMismatch covers the new --last semantics: --last N
// only succeeds when the uncovered commit count equals N. Otherwise it
// returns the ErrLastMismatch sentinel with a clear message instead of
// the confusing range-base/previous-tip error.
func TestScenarioLastNMismatch(t *testing.T) {
	t.Parallel()
	s := NewScenario(t)

	// Three uncovered commits, no reviews.
	s.Git("checkout", "-q", "-b", "feat").MustSucceed()
	s.Commit("a.txt", "A\n", "A")
	s.Commit("b.txt", "B\n", "B")
	s.Commit("c.txt", "C\n", "C")
	s.GS("push").MustSucceed()

	// --last 1 with 3 uncovered → mismatch.
	s.GS("review", "create", "--last", "1", "-t", "fewer").
		MustFail().
		ExpectStderr("--last N must match the uncovered commit count").
		ExpectStderr("have 3 uncovered, --last 1")

	// --last 5 with 3 uncovered → mismatch.
	s.GS("review", "create", "--last", "5", "-t", "more").
		MustFail().
		ExpectStderr("have 3 uncovered, --last 5")

	// --last 3 with 3 uncovered → success, full range carved.
	s.GS("review", "create", "--last", "3", "-t", "exactly").
		MustSucceed().
		ExpectStdout("created R1")
}

// TestScenarioCodeReviewFlow demonstrates a realistic back-and-forth: alice
// pushes a stack, bob reviews and leaves a line-anchored comment via
// `gs review comment` (the CommentAsLine helper), then both drive the CLI
// for everything else — bob reads, alice amends, alice resolves, bob LGTMs,
// alice submits.
//
// The transcript prefixes every line with [user] once the first As() switch
// happens, so the reader can see who's driving at all times.
func TestScenarioCodeReviewFlow(t *testing.T) {
	t.Parallel()
	s := NewScenario(t)

	// Alice builds a 2-review feature stack.
	s.Git("checkout", "-q", "-b", "feat").MustSucceed()
	s.Commit("user.go", "package user\n", "user model")
	s.Commit("endpoint.go", "package endpoint\n", "endpoint")
	s.GS("push").MustSucceed()
	s.GS("review", "create", "HEAD~2..HEAD~1", "-t", "user model").
		MustSucceed().
		ExpectStdout("push deferred")
	// Single-endpoint c<n> names just that one commit. c2 is the endpoint.go
	// commit, so this carves exactly it (same as HEAD~1..HEAD here) and —
	// having reached the branch tip — auto-pushes the whole stack.
	s.GS("review", "create", "c2", "-t", "endpoint").
		MustSucceed().
		ExpectStdout("R1 patchset 1").
		ExpectStdout("R2 patchset 1")

	// Bob takes a look. He anchors a comment to line 1 of user.go.
	thread := s.CommentAsLine("bob", "R1", "user.go", "1", "nit: lowercase the package doc")

	// Bob then reads via the CLI to confirm the comment is visible.
	s.As("bob")
	s.GS("review", "comments", "r1").
		MustSucceed().
		ExpectStdout("lowercase the package doc")

	// Alice switches back, reads the comment via the CLI, and fixes it by
	// amending R1's commit.
	s.As("alice")
	s.GS("review", "comments", "r1").
		MustSucceed().
		ExpectStdout("lowercase the package doc")

	s.GS("checkout", "r1").MustSucceed()
	s.WriteFile("user.go", "// package user — the user model.\npackage user\n")
	s.Git("add", "user.go").MustSucceed()
	s.GS("amend", "-m", "user model").MustSucceed()
	s.GS("push").MustSucceed().
		ExpectStdout("R1 patchset 2 (revised").
		ExpectStdout("R2 patchset 2 (rebased")

	// Alice (the change author) resolves bob's thread now that it's fixed.
	s.GS("review", "resolve", "r1", thread).
		MustSucceed().
		ExpectStdout("resolved " + thread)

	// Bob comes back, sees the fix, LGTMs both reviews.
	s.As("bob")
	s.GS("review", "approve", "r1").MustSucceed()
	s.GS("review", "approve", "r2").MustSucceed()

	// Alice submits the whole stack.
	s.As("alice")
	s.GS("submit", "--stack").
		MustSucceed().
		ExpectStdout("submitted R1").
		ExpectStdout("submitted R2")
}

// TestScenarioLGTMStickyAcrossRebaseResetsOnRevise demonstrates the LGTM
// stickiness rule: when a review is rebased (slice content unchanged, base
// moved), reviewer LGTMs are preserved. When a review is revised (slice
// content changed), LGTMs reset.
func TestScenarioLGTMStickyAcrossRebaseResetsOnRevise(t *testing.T) {
	t.Parallel()
	s := NewScenario(t)

	// Two-review stack: R1={A}, R2={B}.
	s.Git("checkout", "-q", "-b", "feat").MustSucceed()
	s.Commit("a.txt", "A\n", "A")
	s.Commit("b.txt", "B\n", "B")
	s.GS("push").MustSucceed()
	s.GS("review", "create", "HEAD~2..HEAD~1", "-t", "A").MustSucceed()
	s.GS("review", "create", "HEAD~1..HEAD", "-t", "B").MustSucceed()
	s.GS("push").MustSucceed()

	// Bob LGTMs R2.
	s.LGTMAs("bob", "R2")
	if got := s.ActiveLGTMCount("R2"); got != 1 {
		t.Fatalf("baseline LGTM count = %d; want 1", got)
	}

	// 1) Rebase R2 by amending R1 (slice content of R2 doesn't change; base
	//    moves A → A'). LGTM must survive.
	s.GS("checkout", "r1").MustSucceed()
	s.WriteFile("a.txt", "A revised\n")
	s.Git("add", "a.txt").MustSucceed()
	s.GS("amend", "-m", "A revised").MustSucceed()
	s.GS("push").MustSucceed().
		ExpectStdout("R1 patchset 2 (revised").
		ExpectStdout("R2 patchset 2 (rebased")
	if got := s.ActiveLGTMCount("R2"); got != 1 {
		t.Errorf("after rebase, R2 LGTM count = %d; want 1 (sticky across rebase)", got)
	}

	// 2) Revise R2 directly (slice content changes). LGTM must reset.
	s.GS("checkout", "r2").MustSucceed()
	s.WriteFile("b.txt", "B revised\n")
	s.Git("add", "b.txt").MustSucceed()
	s.GS("amend", "-m", "B revised").MustSucceed()
	s.GS("push").MustSucceed().ExpectStdout("R2 patchset 3 (revised")
	if got := s.ActiveLGTMCount("R2"); got != 0 {
		t.Errorf("after revise, R2 LGTM count = %d; want 0 (reset on revise)", got)
	}
}
