package githubapp

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// waitRetryTickets waits for every ticket returned by RetryFailing and
// returns the last error observed (nil when all pushes succeeded).
func waitRetryTickets(t *testing.T, tickets []*PushTicket) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var lastErr error
	for _, tk := range tickets {
		out, done := tk.Wait(ctx)
		if !done {
			t.Fatal("retry push did not complete in time")
		}
		if out.Err != nil {
			lastErr = out.Err
		}
	}
	return lastErr
}

// mirrorRefRow returns the per-ref status row for ref; found reports whether
// a row exists.
func mirrorRefRow(t *testing.T, m *Mirror, ref string) (sha, errMsg string, found bool) {
	t.Helper()
	rows, err := m.Repos.ListGitHubMirrorRefStatus(context.Background(), "dev", "repo")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Ref == ref {
			return r.SHA, r.Error, true
		}
	}
	return "", "", false
}

// hideTarget makes the mirror unreachable (simulating a transient failure)
// and returns a restore func.
func hideTarget(t *testing.T, target string) func() {
	t.Helper()
	hidden := target + ".hidden"
	if err := os.Rename(target, hidden); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Rename(hidden, target); err != nil {
			t.Fatal(err)
		}
	}
}

// The incident shape from #248: the first push of a brand-new branch fails
// transiently, leaving a failing per-ref row that nothing retries. RetryFailing
// must re-push the branch and clear the row once the transient passes.
func TestRetryFailingRepushesNewBranchAfterTransientFailure(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)

	local := commitChildOn(t, source, base, "new branch")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", local)

	restore := hideTarget(t, target)
	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: ZeroSHA, New: local, Ref: "refs/heads/feature"}); err == nil {
		t.Fatal("push against a missing mirror succeeded; want transient failure")
	}
	restore()

	tickets, err := m.RetryFailing(context.Background(), rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := waitRetryTickets(t, tickets); err != nil {
		t.Fatalf("retry push failed: %v", err)
	}

	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/feature"))
	if got != local {
		t.Fatalf("mirror feature = %s; want %s", got, local)
	}
	if _, errMsg, found := mirrorRefRow(t, m, "refs/heads/feature"); !found || errMsg != "" {
		t.Fatalf("per-ref row after retry = (found=%v, err=%q); want a clean row", found, errMsg)
	}
}

// A retry of a previously-mirrored branch pushes the CURRENT local tip (the
// branch may have moved since the failure) and succeeds against a mirror that
// is merely behind.
func TestRetryFailingRepushesCurrentTipOfKnownBranch(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)

	v1 := commitChildOn(t, source, base, "v1")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", v1)
	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: ZeroSHA, New: v1, Ref: "refs/heads/feature"}); err != nil {
		t.Fatalf("initial mirror push failed: %v", err)
	}

	v2 := commitChildOn(t, source, v1, "v2")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", v2)
	restore := hideTarget(t, target)
	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: v1, New: v2, Ref: "refs/heads/feature"}); err == nil {
		t.Fatal("push against a missing mirror succeeded; want transient failure")
	}
	restore()

	// The branch moved again while the row was failing.
	v3 := commitChildOn(t, source, v2, "v3")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", v3)

	tickets, err := m.RetryFailing(context.Background(), rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := waitRetryTickets(t, tickets); err != nil {
		t.Fatalf("retry push failed: %v", err)
	}
	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/feature"))
	if got != v3 {
		t.Fatalf("mirror feature = %s; want the current tip %s", got, v3)
	}
}

// RetryFailing must reuse the normal lease logic, not RetryAll's unconditional
// force: a mirror branch that advanced out-of-band while the row was failing
// keeps its history and the row keeps reporting the failure.
func TestRetryFailingRefusesOutOfBandAdvance(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)

	v1 := commitChildOn(t, source, base, "v1")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", v1)
	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: ZeroSHA, New: v1, Ref: "refs/heads/feature"}); err != nil {
		t.Fatalf("initial mirror push failed: %v", err)
	}

	v2 := commitChildOn(t, source, v1, "v2")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", v2)
	restore := hideTarget(t, target)
	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: v1, New: v2, Ref: "refs/heads/feature"}); err == nil {
		t.Fatal("push against a missing mirror succeeded; want transient failure")
	}
	restore()

	// GitHub advanced the branch out-of-band with a commit GitStack has
	// never seen.
	oob := commitChildOn(t, target, v1, "out of band")
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/feature", oob)

	tickets, err := m.RetryFailing(context.Background(), rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := waitRetryTickets(t, tickets); err == nil {
		t.Fatal("retry clobbered an out-of-band advance; want lease refusal")
	}
	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/feature"))
	if got != oob {
		t.Fatalf("mirror feature = %s; want the out-of-band tip %s untouched", got, oob)
	}
	if _, errMsg, found := mirrorRefRow(t, m, "refs/heads/feature"); !found || errMsg == "" {
		t.Fatalf("per-ref row after refused retry = (found=%v, err=%q); want it still failing", found, errMsg)
	}
}

// A failed deletion whose branch the mirror already lacks converges: git
// refuses to delete a missing remote ref, which pushOne treats as success, so
// the retry clears the row instead of failing forever.
func TestRetryFailingConvergesFailedDeletion(t *testing.T) {
	m, rec, _, target, _ := leaseRepo(t)

	// The local branch and the mirror ref are both gone; only the failing
	// deletion row remains.
	when := time.Now().UTC().Format(time.RFC3339)
	if err := m.Repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/heads/feature", ZeroSHA, when, "transient"); err != nil {
		t.Fatal(err)
	}

	tickets, err := m.RetryFailing(context.Background(), rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := waitRetryTickets(t, tickets); err != nil {
		t.Fatalf("deletion retry failed: %v", err)
	}
	if out := gitCapture(t, target, "for-each-ref", "refs/heads/feature"); strings.TrimSpace(out) != "" {
		t.Fatalf("mirror still has feature after deletion retry: %q", out)
	}
	if _, _, found := mirrorRefRow(t, m, "refs/heads/feature"); found {
		t.Fatal("per-ref row survived a converged deletion retry")
	}
}

// A failing row whose branch has since been deleted locally retries as a
// deletion (mirroring RetryAll's phantom-row sweep), so the row cannot outlive
// the branch.
func TestRetryFailingDeletesRefGoneLocally(t *testing.T) {
	m, rec, _, target, base := leaseRepo(t)

	v1 := commitChildOn(t, target, base, "v1")
	// A failing update row for a branch that no longer exists locally, while
	// the mirror still holds the branch.
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/feature", v1)
	when := time.Now().UTC().Format(time.RFC3339)
	if err := m.Repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/heads/feature", v1, when, "transient"); err != nil {
		t.Fatal(err)
	}

	tickets, err := m.RetryFailing(context.Background(), rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := waitRetryTickets(t, tickets); err != nil {
		t.Fatalf("deletion retry failed: %v", err)
	}
	if out := gitCapture(t, target, "for-each-ref", "refs/heads/feature"); strings.TrimSpace(out) != "" {
		t.Fatalf("mirror still has feature after deletion retry: %q", out)
	}
	if _, _, found := mirrorRefRow(t, m, "refs/heads/feature"); found {
		t.Fatal("per-ref row survived a deletion retry")
	}
}

// A ref that already has a pending queue entry is skipped: RetryFailing
// builds its updates from a tip snapshot taken outside the queue lock, so
// coalescing into a live entry could adopt a stale target. The pending push
// records a fresh outcome for the ref anyway, making the retry redundant.
func TestRetryFailingSkipsRefWithPendingPush(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	gp := &gatedProvider{localProvider: testProvider(m).(*localProvider), gate: make(chan struct{})}
	setTestProvider(m, gp)

	// The failing row points at an old tip; the branch has moved on and a
	// live push of the new tip is already queued.
	a := commitChildOn(t, source, base, "a")
	b := commitChildOn(t, source, a, "b")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", b)
	// The mirror already holds a (the failed push was of a later tip).
	mustGit(t, "", "--git-dir", source, "push", target, a+":refs/heads/feature")
	when := time.Now().UTC().Format(time.RFC3339)
	if err := m.Repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/heads/feature", a, when, "transient"); err != nil {
		t.Fatal(err)
	}

	// Wedge the queue on an unrelated ref so the live update stays pending.
	blocker := m.EnqueueRepo(context.Background(), rec,
		[]RefUpdate{{Old: base, New: base, Ref: "refs/heads/main"}})
	live := m.EnqueueRepo(context.Background(), rec,
		[]RefUpdate{{Old: a, New: b, Ref: "refs/heads/feature"}})

	tickets, err := m.RetryFailing(context.Background(), rec)
	if err != nil {
		t.Fatal(err)
	}
	if len(tickets) != 0 {
		t.Fatalf("RetryFailing enqueued %d retries for a ref with a pending push; want 0", len(tickets))
	}

	close(gp.gate)
	if out := waitTicket(t, blocker[0]); out.Err != nil {
		t.Fatalf("blocker push failed: %v", out.Err)
	}
	if out := waitTicket(t, live[0]); out.Err != nil {
		t.Fatalf("live push failed: %v", out.Err)
	}
	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/feature"))
	if got != b {
		t.Fatalf("mirror feature = %s; want the live tip %s", got, b)
	}
}

// A retry deletion that a live branch re-creation coalesces into must keep
// lease semantics: the merged push goes out expect-absent, so an out-of-band
// mirror branch is refused, not clobbered by an inherited unconditional force.
func TestRetryFailingDeletionCoalescedWithCreationKeepsLease(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	gp := &gatedProvider{localProvider: testProvider(m).(*localProvider), gate: make(chan struct{})}
	setTestProvider(m, gp)

	// The mirror holds an out-of-band branch GitStack has never seen; locally
	// only a failing deletion row remains.
	oob := commitChildOn(t, target, base, "out of band")
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/feature", oob)
	when := time.Now().UTC().Format(time.RFC3339)
	if err := m.Repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/heads/feature", ZeroSHA, when, "transient"); err != nil {
		t.Fatal(err)
	}

	// Wedge the queue, let RetryFailing queue the deletion retry, then
	// re-create the branch locally so its creation push coalesces in.
	blocker := m.EnqueueRepo(context.Background(), rec,
		[]RefUpdate{{Old: base, New: base, Ref: "refs/heads/main"}})
	tickets, err := m.RetryFailing(context.Background(), rec)
	if err != nil {
		t.Fatal(err)
	}
	if len(tickets) != 1 {
		t.Fatalf("RetryFailing enqueued %d retries; want 1 deletion", len(tickets))
	}
	tip := commitChildOn(t, source, base, "recreated")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", tip)
	live := m.EnqueueRepo(context.Background(), rec,
		[]RefUpdate{{Old: ZeroSHA, New: tip, Ref: "refs/heads/feature"}})

	close(gp.gate)
	if out := waitTicket(t, blocker[0]); out.Err != nil {
		t.Fatalf("blocker push failed: %v", out.Err)
	}
	if out := waitTicket(t, live[0]); out.Err == nil {
		t.Fatal("coalesced creation clobbered the out-of-band branch; want lease refusal")
	}
	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/feature"))
	if got != oob {
		t.Fatalf("mirror feature = %s; want the out-of-band tip %s untouched", got, oob)
	}
}

// Healthy rows are left alone: nothing to retry means no tickets and no
// pushes.
func TestRetryFailingNoopOnHealthyRefs(t *testing.T) {
	m, rec, source, _, base := leaseRepo(t)

	v1 := commitChildOn(t, source, base, "v1")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", v1)
	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: ZeroSHA, New: v1, Ref: "refs/heads/feature"}); err != nil {
		t.Fatalf("initial mirror push failed: %v", err)
	}

	tickets, err := m.RetryFailing(context.Background(), rec)
	if err != nil {
		t.Fatal(err)
	}
	if len(tickets) != 0 {
		t.Fatalf("RetryFailing enqueued %d pushes on a healthy mirror; want 0", len(tickets))
	}
}
