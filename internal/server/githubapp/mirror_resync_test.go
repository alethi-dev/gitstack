package githubapp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// runResync plans and carries out a resync, as POST .../mirror/retry does.
func runResync(m *Mirror, rec registry.Repo, force ...string) (ResyncPlan, error) {
	plan, err := m.PlanResync(context.Background(), rec, force)
	if err != nil {
		return plan, err
	}
	return plan, m.RunResync(context.Background(), rec, plan)
}

func mirrorTip(t *testing.T, target, ref string) string {
	t.Helper()
	return strings.TrimSpace(gitCapture(t, target, "for-each-ref", "--format=%(objectname)", ref))
}

func refRow(t *testing.T, m *Mirror, ref string) (registry.MirrorRefStatus, bool) {
	t.Helper()
	rows, err := m.Repos.ListGitHubMirrorRefStatus(context.Background(), "dev", "repo")
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range rows {
		if st.Ref == ref {
			return st, true
		}
	}
	return registry.MirrorRefStatus{}, false
}

// A deploy branch rolled back on GitHub (moved to an earlier commit there,
// outside GitStack) must survive a resync: GitHub's tip is an ancestor of
// GitStack's, which ancestry alone would read as "GitHub is behind", so the
// resync has to go by what gs last knew GitHub had. Naming the branch in
// force pushes it anyway.
func TestResyncSkipsBranchRolledBackOnGitHub(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	shipped := commitChildOn(t, source, base, "shipped")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/production", shipped)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: ZeroSHA, New: shipped, Ref: "refs/heads/production"}); err != nil {
		t.Fatalf("seed push: %v", err)
	}
	// Rollback on GitHub, back to base.
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/production", base)

	plan, err := runResync(m, rec)
	if err != nil {
		t.Fatalf("resync: %v", err)
	}
	if len(plan.Skipped) != 1 || plan.Skipped[0].Branch != "production" ||
		plan.Skipped[0].GitHub != base || plan.Skipped[0].Forge != shipped {
		t.Fatalf("skipped = %+v; want production (github %s, forge %s)", plan.Skipped, base, shipped)
	}
	if got := mirrorTip(t, target, "refs/heads/production"); got != base {
		t.Fatalf("resync moved the rolled-back branch: GitHub production = %s; want %s", got, base)
	}

	plan, err = runResync(m, rec, "production")
	if err != nil {
		t.Fatalf("forced resync: %v", err)
	}
	if len(plan.Skipped) != 0 {
		t.Fatalf("forced resync still skipped %+v", plan.Skipped)
	}
	if got := mirrorTip(t, target, "refs/heads/production"); got != shipped {
		t.Fatalf("forced resync: GitHub production = %s; want %s", got, shipped)
	}
}

// What a resync is for still works: a branch GitHub is behind on (still at
// the tip gs last pushed) and one GitHub never received are pushed, and a
// branch both sides already share gets a status row without a push.
func TestResyncPushesBehindAndMissingBranches(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	tip1 := commitChildOn(t, source, base, "one")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", tip1)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: base, New: tip1, Ref: "refs/heads/main"}); err != nil {
		t.Fatalf("seed push: %v", err)
	}
	// GitStack moves on without a mirror push (the dropped-push case).
	tip2 := commitChildOn(t, source, tip1, "two")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", tip2)
	feat := commitChildOn(t, source, base, "feature")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", feat)
	// A branch both sides share, with no status row.
	shared := commitChildOn(t, source, base, "shared")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/shared", shared)
	mustGit(t, "", "--git-dir", source, "push", target, "refs/heads/shared:refs/heads/shared")

	plan, err := runResync(m, rec)
	if err != nil {
		t.Fatalf("resync: %v", err)
	}
	if len(plan.Skipped) != 0 {
		t.Fatalf("skipped = %+v; want none", plan.Skipped)
	}
	// The base branch first, so a new GitHub repository makes it default.
	if got := strings.Join(plan.Pushing, ","); got != "main,feature" {
		t.Errorf("pushing = %s; want main,feature", got)
	}
	if got := mirrorTip(t, target, "refs/heads/main"); got != tip2 {
		t.Errorf("GitHub main = %s; want %s", got, tip2)
	}
	if got := mirrorTip(t, target, "refs/heads/feature"); got != feat {
		t.Errorf("GitHub feature = %s; want %s", got, feat)
	}
	if st, ok := refRow(t, m, "refs/heads/shared"); !ok || st.SHA != shared || st.Error != "" {
		t.Errorf("shared row = %+v (found %v); want a clean row at %s", st, ok, shared)
	}
}

// A resync that cannot see GitHub must push nothing rather than fall back
// to overwriting blind.
func TestResyncRefusesWhenGitHubUnreadable(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	tip := commitChildOn(t, source, base, "tip")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", tip)
	setTestProvider(m, &flakyProvider{localProvider: testProvider(m).(*localProvider), failures: 1})

	_, err := m.PlanResync(context.Background(), rec, nil)
	if !errors.Is(err, ErrMirrorUnreadable) {
		t.Fatalf("PlanResync err = %v; want ErrMirrorUnreadable", err)
	}
	if got := mirrorTip(t, target, "refs/heads/main"); got != base {
		t.Fatalf("GitHub main moved to %s; want it left at %s", got, base)
	}
}

// The plan's lease is the tip it read from GitHub: if GitHub moves back
// between plan and push (a rollback racing the resync), the push is refused
// even though GitHub's new tip is an ancestor of GitStack's.
func TestResyncLeaseIsStrict(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	tip1 := commitChildOn(t, source, base, "one")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", tip1)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: base, New: tip1, Ref: "refs/heads/main"}); err != nil {
		t.Fatalf("seed push: %v", err)
	}
	tip2 := commitChildOn(t, source, tip1, "two")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", tip2)

	plan, err := m.PlanResync(context.Background(), rec, nil)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if strings.Join(plan.Pushing, ",") != "main" {
		t.Fatalf("pushing = %v; want main", plan.Pushing)
	}
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/main", base)

	if err := m.RunResync(context.Background(), rec, plan); err == nil {
		t.Fatal("RunResync pushed over a branch GitHub moved after the plan")
	}
	if got := mirrorTip(t, target, "refs/heads/main"); got != base {
		t.Fatalf("GitHub main = %s; want the rolled-back %s", got, base)
	}
}

// RecordInSync writes a clean row (and moves the lease base) for a branch
// both sides share, writes nothing when the row already says so, and leaves
// a ref with a push in flight to that push.
func TestRecordInSync(t *testing.T) {
	m, rec, source, _, base := leaseRepo(t)
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	m.Now = func() time.Time { return now }

	m.RecordInSync(context.Background(), rec, map[string]string{"refs/heads/production": base}, m.MarkOutcomes(context.Background(), rec))
	st, ok := refRow(t, m, "refs/heads/production")
	if !ok || st.SHA != base || st.Error != "" {
		t.Fatalf("row = %+v (found %v); want a clean row at %s", st, ok, base)
	}
	q := m.queue(context.Background(), rec)
	q.mu.Lock()
	lease := q.lastPushed["refs/heads/production"]
	q.mu.Unlock()
	if lease != base {
		t.Errorf("lease base = %q; want %s", lease, base)
	}

	// Unchanged: no write (the timestamp stays put).
	now = now.Add(time.Hour)
	m.RecordInSync(context.Background(), rec, map[string]string{"refs/heads/production": base}, m.MarkOutcomes(context.Background(), rec))
	if again, _ := refRow(t, m, "refs/heads/production"); again.At != st.At {
		t.Errorf("unchanged row was rewritten: at %s -> %s", st.At, again.At)
	}

	// A push in flight for the ref owns its outcome.
	gp := &gatedProvider{localProvider: testProvider(m).(*localProvider), gate: make(chan struct{})}
	setTestProvider(m, gp)
	tip := commitChildOn(t, source, base, "pushing")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", tip)
	tickets := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: base, New: tip, Ref: "refs/heads/main"}})
	for deadline := time.Now().Add(5 * time.Second); gp.calls.Load() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("push never started")
		}
		time.Sleep(time.Millisecond)
	}
	m.RecordInSync(context.Background(), rec, map[string]string{"refs/heads/main": base}, m.MarkOutcomes(context.Background(), rec))
	if st, ok := refRow(t, m, "refs/heads/main"); ok && st.SHA == base {
		t.Errorf("RecordInSync wrote over a ref with a push in flight: %+v", st)
	}
	gp.gate <- struct{}{}
	if out := waitTicket(t, tickets[0]); out.Err != nil {
		t.Fatalf("push: %v", out.Err)
	}
	if st, _ := refRow(t, m, "refs/heads/main"); st.SHA != tip {
		t.Errorf("main row = %+v; want the push's own outcome %s", st, tip)
	}
}

// A failed push keeps the last tip confirmed on GitHub in its row, not the
// tip it attempted, and that survives a restart (a fresh queue seeds from
// failing rows too).
func TestFailedPushRowKeepsLastConfirmedTip(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	one := commitChildOn(t, source, base, "one")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", one)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: base, New: one, Ref: "refs/heads/main"}); err != nil {
		t.Fatalf("seed push: %v", err)
	}
	// GitHub moves on its own; the next push is refused.
	oob := commitChildOn(t, target, one, "on github")
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/main", oob)
	two := commitChildOn(t, source, one, "two")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", two)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: one, New: two, Ref: "refs/heads/main"}); err == nil {
		t.Fatal("push over GitHub's own commit succeeded")
	}
	st, _ := refRow(t, m, "refs/heads/main")
	if st.Error == "" || st.SHA != one {
		t.Fatalf("row = %+v; want failing with the last confirmed tip %s", st, one)
	}
	m.ForgetRepo(rec)
	if got := m.KnownTips(context.Background(), rec)["refs/heads/main"]; got != one {
		t.Fatalf("reseeded known tip = %q; want %s", got, one)
	}
}

// The reconcile retry of a failing push is strict too: after GitHub was
// rolled back, it keeps failing instead of pushing over the rollback, and a
// failing deletion with no known tip never deletes a branch GitHub has.
func TestRetryFailingIsStrict(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	one := commitChildOn(t, source, base, "one")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", one)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: base, New: one, Ref: "refs/heads/main"}); err != nil {
		t.Fatalf("seed push: %v", err)
	}
	// Leave a failing row for main, then roll GitHub back.
	when := time.Now().UTC().Format(time.RFC3339)
	if err := m.Repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/heads/main", one, when, "remote: Repository not found."); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/main", base)
	two := commitChildOn(t, source, one, "two")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", two)
	// A failing row for a branch gone locally, unknown to the queue, that
	// GitHub has.
	mustGit(t, "", "--git-dir", source, "push", target, base+":refs/heads/stray")
	if err := m.Repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/heads/stray", "", when, "push failed"); err != nil {
		t.Fatal(err)
	}

	tickets, err := m.RetryFailing(context.Background(), rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, tk := range tickets {
		waitTicket(t, tk)
	}
	if got := mirrorTip(t, target, "refs/heads/main"); got != base {
		t.Errorf("retry pushed over the rollback: GitHub main = %s; want %s", got, base)
	}
	if got := mirrorTip(t, target, "refs/heads/stray"); got != base {
		t.Errorf("retry deleted a branch GitHub has with no known tip (now %q)", got)
	}
}

// A resync leaves a ref with a push already pending to that push instead of
// coalescing its strict lease into it.
func TestRunResyncDoesNotCoalesceIntoPending(t *testing.T) {
	m, rec, source, _, base := leaseRepo(t)
	gp := &gatedProvider{localProvider: testProvider(m).(*localProvider), gate: make(chan struct{})}
	feat := commitChildOn(t, source, base, "feat")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feat", feat)
	tip := commitChildOn(t, source, base, "tip")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", tip)

	plan, err := m.PlanResync(context.Background(), rec, nil)
	if err != nil {
		t.Fatal(err)
	}
	setTestProvider(m, gp)
	tFeat := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: ZeroSHA, New: feat, Ref: "refs/heads/feat"}})
	for deadline := time.Now().Add(5 * time.Second); gp.calls.Load() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("first push never started")
		}
		time.Sleep(time.Millisecond)
	}
	tMain := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: base, New: tip, Ref: "refs/heads/main"}})

	done := make(chan error, 1)
	go func() { done <- m.RunResync(context.Background(), rec, plan) }()
	time.Sleep(50 * time.Millisecond)
	q := m.queue(context.Background(), rec)
	q.mu.Lock()
	var pendingMain *queuedPush
	for _, p := range q.pending {
		if p.update.Ref == "refs/heads/main" {
			pendingMain = p
		}
	}
	q.mu.Unlock()
	if pendingMain == nil || pendingMain.update.Expect != "" {
		t.Fatalf("pending main push = %+v; want the original, uncoalesced update", pendingMain)
	}
	// Release every push from here on (feat, main, and the resync's own).
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case gp.gate <- struct{}{}:
			case <-stop:
				return
			}
		}
	}()
	waitTicket(t, tFeat[0])
	if out := waitTicket(t, tMain[0]); out.Err != nil {
		t.Fatalf("main push: %v", out.Err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RunResync: %v", err)
	}
}

// An outcome recorded after the caller looked at GitHub wins over that older
// observation: a failed push's row keeps its error, and a push that moved
// GitHub keeps its tip as the lease base.
func TestRecordInSyncSkipsRefsWithNewerOutcome(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	one := commitChildOn(t, source, base, "one")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", one)

	mark := m.MarkOutcomes(context.Background(), rec) // the pull reads GitHub at base here
	if err := mirrorSync(t, m, rec, RefUpdate{Old: base, New: one, Ref: "refs/heads/main"}); err != nil {
		t.Fatalf("push: %v", err)
	}
	m.RecordInSync(context.Background(), rec, map[string]string{"refs/heads/main": base}, mark)
	if got := m.KnownTips(context.Background(), rec)["refs/heads/main"]; got != one {
		t.Fatalf("lease base = %s; want the pushed %s (stale observation applied)", got, one)
	}
	if st, _ := refRow(t, m, "refs/heads/main"); st.SHA != one {
		t.Fatalf("row = %+v; want the push's %s", st, one)
	}

	// A failure recorded after the mark keeps its error.
	mark = m.MarkOutcomes(context.Background(), rec)
	oob := commitChildOn(t, target, one, "on github")
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/main", oob)
	two := commitChildOn(t, source, one, "two")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", two)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: one, New: two, Ref: "refs/heads/main"}); err == nil {
		t.Fatal("push over GitHub's commit succeeded")
	}
	m.RecordInSync(context.Background(), rec, map[string]string{"refs/heads/main": one}, mark)
	if st, _ := refRow(t, m, "refs/heads/main"); st.Error == "" {
		t.Fatalf("row = %+v; a stale in-sync observation cleared the failure", st)
	}
}

// The reported hazard, through an ordinary push: production is rolled back
// on GitHub, then GitStack's production moves on (a land into it). The
// mirror push is refused, GitHub keeps the rollback, and the row records
// the failure with the last tip confirmed on GitHub.
func TestNormalPushRefusedAfterGitHubRollback(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	shipped := commitChildOn(t, source, base, "shipped")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/production", shipped)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: ZeroSHA, New: shipped, Ref: "refs/heads/production"}); err != nil {
		t.Fatalf("seed push: %v", err)
	}
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/production", base)

	next := commitChildOn(t, source, shipped, "next")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/production", next)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: shipped, New: next, Ref: "refs/heads/production"}); err == nil {
		t.Fatal("ordinary push overwrote a rollback done on GitHub")
	}
	if got := mirrorTip(t, target, "refs/heads/production"); got != base {
		t.Fatalf("GitHub production = %s; want the rolled-back %s", got, base)
	}
	if st, _ := refRow(t, m, "refs/heads/production"); st.Error == "" || st.SHA != shipped {
		t.Fatalf("row = %+v; want failing with last confirmed %s", st, shipped)
	}
}

// A GitHub-managed branch is never pushed: not by an ordinary push, not by
// the failing-push retry, not by a resync (which lists it as managed), and
// forcing it is refused.
func TestManagedBranchNeverPushed(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	m.Managed = func(context.Context, registry.Repo) (func(string) bool, error) {
		return func(b string) bool { return b == "production" }, nil
	}
	tip := commitChildOn(t, source, base, "forge production")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/production", tip)

	if tickets := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: ZeroSHA, New: tip, Ref: "refs/heads/production"}}); len(tickets) != 0 {
		t.Fatalf("enqueued %d pushes of a managed branch", len(tickets))
	}
	when := time.Now().UTC().Format(time.RFC3339)
	if err := m.Repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/heads/production", "", when, "push failed"); err != nil {
		t.Fatal(err)
	}
	if tickets, err := m.RetryFailing(context.Background(), rec); err != nil || len(tickets) != 0 {
		t.Fatalf("retry = %d tickets, %v; want none for a managed branch", len(tickets), err)
	}
	plan, err := runResync(m, rec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(plan.Managed, ",") != "production" || strings.Contains(strings.Join(plan.Pushing, ","), "production") {
		t.Fatalf("plan = %+v; want production listed as managed and not pushed", plan)
	}
	var fm *ErrForceManaged
	if _, err := m.PlanResync(context.Background(), rec, []string{"production"}); !errors.As(err, &fm) {
		t.Fatalf("forced managed resync err = %v; want ErrForceManaged", err)
	}
	if got := mirrorTip(t, target, "refs/heads/production"); got != "" {
		t.Fatalf("GitHub got the managed branch at %s", got)
	}
}
