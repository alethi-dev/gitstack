//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestResolvesAccumulateAcrossMidStackAmends reproduces issue #169: two
// reviews, one open thread on each, each amended with its own --resolves via
// gs checkout between them, ONE gs push at the end. The documented contract
// ("repeatable, accumulates across commits/amends, sent on the next push")
// requires BOTH threads to be resolved server-side after that single push.
func TestResolvesAccumulateAcrossMidStackAmends(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "foo.go", "hello-foo\n", "A")
	commitNewFile(t, clone, "bar.go", "hello-bar\n", "B")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "R1")
	reviewCreate(t, clone, "HEAD~1..HEAD", "R2")
	mustGS(t, clone, "push")

	m := loadManifest(t, clone)
	if len(m.Reviews) != 2 {
		t.Fatalf("expected 2 reviews, got %d", len(m.Reviews))
	}
	r1, r2 := m.Reviews[0].ReviewID, m.Reviews[1].ReviewID

	aSHA := revParse(t, clone, "HEAD~1")
	bSHA := revParse(t, clone, "HEAD")
	c1 := submitComment(t, bobToken, repo, r1, "fix foo", map[string]any{
		"kind": "line", "commit_sha": aSHA, "file": "foo.go", "start_line": 1, "end_line": 1,
	})
	c2 := submitComment(t, bobToken, repo, r2, "fix bar", map[string]any{
		"kind": "line", "commit_sha": bSHA, "file": "bar.go", "start_line": 1, "end_line": 1,
	})

	// Mid-stack amend on the bottom review, resolving its thread.
	mustGS(t, clone, "checkout", r1)
	writeFile(t, clone, "foo.go", "foo fixed\n")
	mustGS(t, clone, "add", "foo.go")
	mustGS(t, clone, "amend", "--no-edit", "--resolves", c1)

	// Amend the top review too, resolving its thread.
	mustGS(t, clone, "checkout", r2)
	writeFile(t, clone, "bar.go", "bar fixed\n")
	mustGS(t, clone, "add", "bar.go")
	mustGS(t, clone, "amend", "--no-edit", "--resolves", c2)

	// ONE push at the end must drain both accumulated resolves.
	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	// The push reports each server-side resolve so a silent failure is
	// impossible to misread as success (issue #169's misdiagnosis).
	for _, id := range []string{c1, c2} {
		if !strings.Contains(out, "resolved thread "+id) {
			t.Errorf("push output missing 'resolved thread %s':\n%s", id, out)
		}
	}

	if c := findComment(listComments(t, repo, r1, 0), c1); c == nil {
		t.Fatalf("comment %s missing on %s", c1, r1)
	} else if !threadResolved(c) {
		t.Errorf("thread %s on %s: resolved = false; want true after accumulated --resolves + one push", c1, r1)
	}
	if c := findComment(listComments(t, repo, r2, 0), c2); c == nil {
		t.Fatalf("comment %s missing on %s", c2, r2)
	} else if !threadResolved(c) {
		t.Errorf("thread %s on %s: resolved = false; want true after accumulated --resolves + one push", c2, r2)
	}
}

// TestResolvesSurviveConflictedAmendContinue pins the real loss mechanism
// found while root-causing issue #169: a mid-stack `gs amend --resolves` that
// pauses on a rebase conflict and resumes via `gs amend --continue` must still
// deliver its resolves on the next push (before the fix they were silently
// dropped — gsstate carried no resolves and Continue never appended them).
func TestResolvesSurviveConflictedAmendContinue(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	// R1 adds shared.txt v1; R2 overwrites it with v2 — amending R1's version
	// of shared.txt guarantees a conflict when R2's commit replays.
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "shared.txt", "v1\n", "R1 adds shared")
	commitNewFile(t, clone, "shared.txt", "v2\n", "R2 modifies shared")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "R1")
	reviewCreate(t, clone, "HEAD~1..HEAD", "R2")
	mustGS(t, clone, "push")

	m := loadManifest(t, clone)
	r1 := m.Reviews[0].ReviewID
	aSHA := revParse(t, clone, "HEAD~1")
	c1 := submitComment(t, bobToken, repo, r1, "needs fix", map[string]any{
		"kind": "line", "commit_sha": aSHA, "file": "shared.txt", "start_line": 1, "end_line": 1,
	})

	mustGS(t, clone, "checkout", r1)
	writeFile(t, clone, "shared.txt", "v1-amended\n")
	mustGS(t, clone, "add", "shared.txt")
	out, err := runGS(clone, "amend", "--no-edit", "--resolves", c1)
	if err == nil {
		t.Fatalf("amend unexpectedly clean (fixture must conflict):\n%s", out)
	}
	if !strings.Contains(out, "rebase paused on conflict") {
		t.Fatalf("amend failed for the wrong reason: %v\n%s", err, out)
	}

	// Resolve the conflict keeping R2's content, resume, push once.
	writeFile(t, clone, "shared.txt", "v2\n")
	mustGS(t, clone, "add", "shared.txt")
	mustGS(t, clone, "amend", "--continue")
	pushOut, perr := runGS(clone, "push")
	if perr != nil {
		t.Fatalf("push: %v\n%s", perr, pushOut)
	}
	if !strings.Contains(pushOut, "resolved thread "+c1) {
		t.Errorf("push output missing 'resolved thread %s':\n%s", c1, pushOut)
	}
	if c := findComment(listComments(t, repo, r1, 0), c1); c == nil {
		t.Fatalf("comment %s missing on %s", c1, r1)
	} else if !threadResolved(c) {
		t.Errorf("thread %s: resolved = false; want true after conflicted amend --continue + push", c1)
	}
}
