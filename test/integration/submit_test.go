//go:build integration

package integration_test

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func buildSingleReviewBranchAs(t *testing.T, user, branch, title string) (string, string) {
	t.Helper()
	// Both callers test the LGTM gate, so main pins lgtms(1).
	repo, clone := newRepoAndCloneWith(t, oneLGTMPolicy)
	setRemoteForUser(t, clone, repo, user)
	configureGitUser(t, clone, user)
	mustGitIn(t, clone, "checkout", "-q", "-b", branch)
	commitNewFileAs(t, user, clone, "a.txt", "a\n", "A")
	commitNewFileAs(t, user, clone, "b.txt", "b\n", "B")
	mustGSAs(t, user, clone, "push")
	reviewCreateAs(t, user, clone, "HEAD~2..HEAD", title)
	mustGSAs(t, user, clone, "push")
	return repo, clone
}

func configureGitUser(t *testing.T, clone, user string) {
	t.Helper()
	mustGitIn(t, clone, "config", "user.email", user+"@gitstack.test")
	mustGitIn(t, clone, "config", "user.name", user)
}

func setRemoteForUser(t *testing.T, clone, repo, user string) {
	t.Helper()
	mustGitIn(t, clone, "config", "--local", "credential.helper", "")
	u, err := url.Parse(serverURL + "/" + repo + ".git")
	if err != nil {
		t.Fatalf("parse clone URL: %v", err)
	}
	u.User = url.UserPassword("gs", tokenFor(t, user))
	mustGitIn(t, clone, "remote", "set-url", "origin", u.String())
}

func commitNewFileAs(t *testing.T, user, dir, name, content, msg string) {
	t.Helper()
	writeFile(t, dir, name, content)
	mustGitIn(t, dir, "add", name)
	mustGSAs(t, user, dir, "commit", "-m", msg)
}

func reviewCreateAs(t *testing.T, user, dir, rangeSpec, title string) {
	t.Helper()
	out := mustGSAs(t, user, dir, "review", "create", rangeSpec, "-t", title)
	if !strings.Contains(out, "created R") {
		t.Fatalf("review create: missing 'created Rn' in output: %s", out)
	}
}

// TestSubmitMergeKinds lands a two-commit review with each strategy flag
// (and none) and checks the server records the kind it landed with: squash,
// rebase, and squash as the default.
func TestSubmitMergeKinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		flags []string
		want  string
	}{
		{"squash", []string{"--squash"}, "squash"},
		{"rebase", []string{"--rebase"}, "rebase"},
		{"default", nil, "squash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, clone := buildSingleReviewBranch(t, "feat-"+tc.name, tc.name+"-target")
			lgtmAs(t, bobToken, repo, "R1")

			out, err := runGS(clone, append([]string{"submit", "R1"}, tc.flags...)...)
			if err != nil {
				t.Fatalf("submit: %v\n%s", err, out)
			}
			if !strings.Contains(out, "submitted R1") {
				t.Errorf("expected 'submitted R1'; got:\n%s", out)
			}
			if got := landedMergeKind(t, repo, "R1"); got != tc.want {
				t.Errorf("landed_merge_kind = %q; want %s", got, tc.want)
			}
		})
	}
}

// TestSubmitMergeRefused asks for a merge land from gs and, as an older gs
// would, from the API: both are refused with the linear-history message,
// nothing lands, and the review then lands with a kind that is left.
func TestSubmitMergeRefused(t *testing.T) {
	t.Parallel()
	repo, clone := buildSingleReviewBranch(t, "feat-merge-refused", "merge refused")
	lgtmAs(t, bobToken, repo, "R1")

	out, err := runGS(clone, "submit", "R1", "--merge")
	if err == nil {
		t.Fatalf("gs submit --merge succeeded:\n%s", out)
	}
	for _, want := range []string{"linear", "--squash", "--rebase"} {
		if !strings.Contains(out, want) {
			t.Errorf("gs submit --merge output lacks %q:\n%s", want, out)
		}
	}
	status, body := apiCallRaw(t, "POST", aliceToken, repoBase(repo)+"/reviews/R1/land",
		map[string]any{"merge_kind": "merge"})
	if status != 400 || !strings.Contains(body, `"merge_kind_removed"`) {
		t.Fatalf("API merge land: %d %s; want 400 merge_kind_removed", status, body)
	}
	if got := landedMergeKind(t, repo, "R1"); got != "" {
		t.Fatalf("R1 landed (%s) despite the refusals", got)
	}
	mustGS(t, clone, "submit", "R1", "--squash")
	if got := landedMergeKind(t, repo, "R1"); got != "squash" {
		t.Errorf("landed_merge_kind = %q; want squash", got)
	}
}

// TestSubmitRebaseAfterBaseMoved lands a rebase review after another stack
// moved main past its base: the server replays its commits on top of the
// new main at land time, with no gs sync first, and history stays linear.
func TestSubmitRebaseAfterBaseMoved(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-rebase")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD", "rebase target")
	mustGS(t, clone, "push")

	mustGitIn(t, clone, "checkout", "-q", "main")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-other")
	commitNewFile(t, clone, "other.txt", "o\n", "other")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "moves main")
	mustGS(t, clone, "push")
	lgtmAs(t, bobToken, repo, "R2")
	mustGS(t, clone, "submit", "R2")
	mustGitIn(t, clone, "fetch", "-q", "origin")
	moved := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "origin/main"))

	mustGitIn(t, clone, "checkout", "-q", "feat-rebase")
	lgtmAs(t, bobToken, repo, "R1")
	if out, err := runGS(clone, "submit", "R1", "--rebase"); err != nil {
		t.Fatalf("rebase submit behind the base: %v\n%s", err, out)
	}
	if got := landedMergeKind(t, repo, "R1"); got != "rebase" {
		t.Fatalf("landed_merge_kind = %q; want rebase", got)
	}
	mustGitIn(t, clone, "fetch", "-q", "origin")
	lines := strings.Split(strings.TrimSpace(mustGitIn(t, clone, "rev-list", "--parents", "--reverse", moved+"..origin/main")), "\n")
	if len(lines) != 2 {
		t.Fatalf("landed %d commits on top of the moved main; want R1's 2:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for i, l := range lines {
		if f := strings.Fields(l); len(f) != 2 {
			t.Errorf("landed commit %d has %d parents; want 1", i, len(f)-1)
		}
	}
	if p := strings.Fields(lines[0])[1]; p != moved {
		t.Errorf("first landed commit's parent %s; want the moved main %s", p, moved)
	}
	for _, f := range []string{"a.txt", "b.txt", "other.txt"} {
		mustGitIn(t, clone, "cat-file", "-e", "origin/main:"+f)
	}
}

// TestSubmitBehindBaseConflictNamesFiles lands a change to a file, then
// submits another review that edits the same line from the old main: the
// squash replay conflicts and flags the review needs_rebase, so the rebase
// land after it is refused on the flag, and gs names the file and the fix
// both times.
func TestSubmitBehindBaseConflictNamesFiles(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-conflict")
	commitNewFile(t, clone, "shared.txt", "from feat\n", "feat edits shared")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "conflicts later")
	mustGS(t, clone, "push")

	mustGitIn(t, clone, "checkout", "-q", "main")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-first")
	commitNewFile(t, clone, "shared.txt", "from main\n", "main edits shared")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "lands first")
	mustGS(t, clone, "push")
	lgtmAs(t, bobToken, repo, "R2")
	mustGS(t, clone, "submit", "R2")

	mustGitIn(t, clone, "checkout", "-q", "feat-conflict")
	lgtmAs(t, bobToken, repo, "R1")
	for _, try := range []struct{ kind, code string }{{"--squash", "(behind_base)"}, {"--rebase", "(needs_rebase)"}} {
		kind := try.kind
		out, err := runGS(clone, "submit", "R1", kind)
		if err == nil {
			t.Fatalf("submit %s landed a conflicting review:\n%s", kind, out)
		}
		for _, want := range []string{try.code, "conflicting files: shared.txt", "next: gs sync"} {
			if !strings.Contains(out, want) {
				t.Errorf("submit %s output lacks %q:\n%s", kind, want, out)
			}
		}
	}
	if got := landedMergeKind(t, repo, "R1"); got != "" {
		t.Fatalf("R1 landed (%s) despite the conflict", got)
	}
}

// TestSyncOnMainFastForwardsAfterLand reproduces the post-land flow where the
// author checks out main manually instead of running gs cleanup: gs sync on
// main must fast-forward local main to the landed tip.
func TestSyncOnMainFastForwardsAfterLand(t *testing.T) {
	t.Parallel()
	repo, clone := buildSingleReviewBranch(t, "feat-sync-main", "sync-main-target")
	lgtmAs(t, bobToken, repo, "R1")
	if out, err := runGS(clone, "submit", "R1"); err != nil {
		t.Fatalf("submit: %v\n%s", err, out)
	}

	mustGitIn(t, clone, "checkout", "-q", "main")
	out := mustGS(t, clone, "sync")
	if !strings.Contains(out, "fast-forwarded main to origin/main") {
		t.Fatalf("want fast-forward message; got:\n%s", out)
	}
	local := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "refs/heads/main"))
	remote := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "refs/remotes/origin/main"))
	if local != remote {
		t.Fatalf("local main %s != origin/main %s after sync", local, remote)
	}

	// Re-running is a no-op.
	if out := mustGS(t, clone, "sync"); !strings.Contains(out, "main is up to date with origin/main") {
		t.Fatalf("want up-to-date on second sync; got:\n%s", out)
	}
}

func TestCleanupDeletesRemoteBranchAfterSubmit(t *testing.T) {
	t.Parallel()
	branch := "feat-cleanup"
	repo, clone := buildSingleReviewBranch(t, branch, "cleanup-target")
	ns, name, ok := strings.Cut(repo, "/")
	if !ok {
		t.Fatalf("repo %q missing namespace", repo)
	}
	bare := serverBare(t, suiteServer(), ns, name)
	if !refExists(bare, "refs/heads/"+branch) {
		t.Fatalf("remote branch %s missing before cleanup", branch)
	}

	lgtmAs(t, bobToken, repo, "R1")
	if out, err := runGS(clone, "submit", "R1", "--squash"); err != nil {
		t.Fatalf("submit: %v\n%s", err, out)
	}

	out := mustGS(t, clone, "cleanup")
	for _, want := range []string{
		"deleted remote branch origin/" + branch,
		"deleted local branch " + branch,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("cleanup output missing %q:\n%s", want, out)
		}
	}
	if got := strings.TrimSpace(mustGitIn(t, clone, "branch", "--show-current")); got != "main" {
		t.Fatalf("current branch = %q; want main", got)
	}
	syncBare(t, bare)
	if refExists(bare, "refs/heads/"+branch) {
		t.Fatalf("remote branch %s still exists after cleanup", branch)
	}
}

// TestSubmitWithoutLGTMLandsByDefault: with no landing policy file a writer
// lands their own review with no LGTM.
func TestSubmitWithoutLGTMLandsByDefault(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	setRemoteForUser(t, clone, repo, "bob")
	configureGitUser(t, clone, "bob")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-default")
	commitNewFileAs(t, "bob", clone, "a.txt", "a\n", "A")
	mustGSAs(t, "bob", clone, "push")
	reviewCreateAs(t, "bob", clone, "HEAD~1..HEAD", "default policy")
	mustGSAs(t, "bob", clone, "push")
	if out, err := runGSAs(t, "bob", clone, "submit", "R1", "--squash"); err != nil {
		t.Fatalf("submit without an LGTM under the default policy: %v\n%s", err, out)
	}
	if got := reviewStatus(t, repo, "R1"); got != "landed" {
		t.Fatalf("R1 status = %q; want landed", got)
	}
}

// TestSubmitWithoutLGTMFails verifies the no_lgtm error path.
func TestSubmitWithoutLGTMFails(t *testing.T) {
	t.Parallel()
	_, clone := buildSingleReviewBranchAs(t, "bob", "feat-nolgtm", "no-lgtm")
	out := mustSubmitFailAs(t, "bob", clone, "R1", "--squash")
	if !strings.Contains(out, "no_lgtm") {
		t.Errorf("expected no_lgtm error; got:\n%s", out)
	}
}

// TestSubmitTopWithoutBottomLandedFails verifies the atomic-land semantics:
// submitting the TOP of a stack lands the whole stack up to and including it.
// With only the TOP LGTM'd, the BOTTOM lacks an LGTM, so the atomic land
// fails no_lgtm (naming the bottom) and NOTHING lands.
func TestSubmitTopWithoutBottomLandedFails(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, oneLGTMPolicy)
	setRemoteForUser(t, clone, repo, "bob")
	configureGitUser(t, clone, "bob")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-stack")
	commitNewFileAs(t, "bob", clone, "bot.txt", "b\n", "stack bottom")
	commitNewFileAs(t, "bob", clone, "top.txt", "t\n", "stack top")
	mustGSAs(t, "bob", clone, "push")
	reviewCreateAs(t, "bob", clone, "HEAD~2..HEAD~1", "bottom")
	reviewCreateAs(t, "bob", clone, "HEAD~1..HEAD", "top")
	mustGSAs(t, "bob", clone, "push")

	m := loadManifest(t, clone)
	bottomID := m.Reviews[0].ReviewID
	topID := m.Reviews[len(m.Reviews)-1].ReviewID
	lgtmAs(t, carolToken, repo, topID) // LGTM only the top

	out := mustSubmitFailAs(t, "bob", clone, topID, "--squash")
	if !strings.Contains(out, "no_lgtm") {
		t.Errorf("expected no_lgtm; got:\n%s", out)
	}
	// Atomic: nothing landed when a lower review lacks an LGTM.
	if got := reviewStatus(t, repo, bottomID); got != "open" {
		t.Errorf("%s status = %q; want open", bottomID, got)
	}
	if got := reviewStatus(t, repo, topID); got != "open" {
		t.Errorf("%s status = %q; want open", topID, got)
	}
}

// TestSubmitBottomOfDeepStackRestacksUpperReviews verifies the atomic-land +
// server-side-restack model end-to-end (Phase B). Landing the bottom review of
// a 4-deep stack:
//   - flips only R1 to "landed"; R2..R4 stay "open"
//   - rebases R2..R4 server-side onto the new main → NEW tips, DECREMENTED
//     positions (R2→1, R3→2, R4→3)
//   - `gs submit` AUTO-RECONCILES the local checkout: it pulls the
//     rebased state, resets the local branch to the new top tip, and records
//     pending-force — no manual `gs sync` needed
//   - lets the user keep stacking on the new base — the next commit + a PLAIN
//     `gs push` (no --force) still works cleanly because the recorded
//     pending-force makes gs push use --force-with-lease transparently.
func TestSubmitBottomOfDeepStackRestacksUpperReviews(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-deep")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	commitNewFile(t, clone, "c.txt", "c\n", "C")
	commitNewFile(t, clone, "d.txt", "d\n", "D")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~4..HEAD~3", "R1")
	reviewCreate(t, clone, "HEAD~3..HEAD~2", "R2")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "R3")
	reviewCreate(t, clone, "HEAD~1..HEAD", "R4")
	mustGS(t, clone, "push")

	preR2Tip := reviewTip(t, clone, "R2")
	preR3Tip := reviewTip(t, clone, "R3")
	preR4Tip := reviewTip(t, clone, "R4")

	lgtmAs(t, bobToken, repo, "R1")
	if out, err := runGS(clone, "submit", "R1", "--squash"); err != nil {
		t.Fatalf("submit R1: %v\n%s", err, out)
	}

	if got := reviewStatus(t, repo, "R1"); got != "landed" {
		t.Errorf("R1 status = %q; want landed", got)
	}
	for _, id := range []string{"R2", "R3", "R4"} {
		if got := reviewStatus(t, repo, id); got != "open" {
			t.Errorf("%s status = %q; want open", id, got)
		}
	}

	// Positions decrement server-side after the bottom lands.
	for id, want := range map[string]int{"R2": 1, "R3": 2, "R4": 3} {
		if got := reviewPosition(t, repo, id); got != want {
			t.Errorf("%s position_in_stack = %d; want %d", id, got, want)
		}
	}

	// `gs submit` auto-syncs: the local manifest + branch are ALREADY
	// reconciled here, with NO explicit `gs sync`. A redundant sync now should
	// be a no-op ("already in sync").
	if out := mustGS(t, clone, "sync"); !strings.Contains(out, "already in sync") {
		t.Errorf("expected redundant sync to be a no-op; got:\n%s", out)
	}

	m := loadManifest(t, clone)
	have := map[string]string{}
	for _, r := range m.Reviews {
		have[r.ReviewID] = r.TipSHA
	}
	for _, id := range []string{"R2", "R3", "R4"} {
		if _, ok := have[id]; !ok {
			t.Errorf("manifest missing %s after sync (reviews=%s)", id, manifestJSON(m))
		}
	}
	// Restacked → tips changed vs pre-submit.
	if have["R2"] == preR2Tip {
		t.Errorf("R2 tip unchanged after restack: %s", have["R2"])
	}
	if have["R3"] == preR3Tip {
		t.Errorf("R3 tip unchanged after restack: %s", have["R3"])
	}
	if have["R4"] == preR4Tip {
		t.Errorf("R4 tip unchanged after restack: %s", have["R4"])
	}

	// The local branch ref now points at the synced top-of-stack tip.
	if got := revParse(t, clone, "refs/heads/feat-deep"); got != m.BranchTip {
		t.Errorf("branch ref %s != synced BranchTip %s", got, m.BranchTip)
	}
	if m.BranchTip != have["R4"] {
		t.Errorf("BranchTip %s != R4 tip %s after sync", m.BranchTip, have["R4"])
	}

	// The stack is healthy on the new base — keep stacking. The branch history
	// was rewritten server-side by the restack, but the auto-sync recorded
	// pending-force, so a PLAIN `gs push` (no --force) succeeds: gs push reads
	// pending-force and uses --force-with-lease transparently.
	commitNewFile(t, clone, "e.txt", "e\n", "E")
	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("post-submit push: %v\n%s", err, out)
	}
	if !strings.Contains(out, "R4 patchset") {
		t.Errorf("expected R4 patchset update on the next push; got:\n%s", out)
	}
}

// TestSubmitStackAllOrNothingOnMissingLGTM verifies the atomic semantics for
// submit --stack: if ANY review in the stack lacks an LGTM, the whole land
// fails no_lgtm (naming the unapproved review) and NOTHING lands — no partial
// land, no "stopped at".
func TestSubmitStackAllOrNothingOnMissingLGTM(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, oneLGTMPolicy)
	setRemoteForUser(t, clone, repo, "bob")
	configureGitUser(t, clone, "bob")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-partial")
	commitNewFileAs(t, "bob", clone, "x.txt", "x\n", "X")
	commitNewFileAs(t, "bob", clone, "y.txt", "y\n", "Y")
	mustGSAs(t, "bob", clone, "push")
	reviewCreateAs(t, "bob", clone, "HEAD~2..HEAD~1", "bottom")
	reviewCreateAs(t, "bob", clone, "HEAD~1..HEAD", "top")
	mustGSAs(t, "bob", clone, "push")

	m := loadManifest(t, clone)
	if len(m.Reviews) != 2 {
		t.Fatalf("expected 2 reviews; got %d", len(m.Reviews))
	}
	bottomID := m.Reviews[0].ReviewID
	topID := m.Reviews[1].ReviewID
	lgtmAs(t, carolToken, repo, bottomID) // LGTM bottom only

	out, err := runGSAs(t, "bob", clone, "submit", "--stack", "--squash")
	if err == nil {
		t.Fatalf("expected submit --stack to fail (top lacks LGTM); got success\n%s", out)
	}
	if !strings.Contains(out, "no_lgtm") {
		t.Errorf("expected 'no_lgtm'; got:\n%s", out)
	}
	if !strings.Contains(out, topID) {
		t.Errorf("expected error to name the unapproved review %s; got:\n%s", topID, out)
	}

	// All-or-nothing: nothing landed, both reviews still open.
	if got := reviewStatus(t, repo, bottomID); got != "open" {
		t.Errorf("%s status = %q; want open (nothing should land)", bottomID, got)
	}
	if got := reviewStatus(t, repo, topID); got != "open" {
		t.Errorf("%s status = %q; want open", topID, got)
	}
}

// TestSubmitAbandonedFails verifies that an abandoned review can't be
// submitted.
func TestSubmitAbandonedFails(t *testing.T) {
	t.Parallel()
	repo, clone := buildSingleReviewBranch(t, "feat-aband", "aband-target")
	lgtmAs(t, bobToken, repo, "R1")
	mustGS(t, clone, "review", "abandon", "R1", "--reason", "scrap")

	out := mustSubmitFail(t, clone, "R1", "--squash")
	if !strings.Contains(out, "not_open") {
		t.Errorf("expected not_open on submit of abandoned review; got:\n%s", out)
	}
}

// TestSubmitFinalReviewReconcilesBranchToMain verifies the terminal-land
// reconciliation: after the FINAL review on a branch lands, the local branch
// ref is reset to the base tip (the squash rewrote its SHAs, so without the
// reset generic ancestry tools like `git branch --merged` call the branch
// unmerged forever).
func TestSubmitFinalReviewReconcilesBranchToMain(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-reconcile")
	commitNewFile(t, clone, "r.txt", "r\n", "R")
	reviewCreate(t, clone, "HEAD~1..HEAD", "only review")
	lgtmAs(t, bobToken, repo, "R1")

	out := mustGS(t, clone, "submit", "--squash")
	if !strings.Contains(out, "reconciled feat-reconcile to origin/main") {
		t.Errorf("expected reconcile message; got:\n%s", out)
	}
	mainTip := revParse(t, clone, "refs/remotes/origin/main")
	if got := revParse(t, clone, "refs/heads/feat-reconcile"); got != mainTip {
		t.Errorf("branch tip = %s; want origin/main tip %s", got, mainTip)
	}
	// The point of the reconcile: git's own ancestry check now agrees.
	merged := mustGitIn(t, clone, "branch", "--merged", "origin/main")
	if !strings.Contains(merged, "feat-reconcile") {
		t.Errorf("git branch --merged should list feat-reconcile; got:\n%s", merged)
	}
}

// TestSubmitFinalReviewKeepsUnpushedCommits verifies the safety side of the
// terminal-land reconciliation: commits on top of the landed stack are never
// discarded — the branch stays put and sync says why.
func TestSubmitFinalReviewKeepsUnpushedCommits(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-keep")
	commitNewFile(t, clone, "k.txt", "k\n", "K")
	reviewCreate(t, clone, "HEAD~1..HEAD", "only review")
	lgtmAs(t, bobToken, repo, "R1")
	// Unpushed commit on top, made outside the review (raw git so the
	// manifest doesn't grow): must survive the land.
	writeFile(t, clone, "wip.txt", "wip\n")
	mustGitIn(t, clone, "add", "wip.txt")
	mustGitIn(t, clone, "commit", "-q", "-m", "WIP on top")
	tip := revParse(t, clone, "HEAD")

	out := mustGS(t, clone, "submit", "--squash")
	if !strings.Contains(out, "not reset") {
		t.Errorf("expected a not-reset note; got:\n%s", out)
	}
	if got := revParse(t, clone, "refs/heads/feat-keep"); got != tip {
		t.Errorf("branch tip = %s; want unchanged %s (WIP must not be discarded)", got, tip)
	}
}

// TestSubmitDeepStackLandsBottomUp exercises submit --stack on a 10-deep
// stack to surface any O(n²) iteration, off-by-one ordering, or
// manifest-pruning bugs that only show up past the 3-review fixtures used
// elsewhere. Verifies:
//   - every review lands (status == "landed")
//   - submit output names each review exactly once, in bottom-up order
//   - no review is reported as "stopped at" (every gate passed)
//   - main advanced by exactly N commits (one squash per review)
func TestSubmitDeepStackLandsBottomUp(t *testing.T) {
	t.Parallel()
	const n = 10
	repo, clone := newRepoAndClone(t)
	buildNReviewStack(t, clone, n)

	m := loadManifest(t, clone)
	if len(m.Reviews) != n {
		t.Fatalf("manifest has %d reviews; want %d", len(m.Reviews), n)
	}
	for _, r := range m.Reviews {
		lgtmAs(t, bobToken, repo, r.ReviewID)
	}

	preMainTip := revParse(t, clone, "refs/remotes/origin/main")

	out := mustGS(t, clone, "submit", "--stack", "--squash")
	if strings.Contains(out, "stopped at") {
		t.Errorf("deep stack submit reported a stop:\n%s", out)
	}

	// Each "submitted Rk →" line must appear exactly once and in bottom-up
	// order. The trailing arrow is what disambiguates R1 from R10.
	lastIdx := -1
	for i, r := range m.Reviews {
		marker := "submitted " + r.ReviewID + " →"
		idx := strings.Index(out, marker)
		if idx < 0 {
			t.Errorf("missing %q in submit output:\n%s", marker, out)
			continue
		}
		if strings.Count(out, marker) != 1 {
			t.Errorf("expected one %q line, got %d:\n%s", marker, strings.Count(out, marker), out)
		}
		if idx <= lastIdx {
			t.Errorf("review #%d (%s) submitted out of bottom-up order at byte %d (prev %d)",
				i+1, r.ReviewID, idx, lastIdx)
		}
		lastIdx = idx
		if got := reviewStatus(t, repo, r.ReviewID); got != "landed" {
			t.Errorf("%s status = %q; want landed", r.ReviewID, got)
		}
	}

	// Fetch + count commits added to main: with squash merges, exactly n.
	mustGitIn(t, clone, "fetch", "-q", "origin", "main")
	postMainTip := revParse(t, clone, "refs/remotes/origin/main")
	if postMainTip == preMainTip {
		t.Fatalf("main did not advance after submitting %d reviews", n)
	}
	added := strings.TrimSpace(mustGitIn(t, clone, "rev-list", "--count", preMainTip+".."+postMainTip))
	if added != fmt.Sprintf("%d", n) {
		t.Errorf("main advanced by %s commits; want %d", added, n)
	}
}

// TestSyncAfterMidStackLand exercises the full submit→auto-sync loop across a
// mid-stack land. Build R1,R2,R3; submit R2 (lands R1+R2 atomically, restacks
// R3 to position 1). `gs submit` now AUTO-SYNCS, so the local manifest +
// branch are reconciled to the rebased R3 immediately — no manual `gs sync`.
// Then land R3.
//
// LGTM-across-restack finding: the server's restack creates a NEW patchset for
// R3 WITHOUT writing any lgtm_withdrawn op (the restack path in landstack.go
// does not call resetLGTMs — that only fires on the hooksocket push path).
// hasActiveLGTM is patchset-agnostic, so R3's earlier LGTM carries across the
// restack and `gs submit R3` lands without re-LGTM. The test handles
// both outcomes defensively: if submit R3 ever returns no_lgtm, it re-LGTMs
// and retries.
func TestSyncAfterMidStackLand(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	buildNReviewStack(t, clone, 3)

	m := loadManifest(t, clone)
	if len(m.Reviews) != 3 {
		t.Fatalf("expected 3 reviews; got %d", len(m.Reviews))
	}
	for _, r := range m.Reviews {
		lgtmAs(t, bobToken, repo, r.ReviewID)
	}

	// Land R1+R2 atomically by submitting R2; R3 is restacked to position 1.
	if out, err := runGS(clone, "submit", "R2", "--squash"); err != nil {
		t.Fatalf("submit R2: %v\n%s", err, out)
	}
	if got := reviewStatus(t, repo, "R1"); got != "landed" {
		t.Errorf("R1 status = %q; want landed", got)
	}
	if got := reviewStatus(t, repo, "R2"); got != "landed" {
		t.Errorf("R2 status = %q; want landed", got)
	}
	if got := reviewStatus(t, repo, "R3"); got != "open" {
		t.Errorf("R3 status = %q; want open", got)
	}
	if got := reviewPosition(t, repo, "R3"); got != 1 {
		t.Errorf("R3 position_in_stack = %d; want 1", got)
	}

	// submit auto-synced: IMMEDIATELY (before any explicit `gs sync`) the local
	// branch ref already equals the server's rebased R3 tip and the manifest
	// holds R3 alone. This proves the auto-reconcile fired inside submit.
	autoM := loadManifest(t, clone)
	if len(autoM.Reviews) != 1 || autoM.Reviews[0].ReviewID != "R3" {
		t.Fatalf("after submit auto-sync expected manifest = [R3]; got %s", manifestJSON(autoM))
	}
	if got := revParse(t, clone, "refs/heads/feat"); got != autoM.BranchTip {
		t.Errorf("after submit auto-sync: branch ref %s != BranchTip %s", got, autoM.BranchTip)
	}
	if autoM.BranchTip != autoM.Reviews[0].TipSHA {
		t.Errorf("after submit auto-sync: BranchTip %s != R3 tip %s", autoM.BranchTip, autoM.Reviews[0].TipSHA)
	}

	// A redundant explicit `gs sync` is now a no-op.
	if out := mustGS(t, clone, "sync"); !strings.Contains(out, "already in sync") {
		t.Errorf("expected redundant sync to be a no-op; got:\n%s", out)
	}

	m = loadManifest(t, clone)
	if len(m.Reviews) != 1 {
		t.Fatalf("after sync expected 1 manifest row (R3); got %d (%s)", len(m.Reviews), manifestJSON(m))
	}
	if m.Reviews[0].ReviewID != "R3" {
		t.Errorf("after sync expected R3 to be the only row; got %s", m.Reviews[0].ReviewID)
	}
	if got := revParse(t, clone, "refs/heads/feat"); got != m.BranchTip {
		t.Errorf("branch ref %s != synced BranchTip %s", got, m.BranchTip)
	}
	if m.BranchTip != m.Reviews[0].TipSHA {
		t.Errorf("BranchTip %s != R3 tip %s", m.BranchTip, m.Reviews[0].TipSHA)
	}

	// Land R3. The earlier LGTM should carry across the restack; if not, the
	// server reports no_lgtm and we re-grant before retrying.
	out, err := runGS(clone, "submit", "R3", "--squash")
	if err != nil {
		if !strings.Contains(out, "no_lgtm") {
			t.Fatalf("submit R3: %v\n%s", err, out)
		}
		t.Logf("R3 needed a fresh LGTM after restack: %s", out)
		lgtmAs(t, bobToken, repo, "R3")
		out, err = runGS(clone, "submit", "R3", "--squash")
		if err != nil {
			t.Fatalf("submit R3 after re-LGTM: %v\n%s", err, out)
		}
	}
	if got := reviewStatus(t, repo, "R3"); got != "landed" {
		t.Errorf("R3 status = %q; want landed", got)
	}
}
