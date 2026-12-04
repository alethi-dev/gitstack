package githubapp

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// gatedProvider wraps localProvider so a test can hold the first push open
// (RemoteURL is the first per-push step) and count pushes.
type gatedProvider struct {
	*localProvider
	gate  chan struct{} // received once per RemoteURL call when non-nil
	calls atomic.Int32
}

func (p *gatedProvider) RemoteURL(ctx context.Context, link registry.GitHubLink) (string, error) {
	p.calls.Add(1)
	if p.gate != nil {
		<-p.gate
	}
	return p.localProvider.RemoteURL(ctx, link)
}

func waitTicket(t *testing.T, ticket *PushTicket) PushOutcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, done := ticket.Wait(ctx)
	if !done {
		t.Fatal("mirror push did not complete in time")
	}
	return out
}

// A stack land of N reviews used to fan out N goroutine-per-ref pushes of the
// same branch with N different point-in-time leases; any out-of-order arrival
// was rejected `stale info` and the mirror drifted. The serialized queue must
// apply the chain and leave the mirror at the final tip with no failures.
func TestMirrorSerializesChainedLandPushes(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)

	// Build c1..c5, each landing on the previous (as gs submit --stack does).
	shas := []string{base}
	for i := 0; i < 5; i++ {
		shas = append(shas, commitChildOn(t, source, shas[len(shas)-1], "land "+strings.Repeat("x", i+1)))
	}
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", shas[len(shas)-1])

	// Enqueue the per-land updates back-to-back without waiting, like
	// consecutive lands do. Pending updates for the ref may coalesce; every
	// ticket must still resolve, successfully.
	var tickets []*PushTicket
	for i := 1; i < len(shas); i++ {
		ts := m.EnqueueRepo(context.Background(), rec, []RefUpdate{
			{Old: shas[i-1], New: shas[i], Ref: "refs/heads/main"},
		})
		tickets = append(tickets, ts...)
	}
	for _, ticket := range tickets {
		if out := waitTicket(t, ticket); out.Err != nil {
			t.Fatalf("push failed: %v", out.Err)
		}
	}

	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/main"))
	if got != shas[len(shas)-1] {
		t.Fatalf("GitHub main = %s; want the final land %s", got, shas[len(shas)-1])
	}
	refs, err := m.Repos.ListGitHubMirrorRefStatus(context.Background(), "dev", "repo")
	if err != nil || len(refs) != 1 || refs[0].Error != "" || refs[0].SHA != shas[len(shas)-1] {
		t.Errorf("per-ref status = (%+v, %v); want main ok at final tip", refs, err)
	}
}

// While one push is in flight, further updates for the same ref coalesce into
// a single pending push targeting the newest tip — a submit batch triggers one
// mirror push (and one mirror CI run), not one per review.
func TestMirrorCoalescesPendingPushes(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	gp := &gatedProvider{localProvider: testProvider(m).(*localProvider), gate: make(chan struct{})}
	setTestProvider(m, gp)

	c1 := commitChildOn(t, source, base, "c1")
	c2 := commitChildOn(t, source, c1, "c2")
	c3 := commitChildOn(t, source, c2, "c3")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", c3)

	// First update starts and blocks inside the provider.
	t1 := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: base, New: c1, Ref: "refs/heads/main"}})
	// Wait until the worker actually picked it up (RemoteURL entered), so the
	// next updates are guaranteed to land in pending, not coalesce into it.
	for deadline := time.Now().Add(5 * time.Second); gp.calls.Load() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("first push never started")
		}
		time.Sleep(time.Millisecond)
	}
	// The next two arrive while it is in flight: they must coalesce.
	t2 := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: c1, New: c2, Ref: "refs/heads/main"}})
	t3 := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: c2, New: c3, Ref: "refs/heads/main"}})

	gp.gate <- struct{}{} // release push 1
	gp.gate <- struct{}{} // release the coalesced push
	if out := waitTicket(t, t1[0]); out.Err != nil {
		t.Fatalf("push 1 failed: %v", out.Err)
	}
	o2 := waitTicket(t, t2[0])
	o3 := waitTicket(t, t3[0])
	if o2.Err != nil || o3.Err != nil {
		t.Fatalf("coalesced push failed: %v / %v", o2.Err, o3.Err)
	}
	if o2.SHA != c3 || o3.SHA != c3 {
		t.Errorf("coalesced outcomes = %s / %s; want both at %s", o2.SHA, o3.SHA, c3)
	}
	if got := gp.calls.Load(); got != 2 {
		t.Errorf("pushes = %d; want 2 (second and third updates coalesced)", got)
	}
	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/main"))
	if got != c3 {
		t.Fatalf("GitHub main = %s; want %s", got, c3)
	}
}

// When the mirror is behind because an earlier push failed or raced, the
// caller's pre-image is stale, but the queue leases on the tip last confirmed
// on GitHub, so the push still lands instead of leaving the mirror wedged.
// (Ancestry is not the signal: GitHub sitting at an ancestor gs never
// confirmed is refused, see TestMirrorRefusesUnconfirmedAncestor.)
func TestMirrorRecoversFromOwnDrift(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	m.RecordInSync(context.Background(), rec, map[string]string{"refs/heads/main": base}, m.MarkOutcomes(context.Background(), rec))

	// Mirror stuck at base (a previous push never arrived), forge moved on.
	c1 := commitChildOn(t, source, base, "c1")
	c2 := commitChildOn(t, source, c1, "c2")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", c2)

	// The land's pre-image is c1 — stale versus the mirror's actual base.
	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: c1, New: c2, Ref: "refs/heads/main"}); err != nil {
		t.Fatalf("drift recovery push failed: %v", err)
	}
	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/main"))
	if got != c2 {
		t.Fatalf("GitHub main = %s; want %s", got, c2)
	}
	refs, _ := m.Repos.ListGitHubMirrorRefStatus(context.Background(), "dev", "repo")
	if len(refs) != 1 || refs[0].Error != "" {
		t.Errorf("per-ref status = %+v; want main ok", refs)
	}
}

// Without a confirmed tip to lease on, a mirror sitting at an ancestor of the
// new commit is not assumed to be merely behind: a rollback on GitHub looks
// exactly the same. The push is refused and GitHub is left alone.
func TestMirrorRefusesUnconfirmedAncestor(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	c1 := commitChildOn(t, source, base, "c1")
	c2 := commitChildOn(t, source, c1, "c2")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", c2)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: c1, New: c2, Ref: "refs/heads/main"}); err == nil {
		t.Fatal("pushed over a GitHub tip gs never confirmed")
	}
	if got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/main")); got != base {
		t.Fatalf("GitHub main = %s; want it left at %s", got, base)
	}
}

// A success on one ref must not clear a failure recorded for another ref —
// the last-write-wins repo slot did exactly that and made the repo-home
// banner (and any status read) untrustworthy.
func TestMirrorFailureNotMaskedByOtherRefSuccess(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)

	// main diverges out-of-band on GitHub: pushes of main fail.
	ghTip := commitChildOn(t, target, base, "github out-of-band")
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/main", ghTip)
	landed := commitChildOn(t, source, base, "land")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", landed)
	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: base, New: landed, Ref: "refs/heads/main"}); err == nil {
		t.Fatal("main push should have failed")
	}

	// An unrelated branch push then succeeds.
	feat := commitChildOn(t, source, base, "feature")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", feat)
	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: ZeroSHA, New: feat, Ref: "refs/heads/feature"}); err != nil {
		t.Fatalf("feature push failed: %v", err)
	}

	refs, err := m.Repos.ListGitHubMirrorRefStatus(context.Background(), "dev", "repo")
	if err != nil || len(refs) != 2 {
		t.Fatalf("per-ref status = (%+v, %v); want 2 rows", refs, err)
	}
	// Ordered by ref: feature, then main.
	if refs[0].Ref != "refs/heads/feature" || refs[0].Error != "" {
		t.Errorf("feature row = %+v; want ok", refs[0])
	}
	if refs[1].Ref != "refs/heads/main" || refs[1].Error == "" {
		t.Errorf("main row = %+v; want the failure preserved", refs[1])
	}
}

// A successful branch deletion removes the per-ref row rather than recording
// a ZeroSHA success.
func TestMirrorDeletionDropsRefStatus(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)

	feat := commitChildOn(t, source, base, "feature")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", feat)
	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: ZeroSHA, New: feat, Ref: "refs/heads/feature"}); err != nil {
		t.Fatalf("create push failed: %v", err)
	}
	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: feat, New: ZeroSHA, Ref: "refs/heads/feature"}); err != nil {
		t.Fatalf("delete push failed: %v", err)
	}
	if out := gitCapture(t, target, "for-each-ref", "refs/heads/feature"); strings.TrimSpace(out) != "" {
		t.Errorf("feature still on mirror: %s", out)
	}
	refs, _ := m.Repos.ListGitHubMirrorRefStatus(context.Background(), "dev", "repo")
	for _, r := range refs {
		if r.Ref == "refs/heads/feature" {
			t.Errorf("deleted branch still has a status row: %+v", r)
		}
	}
}

// An unconditional push (Old == "") coalesced into a pending leased update
// must strip the lease, or the merged push would go out leased and be
// refused.
func TestMirrorResyncCoalesceWinsOverLease(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	gp := &gatedProvider{localProvider: testProvider(m).(*localProvider), gate: make(chan struct{})}
	setTestProvider(m, gp)

	// GitHub diverged out-of-band: a leased push of main must fail, an
	// unleased one must clobber.
	oob := commitChildOn(t, target, base, "github out-of-band")
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/main", oob)

	tip := commitChildOn(t, source, base, "forge tip")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", tip)
	feat := commitChildOn(t, source, base, "feat")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feat", feat)

	// Occupy the worker with an unrelated push so the main updates coalesce.
	tFeat := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: ZeroSHA, New: feat, Ref: "refs/heads/feat"}})
	for deadline := time.Now().Add(5 * time.Second); gp.calls.Load() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("first push never started")
		}
		time.Sleep(time.Millisecond)
	}
	// A leased land update goes pending, then a resync update coalesces in.
	tLand := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: base, New: tip, Ref: "refs/heads/main"}})
	tSync := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: "", New: tip, Ref: "refs/heads/main"}})

	gp.gate <- struct{}{} // release feat
	gp.gate <- struct{}{} // release the coalesced main push
	if out := waitTicket(t, tFeat[0]); out.Err != nil {
		t.Fatalf("feat push failed: %v", out.Err)
	}
	oLand := waitTicket(t, tLand[0])
	oSync := waitTicket(t, tSync[0])
	if oLand.Err != nil || oSync.Err != nil {
		t.Fatalf("coalesced resync push failed (lease survived the coalesce): %v / %v", oLand.Err, oSync.Err)
	}
	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/main"))
	if got != tip {
		t.Fatalf("GitHub main = %s; want the forge tip %s (resync must clobber out-of-band drift)", got, tip)
	}
}

// wedgeFailedDeletion creates branch feat, mirrors it, then makes a deletion
// push fail (mirror temporarily unreachable) so a failing ZeroSHA per-ref row
// is recorded, and finally removes the local ref — the post-#151-incident
// state: a phantom failing row for a branch that no longer exists anywhere on
// the forge.
func wedgeFailedDeletion(t *testing.T, m *Mirror, rec registry.Repo, source, target, base string) {
	t.Helper()
	feat := commitChildOn(t, source, base, "feature")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feat", feat)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: ZeroSHA, New: feat, Ref: "refs/heads/feat"}); err != nil {
		t.Fatalf("mirror feat: %v", err)
	}
	// Make the mirror unreachable for the deletion push.
	if err := os.Rename(target, target+".away"); err != nil {
		t.Fatal(err)
	}
	if err := mirrorSync(t, m, rec, RefUpdate{Old: feat, New: ZeroSHA, Ref: "refs/heads/feat"}); err == nil {
		t.Fatal("deletion push against a missing mirror should have failed")
	}
	if err := os.Rename(target+".away", target); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "", "--git-dir", source, "update-ref", "-d", "refs/heads/feat")

	refs, err := m.Repos.ListGitHubMirrorRefStatus(context.Background(), "dev", "repo")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, st := range refs {
		if st.Ref == "refs/heads/feat" && st.Error != "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a failing refs/heads/feat row after the wedged deletion; got %+v", refs)
	}
}

// assertNoFeatRow fails if a refs/heads/feat per-ref row survives.
func assertNoFeatRow(t *testing.T, m *Mirror) {
	t.Helper()
	refs, err := m.Repos.ListGitHubMirrorRefStatus(context.Background(), "dev", "repo")
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range refs {
		if st.Ref == "refs/heads/feat" {
			t.Fatalf("phantom refs/heads/feat row survived the resync: %+v", st)
		}
	}
}

// A failed branch-deletion push must not wedge the health signal forever:
// a resync reconciles per-ref rows against local branches and re-enqueues the
// deletion. Case 1: the mirror still has the branch — the deletion lands and
// the row clears.
func TestMirrorResyncClearsPhantomDeletionRowRemotePresent(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	wedgeFailedDeletion(t, m, rec, source, target, base)

	if _, err := runResync(m, rec); err != nil {
		t.Fatalf("resync: %v", err)
	}
	assertNoFeatRow(t, m)
	if out := gitCapture(t, target, "for-each-ref", "refs/heads/feat"); strings.TrimSpace(out) != "" {
		t.Errorf("mirror still has feat after reconciling resync: %s", out)
	}
}

// Case 2: the mirror already lacks the branch — git refuses to delete a
// missing remote ref, which pushOne must treat as convergence so the row
// still clears.
func TestMirrorResyncClearsPhantomDeletionRowRemoteGone(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	wedgeFailedDeletion(t, m, rec, source, target, base)
	// The mirror side is already gone (e.g. deleted out-of-band on GitHub).
	mustGit(t, "", "--git-dir", target, "update-ref", "-d", "refs/heads/feat")

	if _, err := runResync(m, rec); err != nil {
		t.Fatalf("resync: %v", err)
	}
	assertNoFeatRow(t, m)
}

// ForgetRepo must drop the cached queue so a repo recreated under the same
// ns/name reseeds its lease bases from the (FK-cascaded, empty) per-ref rows
// instead of leasing on the dead incarnation's tips.
func TestMirrorForgetRepoDropsQueueState(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)

	tip1 := commitChildOn(t, source, base, "old incarnation tip")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", tip1)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: base, New: tip1, Ref: "refs/heads/main"}); err != nil {
		t.Fatalf("old incarnation push: %v", err)
	}
	m.mu.Lock()
	old := m.queues[queueKey(rec)]
	m.mu.Unlock()
	if old == nil {
		t.Fatal("expected a cached queue after the first push")
	}
	old.mu.Lock()
	lease := old.lastPushed["refs/heads/main"]
	old.mu.Unlock()
	if lease != tip1 {
		t.Fatalf("lastPushed = %s; want %s", lease, tip1)
	}

	// Repo deleted: rows FK-cascade away; the queue must be dropped too.
	if err := m.Repos.Delete(context.Background(), "dev", "repo"); err != nil {
		t.Fatal(err)
	}
	m.ForgetRepo(rec)
	m.mu.Lock()
	stale := m.queues[queueKey(rec)]
	m.mu.Unlock()
	if stale != nil {
		t.Fatal("queue survived ForgetRepo")
	}

	// Recreate under the same ns/name (fresh import: mirror already at the
	// new base). The first leased push must lease on ITS pre-image, not tip1.
	if err := m.Repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	newBase := commitChildOn(t, source, base, "new incarnation base")
	newTip := commitChildOn(t, source, newBase, "new incarnation tip")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", newTip)
	mustGit(t, "", "--git-dir", source, "push", "-q", target, "+"+newBase+":refs/heads/main")
	if err := mirrorSync(t, m, rec, RefUpdate{Old: newBase, New: newTip, Ref: "refs/heads/main"}); err != nil {
		t.Fatalf("recreated repo's first push: %v", err)
	}
	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/main"))
	if got != newTip {
		t.Fatalf("mirror main = %s; want %s", got, newTip)
	}
	m.mu.Lock()
	fresh := m.queues[queueKey(rec)]
	m.mu.Unlock()
	if fresh == old {
		t.Fatal("recreated repo reused the dead incarnation's queue")
	}
}

// WaitIdle returns only once every queued push has finished and recorded its
// outcome, so shutdown (and a test's cleanup) can let a land's mirror push
// complete instead of cutting it off mid-write.
func TestMirrorWaitIdle(t *testing.T) {
	var nilMirror *Mirror
	if !nilMirror.WaitIdle(context.Background()) {
		t.Fatal("nil Mirror WaitIdle = false; want true")
	}
	m, rec, source, target, base := leaseRepo(t)
	if !m.WaitIdle(context.Background()) {
		t.Fatal("WaitIdle with nothing queued = false; want true")
	}
	gp := &gatedProvider{localProvider: testProvider(m).(*localProvider), gate: make(chan struct{})}
	setTestProvider(m, gp)

	tip := commitChildOn(t, source, base, "landed")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", tip)
	tickets := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: base, New: tip, Ref: "refs/heads/main"}})
	for deadline := time.Now().Add(5 * time.Second); gp.calls.Load() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("push never started")
		}
		time.Sleep(time.Millisecond)
	}

	// The push is held open: a wait whose ctx is done reports not idle.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if m.WaitIdle(ctx) {
		t.Fatal("WaitIdle = true while a push is in flight")
	}

	gp.gate <- struct{}{}
	ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if !m.WaitIdle(ctx) {
		t.Fatal("WaitIdle did not return after the push finished")
	}
	select {
	case <-tickets[0].Done():
	default:
		t.Fatal("WaitIdle returned before the push's ticket resolved")
	}
	if sha, errMsg, found := mirrorRefRow(t, m, "refs/heads/main"); !found || errMsg != "" || sha != tip {
		t.Fatalf("per-ref row = (%s, %q, found=%v); want main ok at %s (outcome recorded before idle)", sha, errMsg, found, tip)
	}
	if got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/main")); got != tip {
		t.Fatalf("mirror main = %s; want %s", got, tip)
	}
}

// A push queued before a rename keeps the repo's one queue (its id) and
// records its outcome under the repo's new name: never as a row of the old
// name, which a new repo may hold.
func TestMirrorOutcomeFollowsRename(t *testing.T) {
	m, rec, source, _, base := leaseRepo(t)
	ctx := context.Background()
	if err := m.Repos.Rename(ctx, rec.ID, "repo-archive", "t"); err != nil {
		t.Fatal(err)
	}
	tip := commitChildOn(t, source, base, "after the rename")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", tip)
	// rec is the record from before the rename, as a queued push holds it.
	if err := mirrorSync(t, m, rec, RefUpdate{Old: base, New: tip, Ref: "refs/heads/main"}); err != nil {
		t.Fatalf("push: %v", err)
	}
	rows, err := m.Repos.ListGitHubMirrorRefStatus(ctx, "dev", "repo-archive")
	if err != nil || len(rows) != 1 || rows[0].SHA != tip {
		t.Fatalf("renamed repo's rows = %+v, %v; want main at %s", rows, err, tip)
	}
	renamed, _ := m.Repos.Get(ctx, "dev", "repo-archive")
	m.mu.Lock()
	n := len(m.queues)
	m.mu.Unlock()
	if m.queue(ctx, *renamed); n != 1 || len(m.queues) != 1 {
		t.Fatalf("queues = %d before, %d after reading the renamed repo's; want one", n, len(m.queues))
	}
}
