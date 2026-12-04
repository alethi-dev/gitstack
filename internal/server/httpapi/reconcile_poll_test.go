package httpapi

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// noReconcileJitter pins reconcileJitter to zero for a test so scheduling is
// deterministic (a newly-seen repo becomes due immediately and reschedule adds
// no random offset), returning a restore func to defer.
func noReconcileJitter(t *testing.T) func() {
	t.Helper()
	old := reconcileJitter
	reconcileJitter = func(time.Duration) time.Duration { return 0 }
	return func() { reconcileJitter = old }
}

// linkedRepo builds a GitHub-linked repo record for the scheduler tests.
func linkedRepo(ns, name string, repoID int64) registry.Repo {
	return registry.Repo{
		ID:        repotest.ID(ns, name),
		Namespace: ns, Name: name,
		GitHubLink: registry.GitHubLink{Owner: ns, Repo: name, RepoID: repoID, InstallationID: 1},
	}
}

// recordingProvider implements githubinbound.IssueProvider, returns nothing, and
// records the RepoID of every repo it is asked to list, so a test can assert
// which repos the reconcile pass actually synced.
type recordingProvider struct {
	issueRepoIDs []int64
	prRepoIDs    []int64
	checkRefs    []string
}

func (p *recordingProvider) ListIssues(_ context.Context, link registry.GitHubLink, _ string) ([]githubapp.GitHubIssue, error) {
	p.issueRepoIDs = append(p.issueRepoIDs, link.RepoID)
	return nil, nil
}
func (p *recordingProvider) ListChecksForRef(_ context.Context, _ registry.GitHubLink, ref string) ([]githubapp.GitHubCheck, error) {
	p.checkRefs = append(p.checkRefs, ref)
	return nil, nil
}
func (p *recordingProvider) ListStatusesForRef(context.Context, registry.GitHubLink, string) ([]githubapp.GitHubCheck, error) {
	return nil, nil
}
func (p *recordingProvider) ListPullRequests(_ context.Context, link registry.GitHubLink, _ string) ([]githubapp.GitHubPullRequest, error) {
	p.prRepoIDs = append(p.prRepoIDs, link.RepoID)
	return nil, nil
}
func (p *recordingProvider) ListPRReviews(context.Context, registry.GitHubLink, int) ([]githubapp.GitHubPRReview, error) {
	return nil, nil
}
func (p *recordingProvider) ListPRReviewComments(context.Context, registry.GitHubLink, int) ([]githubapp.GitHubPRReviewComment, error) {
	return nil, nil
}

// nopInboundStore embeds the Store interface and overrides only the two
// watermark reads the empty-result sync path touches. Any other call panics,
// surfacing an unexpected code path.
type nopInboundStore struct {
	githubinbound.Store
}

func (nopInboundStore) MaxIssueUpdatedAt(context.Context, string, string) (string, error) {
	return "", nil
}
func (nopInboundStore) MaxPullRequestUpdatedAt(context.Context, string, string) (string, error) {
	return "", nil
}

// listOnlyRepos embeds registry.Store and overrides only List, Get and
// SetGitHubStats.
type listOnlyRepos struct {
	registry.Store
	repos []registry.Repo
}

func (r listOnlyRepos) List(ctx context.Context) []registry.Repo { return r.repos }

// SetGitHubStats drops the reading the reconcile pass's stats backstop
// records; these tests never read it back.
func (listOnlyRepos) SetGitHubStats(context.Context, string, string, int, bool, string) error {
	return nil
}

// ByID finds a listed repo by its id, as the git side's mirror
// credentials ask.
func (r listOnlyRepos) ByID(ctx context.Context, id string) (*registry.Repo, bool) {
	for _, rec := range r.repos {
		if rec.ID == id {
			return &rec, true
		}
	}
	return nil, false
}

// Get finds a listed repo, as the git side's mirror credentials ask.
func (r listOnlyRepos) Get(ctx context.Context, ns, name string) (*registry.Repo, bool) {
	for _, rec := range r.repos {
		if rec.Namespace == ns && rec.Name == name {
			return &rec, true
		}
	}
	return nil, false
}

func TestReconcileOnceSyncsOnlyLinkedRepos(t *testing.T) {
	defer noReconcileJitter(t)()
	old := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = old }()

	prov := &recordingProvider{}
	poller := githubinbound.NewPoller(prov, nopInboundStore{})

	linked := registry.Repo{
		ID:        repotest.ID("acme", "linked"),
		Namespace: "acme", Name: "linked",
		GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "linked", RepoID: 100, InstallationID: 1},
	}
	unlinked := registry.Repo{ID: repotest.ID("acme", "unlinked"), Namespace: "acme", Name: "unlinked"} // zero GitHubLink

	s := &Server{
		repos:    listOnlyRepos{repos: []registry.Repo{linked, unlinked}},
		ghPoller: poller,
	}

	s.reconcileOnce(context.Background())

	if len(prov.issueRepoIDs) != 1 || prov.issueRepoIDs[0] != 100 {
		t.Fatalf("issue sync: want only linked repo (id 100), got %v", prov.issueRepoIDs)
	}
	if len(prov.prRepoIDs) != 1 || prov.prRepoIDs[0] != 100 {
		t.Fatalf("pr sync: want only linked repo (id 100), got %v", prov.prRepoIDs)
	}
}

// TestReconcileOnceSkipsDemoRepo: the seeded demo repo carries a fake GitHub
// link so the tour can show a mirrored PR. Syncing it always fails with
// "installation required", so reconcile must leave it out entirely.
func TestReconcileOnceSkipsDemoRepo(t *testing.T) {
	defer noReconcileJitter(t)()
	old := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = old }()

	prov := &recordingProvider{}
	poller := githubinbound.NewPoller(prov, nopInboundStore{})
	demo := linkedRepo(demoseed.Namespace, demoseed.Name, 200)
	s := &Server{
		repos:    listOnlyRepos{repos: []registry.Repo{linkedRepo("acme", "linked", 100), demo}},
		ghPoller: poller,
	}

	s.reconcileOnce(context.Background())

	if len(prov.issueRepoIDs) != 1 || prov.issueRepoIDs[0] != 100 {
		t.Fatalf("issue sync: want only repo 100, got %v (demo repo must be skipped)", prov.issueRepoIDs)
	}
	if snap := s.reconcileStatus(); snap.Errors != 0 || snap.Skipped != 0 {
		t.Fatalf("snapshot errors=%d skipped=%d; want 0/0 (demo is not a linked repo)", snap.Errors, snap.Skipped)
	}
}

func schedFixedNow(t *testing.T) time.Time {
	t.Helper()
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	old := reconcileNow
	reconcileNow = func() time.Time { return now }
	t.Cleanup(func() { reconcileNow = old })
	return now
}

// TestReconcileRescheduleBacksOffQuietRepo asserts that a repo whose sync found
// no activity has its interval doubled each cycle, capped at reconcileIntervalCap.
func TestReconcileRescheduleBacksOffQuietRepo(t *testing.T) {
	defer noReconcileJitter(t)()
	now := schedFixedNow(t)
	rec := linkedRepo("acme", "quiet", 1)
	s := &Server{reconcileDue: map[string]reconcileEntry{
		rec.QualifiedName(): {interval: reconcileBaseInterval, nextDue: now},
	}}

	// base 15m -> 30m -> 60m(cap) -> stays 60m.
	want := []time.Duration{2 * reconcileBaseInterval, reconcileIntervalCap, reconcileIntervalCap, reconcileIntervalCap}
	for i, w := range want {
		s.reconcileReschedule(rec, false, now)
		e := s.reconcileDue[rec.QualifiedName()]
		if e.interval != w {
			t.Fatalf("step %d interval = %s; want %s", i, e.interval, w)
		}
		if !e.nextDue.Equal(now.Add(e.interval)) { // jitter pinned to 0
			t.Fatalf("step %d nextDue = %v; want now+%s", i, e.nextDue, e.interval)
		}
	}
}

// TestReconcileRescheduleResetsOnActivity asserts that any activity snaps a
// backed-off repo's interval back to the base so it stays hot.
func TestReconcileRescheduleResetsOnActivity(t *testing.T) {
	defer noReconcileJitter(t)()
	now := schedFixedNow(t)
	rec := linkedRepo("acme", "busy", 2)
	s := &Server{reconcileDue: map[string]reconcileEntry{
		rec.QualifiedName(): {interval: reconcileIntervalCap, nextDue: now},
	}}

	s.reconcileReschedule(rec, true, now)
	e := s.reconcileDue[rec.QualifiedName()]
	if e.interval != reconcileBaseInterval {
		t.Fatalf("interval after activity = %s; want base %s", e.interval, reconcileBaseInterval)
	}
	if !e.nextDue.Equal(now.Add(reconcileBaseInterval)) {
		t.Fatalf("nextDue = %v; want now+base %v", e.nextDue, now.Add(reconcileBaseInterval))
	}
}

// TestReconcileOnceProcessesOnlyDueRepos asserts a tick syncs only repos whose
// next-due time has arrived and leaves the rest for a later tick.
func TestReconcileOnceProcessesOnlyDueRepos(t *testing.T) {
	defer noReconcileJitter(t)()
	oldStagger := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = oldStagger }()
	now := schedFixedNow(t)

	prov := &recordingProvider{}
	poller := githubinbound.NewPoller(prov, nopInboundStore{})
	dueRepo := linkedRepo("acme", "due", 100)
	notDue := linkedRepo("acme", "notdue", 200)
	s := &Server{
		repos:    listOnlyRepos{repos: []registry.Repo{dueRepo, notDue}},
		ghPoller: poller,
		reconcileDue: map[string]reconcileEntry{
			dueRepo.QualifiedName(): {interval: reconcileBaseInterval, nextDue: now.Add(-time.Minute)},
			notDue.QualifiedName():  {interval: reconcileBaseInterval, nextDue: now.Add(10 * time.Minute)},
		},
	}

	s.reconcileOnce(context.Background())

	if len(prov.issueRepoIDs) != 1 || prov.issueRepoIDs[0] != 100 {
		t.Fatalf("synced repo ids = %v; want only the due repo (100)", prov.issueRepoIDs)
	}
	// The due repo had no activity, so it backs off to 2x base and moves ahead.
	e := s.reconcileDue[dueRepo.QualifiedName()]
	if e.interval != 2*reconcileBaseInterval {
		t.Errorf("due repo interval = %s; want %s after a no-change sync", e.interval, 2*reconcileBaseInterval)
	}
	if !e.nextDue.After(now) {
		t.Errorf("due repo nextDue = %v; want rescheduled into the future", e.nextDue)
	}
	// The not-due repo is untouched.
	if got := s.reconcileDue[notDue.QualifiedName()].nextDue; !got.Equal(now.Add(10 * time.Minute)) {
		t.Errorf("not-due repo rescheduled to %v; want it left alone", got)
	}
}

// TestReconcileJitterWithinBounds exercises the production jitter (not the
// test-pinned zero) to prove it stays within [0, window) and handles a
// non-positive window.
func TestReconcileJitterWithinBounds(t *testing.T) {
	t.Parallel()
	window := 8 * time.Minute
	for i := 0; i < 2000; i++ {
		if d := reconcileJitter(window); d < 0 || d >= window {
			t.Fatalf("jitter %s out of [0, %s)", d, window)
		}
	}
	if reconcileJitter(0) != 0 || reconcileJitter(-time.Second) != 0 {
		t.Fatalf("non-positive window must yield 0 jitter")
	}
}

// TestReconcileOnceRecordsSnapshot asserts a cycle populates the admin snapshot.
func TestReconcileOnceRecordsSnapshot(t *testing.T) {
	defer noReconcileJitter(t)()
	oldStagger := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = oldStagger }()

	prov := &recordingProvider{}
	poller := githubinbound.NewPoller(prov, nopInboundStore{})
	linked := linkedRepo("acme", "linked", 100)
	unlinked := registry.Repo{ID: repotest.ID("acme", "unlinked"), Namespace: "acme", Name: "unlinked"}
	s := &Server{
		repos:    listOnlyRepos{repos: []registry.Repo{linked, unlinked}},
		ghPoller: poller,
	}

	s.reconcileOnce(context.Background())

	snap := s.reconcileLast
	if snap.At.IsZero() {
		t.Fatalf("snapshot At not set after a cycle")
	}
	if snap.Due != 1 || snap.Synced != 1 {
		t.Errorf("snapshot due/synced = %d/%d; want 1/1", snap.Due, snap.Synced)
	}
	if snap.Skipped != 0 {
		t.Errorf("snapshot skipped = %d; want 0", snap.Skipped)
	}
	if snap.Errors != 0 {
		t.Errorf("snapshot errors = %d; want 0", snap.Errors)
	}
	// No provider wired: the cycle must not defer and the budget is unknown.
	if snap.Deferred != 0 {
		t.Errorf("snapshot Deferred = %d; want 0 with no provider", snap.Deferred)
	}
	if snap.GitHubRemaining != -1 {
		t.Errorf("snapshot GitHubRemaining = %d; want -1 (unknown)", snap.GitHubRemaining)
	}
}

// rateLimitProvider is a githubapp.Provider that only answers RateLimitSnapshot,
// per installation, and RepoStats; every other method would panic (nil
// embedded interface), which is safe because the reconcile scheduler only
// ever calls those two on ghAppProvider. installationID 0 (the aggregate the fill
// path reads) returns the lowest-remaining recorded bucket, mirroring the real
// provider's operator-telemetry snapshot.
type rateLimitProvider struct {
	githubapp.Provider
	rls map[int64]githubapp.RateLimit
}

func (rateLimitProvider) RepoStats(context.Context, registry.GitHubLink) (githubapp.RepoStats, error) {
	return githubapp.RepoStats{}, nil
}

func (p rateLimitProvider) RateLimitSnapshot(installationID int64) githubapp.RateLimit {
	if rl, ok := p.rls[installationID]; ok {
		return rl
	}
	if installationID != 0 {
		return githubapp.RateLimit{}
	}
	var lowest githubapp.RateLimit
	for id, rl := range p.rls {
		if id == 0 || !rl.Seen {
			continue
		}
		if !lowest.Seen || rl.Remaining < lowest.Remaining {
			lowest = rl
		}
	}
	return lowest
}

// TestReconcileOnceDefersLowInstallationRepos asserts every due repo on an
// installation whose GitHub budget is below the reserve is skipped this cycle
// (not synced), its schedule left unchanged, and the deferral recorded.
func TestReconcileOnceDefersLowInstallationRepos(t *testing.T) {
	defer noReconcileJitter(t)()
	oldStagger := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = oldStagger }()
	now := schedFixedNow(t)

	prov := &recordingProvider{}
	poller := githubinbound.NewPoller(prov, nopInboundStore{})
	repoA := linkedRepo("acme", "a", 1) // both on installation 1
	repoB := linkedRepo("acme", "b", 2)
	dueAt := now.Add(-time.Minute)
	s := &Server{
		repos:    listOnlyRepos{repos: []registry.Repo{repoA, repoB}},
		ghPoller: poller,
		ghAppProvider: rateLimitProvider{rls: map[int64]githubapp.RateLimit{
			1: {Remaining: 10, Limit: 5000, Reset: now.Add(time.Hour), Seen: true},
		}},
		reconcileDue: map[string]reconcileEntry{
			repoA.QualifiedName(): {interval: reconcileBaseInterval, nextDue: dueAt},
			repoB.QualifiedName(): {interval: reconcileBaseInterval, nextDue: dueAt},
		},
	}

	s.reconcileOnce(context.Background())

	if len(prov.issueRepoIDs) != 0 {
		t.Fatalf("synced repos %v; want 0 (every repo on the low installation defers)", prov.issueRepoIDs)
	}
	// Deferred repos keep their schedule so they retry next tick.
	if got := s.reconcileDue[repoA.QualifiedName()].nextDue; !got.Equal(dueAt) {
		t.Errorf("deferred repo nextDue = %v; want unchanged %v", got, dueAt)
	}
	snap := s.reconcileLast
	if snap.Deferred != 2 || snap.Synced != 0 {
		t.Errorf("snapshot deferred/synced = %d/%d; want 2/0", snap.Deferred, snap.Synced)
	}
	if snap.GitHubRemaining != 10 || snap.GitHubLimit != 5000 {
		t.Errorf("snapshot budget = %d/%d; want 10/5000", snap.GitHubRemaining, snap.GitHubLimit)
	}
	if snap.Due != 2 {
		t.Errorf("snapshot due = %d; want 2", snap.Due)
	}
}

// TestReconcileOnceDefersOnlyLowInstallation asserts the per-installation skip
// spares only the repo whose own installation budget is low: a busy
// installation cannot starve reconcile for a healthy one.
func TestReconcileOnceDefersOnlyLowInstallation(t *testing.T) {
	defer noReconcileJitter(t)()
	oldStagger := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = oldStagger }()
	now := schedFixedNow(t)

	prov := &recordingProvider{}
	poller := githubinbound.NewPoller(prov, nopInboundStore{})
	busy := registry.Repo{
		ID:        repotest.ID("acme", "busy"),
		Namespace: "acme", Name: "busy",
		GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "busy", RepoID: 1, InstallationID: 10},
	}
	healthy := registry.Repo{
		ID:        repotest.ID("acme", "healthy"),
		Namespace: "acme", Name: "healthy",
		GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "healthy", RepoID: 2, InstallationID: 20},
	}
	busyDue := now.Add(-time.Minute)
	s := &Server{
		repos:    listOnlyRepos{repos: []registry.Repo{busy, healthy}},
		ghPoller: poller,
		ghAppProvider: rateLimitProvider{rls: map[int64]githubapp.RateLimit{
			10: {Remaining: 50, Limit: 5000, Reset: now.Add(time.Hour), Seen: true},   // below the 500 reserve
			20: {Remaining: 4000, Limit: 5000, Reset: now.Add(time.Hour), Seen: true}, // healthy
		}},
		reconcileDue: map[string]reconcileEntry{
			busy.QualifiedName():    {interval: reconcileBaseInterval, nextDue: busyDue},
			healthy.QualifiedName(): {interval: reconcileBaseInterval, nextDue: now.Add(-time.Minute)},
		},
	}

	s.reconcileOnce(context.Background())

	// Only the healthy installation's repo is synced.
	if len(prov.issueRepoIDs) != 1 || prov.issueRepoIDs[0] != 2 {
		t.Fatalf("synced repo ids = %v; want only the healthy repo (2)", prov.issueRepoIDs)
	}
	// The busy repo stays due (schedule unchanged), retried next tick.
	if got := s.reconcileDue[busy.QualifiedName()].nextDue; !got.Equal(busyDue) {
		t.Errorf("busy repo nextDue = %v; want unchanged %v (deferred, not rescheduled)", got, busyDue)
	}
	snap := s.reconcileLast
	if snap.Deferred != 1 || snap.Synced != 1 {
		t.Errorf("snapshot deferred/synced = %d/%d; want 1/1", snap.Deferred, snap.Synced)
	}
}

// TestReconcileOnceResumesAfterQuotaWindowReset asserts a below-floor reading is
// treated as stale once its rate-limit window has elapsed. A deferred repo
// issues no GitHub request to refresh the budget, so honoring a frozen low
// Remaining past rl.Reset would strand the backstop; once reconcileNow is at or
// after Reset the cycle must sync the due repo instead of deferring it.
func TestReconcileOnceResumesAfterQuotaWindowReset(t *testing.T) {
	defer noReconcileJitter(t)()
	oldStagger := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = oldStagger }()
	now := schedFixedNow(t)

	prov := &recordingProvider{}
	poller := githubinbound.NewPoller(prov, nopInboundStore{})
	repoA := linkedRepo("acme", "a", 1)
	s := &Server{
		repos:    listOnlyRepos{repos: []registry.Repo{repoA}},
		ghPoller: poller,
		ghAppProvider: rateLimitProvider{rls: map[int64]githubapp.RateLimit{
			1: {Remaining: 10, Limit: 5000, Reset: now.Add(-time.Minute), Seen: true},
		}},
		reconcileDue: map[string]reconcileEntry{
			repoA.QualifiedName(): {interval: reconcileBaseInterval, nextDue: now.Add(-time.Minute)},
		},
	}

	s.reconcileOnce(context.Background())

	if len(prov.issueRepoIDs) != 1 {
		t.Fatalf("synced repos %v; want 1 (a below-floor reading past its reset window is stale and must not defer)", prov.issueRepoIDs)
	}
	if s.reconcileLast.Deferred != 0 {
		t.Errorf("snapshot Deferred = %d; want 0 (quota window already reset)", s.reconcileLast.Deferred)
	}
}

// TestReconcileOnceProceedsWhenQuotaHealthy asserts a healthy budget does not
// suppress the cycle.
func TestReconcileOnceProceedsWhenQuotaHealthy(t *testing.T) {
	defer noReconcileJitter(t)()
	oldStagger := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = oldStagger }()
	now := schedFixedNow(t)

	prov := &recordingProvider{}
	poller := githubinbound.NewPoller(prov, nopInboundStore{})
	repoA := linkedRepo("acme", "a", 1)
	s := &Server{
		repos:    listOnlyRepos{repos: []registry.Repo{repoA}},
		ghPoller: poller,
		ghAppProvider: rateLimitProvider{rls: map[int64]githubapp.RateLimit{
			1: {Remaining: 4900, Limit: 5000, Reset: now.Add(time.Hour), Seen: true},
		}},
		reconcileDue: map[string]reconcileEntry{
			repoA.QualifiedName(): {interval: reconcileBaseInterval, nextDue: now.Add(-time.Minute)},
		},
	}

	s.reconcileOnce(context.Background())

	if len(prov.issueRepoIDs) != 1 {
		t.Fatalf("synced %v; want the one due repo (healthy quota must not defer)", prov.issueRepoIDs)
	}
	if s.reconcileLast.Deferred != 0 {
		t.Errorf("snapshot Deferred = %d; want 0 with a healthy budget", s.reconcileLast.Deferred)
	}
}

// TestReconcileMarkActiveResetsBackedOffRepo asserts inbound webhook activity
// snaps a backed-off repo's interval to base and pulls its nextDue in to the
// base cadence (now+base), rather than forcing an immediate due-now Sync.
func TestReconcileMarkActiveResetsBackedOffRepo(t *testing.T) {
	now := schedFixedNow(t)
	defer noReconcileJitter(t)()
	rec := linkedRepo("acme", "quiet", 1)
	backedOff := now.Add(time.Hour)
	s := &Server{reconcileDue: map[string]reconcileEntry{
		rec.QualifiedName(): {interval: reconcileIntervalCap, nextDue: backedOff},
	}}

	s.reconcileMarkActive(rec.Namespace, rec.Name)

	e := s.reconcileDue[rec.QualifiedName()]
	if e.interval != reconcileBaseInterval {
		t.Errorf("interval after webhook = %s; want base %s", e.interval, reconcileBaseInterval)
	}
	// Pulled in from the prior now+1h, but capped at base rather than due-now.
	if !e.nextDue.Equal(now.Add(reconcileBaseInterval)) {
		t.Errorf("nextDue = %v; want now+base %v (capped, not due-now)", e.nextDue, now.Add(reconcileBaseInterval))
	}
	if !e.nextDue.Before(backedOff) {
		t.Errorf("nextDue = %v; want pulled in from the prior backoff %v", e.nextDue, backedOff)
	}
}

// TestReconcileMarkActiveCreatesEntryBeforeFirstSeed asserts a webhook that
// arrives before the scheduler has seeded a repo creates an entry due at the
// base cadence (now+base), not an immediately-due (zero-time) entry.
func TestReconcileMarkActiveCreatesEntryBeforeFirstSeed(t *testing.T) {
	now := schedFixedNow(t)
	defer noReconcileJitter(t)()
	s := &Server{} // no reconcileDue map yet

	s.reconcileMarkActive("acme", "fresh")

	e, ok := s.reconcileDue["acme/fresh"]
	if !ok {
		t.Fatal("reconcileMarkActive did not create an entry before the first seed")
	}
	if e.interval != reconcileBaseInterval {
		t.Errorf("interval = %s; want base %s", e.interval, reconcileBaseInterval)
	}
	if !e.nextDue.Equal(now.Add(reconcileBaseInterval)) {
		t.Errorf("nextDue = %v; want now+base %v (seeded at base, not due-now)", e.nextDue, now.Add(reconcileBaseInterval))
	}
}

// TestReconcileMarkActiveDoesNotPullDueSooner asserts markActive only ever pulls
// nextDue earlier: an already-hot entry (nextDue already within the base
// cadence) is left where it is, so a burst of high-frequency deliveries cannot
// force a full Sync every tick.
func TestReconcileMarkActiveDoesNotPullDueSooner(t *testing.T) {
	now := schedFixedNow(t)
	defer noReconcileJitter(t)()
	rec := linkedRepo("acme", "hot", 1)
	hotDue := now.Add(5 * time.Minute) // already sooner than now+base
	s := &Server{reconcileDue: map[string]reconcileEntry{
		rec.QualifiedName(): {interval: reconcileBaseInterval, nextDue: hotDue},
	}}

	s.reconcileMarkActive(rec.Namespace, rec.Name)

	e := s.reconcileDue[rec.QualifiedName()]
	if !e.nextDue.Equal(hotDue) {
		t.Errorf("nextDue = %v; want unchanged %v (only-pull-earlier)", e.nextDue, hotDue)
	}
}
