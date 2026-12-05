//go:build integration

package integration_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestStackShowsAllReviews verifies gs stack output contains every review id
// and title, with the @ marker on the top review (HEAD position after a
// freshly-built stack).
func TestStackShowsAllReviews(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	// -v adds the base row; the compact view elides it.
	out := mustGS(t, clone, "stack", "-v")
	for _, id := range []string{"R1", "R2", "R3"} {
		if !strings.Contains(out, id) {
			t.Errorf("gs stack missing %s:\n%s", id, out)
		}
	}
	if line := lineWithID(out, "R3"); !strings.HasPrefix(line, "> ") {
		t.Errorf("'>' marker should be on R3 (top of stack) right after build; got:\n%s", out)
	}
	for _, id := range []string{"R1", "R2"} {
		if line := lineWithID(out, id); strings.HasPrefix(line, "> ") {
			t.Errorf("'>' marker should not be on %s; got:\n%s", id, out)
		}
	}
	if !strings.Contains(out, "base main") {
		t.Errorf("expected verbose base row 'base main'; got:\n%s", out)
	}
}

// TestStackCommitsDetachedShowsWholeStack verifies --commits renders the
// branch's full stack even when HEAD is detached at a middle review.
func TestStackCommitsDetachedShowsWholeStack(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	mustGS(t, clone, "checkout", "R2")
	out := mustGS(t, clone, "stack", "--commits")
	for _, want := range []string{"R1", "R2", "R3", "c1", "c2", "c3"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stack --commits while detached missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "@ c2") {
		t.Fatalf("@ marker should stay on detached R2 commit; got:\n%s", out)
	}
}

// TestStackFlagsWipBeforePushReviewAfter verifies the per-review pending
// detection: after an amend, intermediates flip to [draft]; after a push,
// they flip back to [review].
func TestStackFlagsWipBeforePushReviewAfter(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndCloneWith(t, oneLGTMPolicy)
	build3ReviewStack(t, clone)
	mustGS(t, clone, "stack", "ready") // drafts would hide the state

	// Mid-stack amend → R1, R2, R3 all diverge from server.
	mustGS(t, clone, "checkout", "R1")
	writeFile(t, clone, "r1.txt", "r1 amended\n")
	mustGS(t, clone, "add", "r1.txt")
	mustGS(t, clone, "amend", "-m", "r1 amended")

	preOut := mustGS(t, clone, "stack")
	for _, id := range []string{"R1", "R2", "R3"} {
		// Each row's state column must show draft (not review) for the
		// diverged review.
		line := lineWithID(preOut, id)
		if !hasField(line, "draft") {
			t.Errorf("expected draft state on %s before push; got line: %q", id, line)
		}
	}

	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}

	postOut := mustGS(t, clone, "stack")
	for _, id := range []string{"R1", "R2", "R3"} {
		line := lineWithID(postOut, id)
		if hasField(line, "draft") || !hasField(line, "review") {
			t.Errorf("expected review state on %s after push; got line: %q", id, line)
		}
	}
}

// TestStackReflectsLGTMAndThreadCounts pins the signals end to end: an LGTM
// makes a review read approved with its LGTM count, an open thread makes one read
// draft with its thread count, and an untouched review stays review with neither.
// Before #225 the CLI asked two routes that were never served, discarded the
// 404s, and rendered every review as if it had zero of both.
func TestStackReflectsLGTMAndThreadCounts(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, oneLGTMPolicy)
	build3ReviewStack(t, clone)
	mustGS(t, clone, "stack", "ready") // drafts would hide the state

	lgtmAs(t, bobToken, repo, "R1")
	submitComment(t, bobToken, repo, "R2", "needs another look", map[string]any{"kind": "review"})

	out := mustGS(t, clone, "stack")

	r1 := lineWithID(out, "R1")
	if !hasField(r1, "approved") || !strings.Contains(r1, "LGTM 1") {
		t.Errorf("R1 should read approved with its LGTM count; got %q\nfull:\n%s", r1, out)
	}
	r2 := lineWithID(out, "R2")
	if !hasField(r2, "draft") || !strings.Contains(r2, "1 thread") {
		t.Errorf("R2 should read draft with its open thread; got %q\nfull:\n%s", r2, out)
	}
	r3 := lineWithID(out, "R3")
	if !hasField(r3, "review") {
		t.Errorf("R3 has no LGTM and no threads, so it should read review; got %q", r3)
	}
	if strings.Contains(out, "?") {
		t.Errorf("a healthy server should produce no unknown markers:\n%s", out)
	}
	if !strings.Contains(out, "next: gs submit R1") {
		t.Errorf("an approved bottom review should be the next hint; got:\n%s", out)
	}
}

// TestStackJSONReportsCounts pins the machine-readable side: real counts come
// through as numbers rather than the placeholder zeros the old code emitted.
func TestStackJSONReportsCounts(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)
	lgtmAs(t, bobToken, repo, "R1")

	out := mustGS(t, clone, "--json", "stack")
	var got struct {
		Reviews []struct {
			ID          string `json:"id"`
			State       string `json:"state"`
			LGTMCount   *int   `json:"lgtm"`
			OpenThreads *int   `json:"open_threads"`
		} `json:"reviews"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("gs --json stack is not valid JSON (%v):\n%s", err, out)
	}
	if len(got.Warnings) != 0 {
		t.Errorf("healthy server produced warnings: %v", got.Warnings)
	}
	var r1 *int
	for _, r := range got.Reviews {
		if r.ID == "R1" {
			r1 = r.LGTMCount
			if r.State != "approved" {
				t.Errorf("R1 state = %q; want approved", r.State)
			}
			if r.OpenThreads == nil || *r.OpenThreads != 0 {
				t.Errorf("R1 open_threads = %v; want a reported 0", r.OpenThreads)
			}
		}
	}
	if r1 == nil || *r1 != 1 {
		t.Errorf("R1 lgtm = %v; want 1", r1)
	}
}

// TestStackReadyLine drives the ready line from the CLI: a new stack is all
// drafts, gs stack ready R2 marks R1 and R2 ready, gs stack draft R1 makes
// every review a draft again, and --json reports the line.
func TestStackReadyLine(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)
	drafts := func(out string) (ids []string) {
		for _, id := range []string{"R1", "R2", "R3"} {
			if hasField(lineWithID(out, id), "draft") {
				ids = append(ids, id)
			}
		}
		return ids
	}
	if got := drafts(mustGS(t, clone, "stack")); !slices.Equal(got, []string{"R1", "R2", "R3"}) {
		t.Errorf("new stack drafts = %v; want all three", got)
	}
	if out := mustGS(t, clone, "stack", "ready", "R2"); !strings.Contains(out, "R1 to R2 ready; no reviewers notified") {
		t.Errorf("gs stack ready R2 printed %q", out)
	}
	plain := mustGS(t, clone, "--plain", "stack")
	if got := drafts(plain); !slices.Equal(got, []string{"R3"}) {
		t.Errorf("after ready R2, drafts = %v; want R3", got)
	}
	if r3, r2 := strings.Index(plain, "R3"), strings.Index(plain, "R2"); r3 < 0 || r2 < r3 || !strings.Contains(plain[r3:r2], "╌╌╌") {
		t.Errorf("no dashed line between the draft R3 and the ready R2:\n%s", plain)
	}
	var js struct {
		ReadyThrough *string `json:"ready_through"`
		Reviews      []struct {
			ID    string `json:"id"`
			Ready *bool  `json:"ready"`
		} `json:"reviews"`
	}
	if err := json.Unmarshal([]byte(mustGS(t, clone, "--json", "stack")), &js); err != nil {
		t.Fatal(err)
	}
	if js.ReadyThrough == nil || *js.ReadyThrough != "R2" {
		t.Errorf("ready_through = %v; want R2", js.ReadyThrough)
	}
	for _, r := range js.Reviews {
		if r.Ready == nil || *r.Ready != (r.ID != "R3") {
			t.Errorf("%s ready = %v", r.ID, r.Ready)
		}
	}
	if out := mustGS(t, clone, "stack", "draft", "R1"); !strings.Contains(out, "R1 to R2 back to draft") {
		t.Errorf("gs stack draft R1 printed %q", out)
	}
	if got := drafts(mustGS(t, clone, "stack")); len(got) != 3 {
		t.Errorf("after draft R1, drafts = %v; want all three", got)
	}
}

// TestStatusAtReviewTip verifies gs status reports the branch + review HEAD
// is currently parked at.
func TestStatusAtReviewTip(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)
	mustGS(t, clone, "checkout", "R2")

	out := mustGS(t, clone, "status")
	if !strings.Contains(out, "on feat · R2 of 3") {
		t.Errorf("expected 'on feat · R2 of 3'; got:\n%s", out)
	}
}

// TestStatusNoReviews verifies gs status on a fresh branch with no reviews
// shows the (no reviews) hint.
func TestStatusNoReviews(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "fresh")
	commitNewFile(t, clone, "x.txt", "x\n", "x")

	out := mustGS(t, clone, "status")
	if !strings.Contains(out, "on fresh · no reviews") {
		t.Errorf("expected 'on fresh · no reviews'; got:\n%s", out)
	}
}

func TestSwitchAndCheckoutBranchKeepManifestInSync(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	mustGS(t, clone, "switch", "main")
	out := mustGS(t, clone, "status")
	if !strings.Contains(out, "on main · no reviews") {
		t.Fatalf("status after gs switch main =\n%s", out)
	}

	mustGS(t, clone, "checkout", "feat")
	out = mustGS(t, clone, "status")
	if !strings.Contains(out, "on feat · R3 of 3") {
		t.Fatalf("status after gs checkout feat =\n%s", out)
	}

	mustGS(t, clone, "switch", "-c", "feature/slashy")
	out = mustGS(t, clone, "status")
	if !strings.Contains(out, "on feature/slashy · no reviews") {
		t.Fatalf("status after gs switch -c feature/slashy =\n%s", out)
	}

	mustGS(t, clone, "checkout", "test_branch")
	out = mustGS(t, clone, "status")
	if !strings.Contains(out, "on test_branch · no reviews") {
		t.Fatalf("status after gs checkout test_branch =\n%s", out)
	}
	out = mustGS(t, clone)
	if !strings.Contains(out, "On test_branch") || !strings.Contains(out, "no reviews yet") {
		t.Fatalf("default gs after gs checkout test_branch =\n%s", out)
	}
	if strings.Contains(out, "branch_not_found") {
		t.Fatalf("default gs surfaced branch_not_found for local-only branch:\n%s", out)
	}
}

// TestStatusDirtyWorktreeFlagged verifies gs status surfaces unstaged changes
// so the user knows the tree is dirty before pushing.
func TestStatusDirtyWorktreeFlagged(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	// The one-line summary reports the dirty count; the fresh clone may
	// already carry a change, so assert the summary moves when r1.txt is
	// dirtied rather than pinning an exact count.
	pre := mustGS(t, clone, "status")
	writeFile(t, clone, "r1.txt", "dirty\n")
	out := mustGS(t, clone, "status")
	if out == pre || !strings.Contains(out, "changed") {
		t.Errorf("gs status summary didn't flag the dirty worktree; before:\n%safter:\n%s", pre, out)
	}
	// -v expands the git porcelain lines (` M r1.txt` for a modified
	// tracked file).
	out = mustGS(t, clone, "status", "-v")
	if !strings.Contains(out, "M r1.txt") {
		t.Errorf("gs status -v didn't surface dirty r1.txt; output:\n%s", out)
	}
}

// TestCheckoutInvalidStackExprErrors verifies an invalid stack expression
// errors rather than mutating the worktree. A plain missing name now creates a
// branch, so use a ref suffix that cannot be a branch name.
func TestCheckoutInvalidStackExprErrors(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	preHead := revParse(t, clone, "HEAD")
	out, err := runGS(clone, "checkout", "R9999~1")
	if err == nil {
		t.Fatalf("expected error; got success\n%s", out)
	}
	if got := revParse(t, clone, "HEAD"); got != preHead {
		t.Errorf("HEAD moved after failed checkout: %s -> %s", preHead, got)
	}
}

// TestCheckoutDirtyWorktreeBehavior pins what happens when `gs checkout`
// runs with a dirty worktree. Today git's --detach will refuse if the
// checkout would overwrite tracked changes; verify we surface that rather
// than silently nuking the edits.
func TestCheckoutDirtyWorktreeBehavior(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	// Mutate r2.txt — checking out R1 would change r2.txt's content.
	writeFile(t, clone, "r2.txt", "dirty\n")

	out, err := runGS(clone, "checkout", "R1")
	if err == nil {
		// Either git's overwrite check kicked in or it accepted the dirty
		// state; if the latter, the dirty edit must still be present.
		if got, _ := readWorkfile(clone, "r2.txt"); got != "dirty\n" {
			t.Errorf("dirty edit was silently overwritten: %q", got)
		}
		return
	}
	if !strings.Contains(out, "overwritten") && !strings.Contains(out, "uncommitted") {
		t.Logf("checkout refused; error message may want a friendlier hint:\n%s", out)
	}
}

// readWorkfile reads dir/name from the worktree.
func readWorkfile(dir, name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	return string(b), err
}

// lineWithID returns the first line of out that contains the given review id
// (R1, R2, ...). Empty string if no match.
func lineWithID(out, id string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, id) {
			return l
		}
	}
	return ""
}

// hasField reports whether any whitespace-separated field of line equals
// want. Used to assert on a stack row's state column without depending on
// the width-aware table's exact spacing.
func hasField(line, want string) bool {
	return slices.Contains(strings.Fields(line), want)
}
