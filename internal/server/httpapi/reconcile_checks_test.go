package httpapi

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// checksProvider is a GitHub with the check runs byRef on each branch.
type checksProvider struct {
	recordingProvider
	byRef map[string][]githubapp.GitHubCheck
	fail  map[string]bool
}

func (p *checksProvider) ListChecksForRef(_ context.Context, _ registry.GitHubLink, ref string) ([]githubapp.GitHubCheck, error) {
	p.checkRefs = append(p.checkRefs, ref)
	if p.fail[ref] {
		return nil, errors.New("github is down")
	}
	return p.byRef[ref], nil
}

func ghCheck(sha, status, conclusion, updated string) githubapp.GitHubCheck {
	return githubapp.GitHubCheck{ID: 1, CommitSHA: sha, Kind: "check_run", CheckName: "test",
		Status: status, Conclusion: conclusion, UpdatedAt: updated}
}

// checkPollFixture is a mirrored repo with main and production level on both
// sides, their checks passed, and a poller whose clock the test moves.
type checkPollFixture struct {
	srv        *Server
	rec        registry.Repo
	gh         string
	main, prod string
	prov       *checksProvider
	poller     *githubinbound.Poller
	inbound    *githubinbound.PostgresStore
	now        time.Time
}

func newCheckPollFixture(t *testing.T) *checkPollFixture {
	t.Helper()
	_, srv, rec, _, gh, mainTip, prod := deployBranchFixture(t)
	// The inbound rows hang off the repo's row, so its database has one too.
	sqlDB := dbtest.Open(t)
	if err := registry.NewPostgresStore(sqlDB).Create(context.Background(), registry.Repo{
		ID: rec.ID, Namespace: rec.Namespace, Name: rec.Name, CreatedAt: rec.CreatedAt, Visibility: rec.Visibility,
	}); err != nil {
		t.Fatal(err)
	}
	f := &checkPollFixture{srv: srv, rec: rec, gh: gh, main: mainTip, prod: prod,
		inbound: githubinbound.NewPostgresStore(sqlDB), now: schedFixedNow(t)}
	reconcileNow = func() time.Time { return f.now } // schedFixedNow restores it
	f.prov = &checksProvider{fail: map[string]bool{}, byRef: map[string][]githubapp.GitHubCheck{
		"main":       {ghCheck(mainTip, "completed", "success", "2026-07-18T11:00:00Z")},
		"production": {ghCheck(prod, "completed", "failure", "2026-07-18T11:00:00Z")},
	}}
	f.poller = githubinbound.NewPoller(f.prov, f.inbound)
	srv.WithGitHubInbound(f.inbound, nil, f.poller, "")
	srv.WithChecks(checks.NewStore(sqlDB))
	return f
}

// poll moves the clock on by d, runs one poll and returns the branches it
// asked GitHub about.
func (f *checkPollFixture) poll(t *testing.T, d time.Duration) []string {
	t.Helper()
	f.now = f.now.Add(d)
	f.prov.checkRefs = nil
	if _, err := f.poller.Sync(context.Background(), f.rec); err != nil && len(f.prov.fail) == 0 {
		t.Fatalf("sync: %v", err)
	}
	slices.Sort(f.prov.checkRefs)
	return f.prov.checkRefs
}

func (f *checkPollFixture) want(t *testing.T, when string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: asked about %v; want %v", when, got, want)
	}
}

// settle polls until both branches have settled.
func (f *checkPollFixture) settle(t *testing.T) {
	t.Helper()
	f.want(t, "first poll", f.poll(t, 0), "main", "production")
	f.want(t, "second poll", f.poll(t, settleAfter), "main", "production")
	f.want(t, "settled", f.poll(t, time.Hour))
}

// A branch whose checks have finished is asked about until it has sat still
// for a while, then once a day, and again as soon as it moves.
func TestReconcileChecksLeavesSettledBranchesAlone(t *testing.T) {
	f := newCheckPollFixture(t)
	f.want(t, "first poll", f.poll(t, 0), "main", "production")
	f.want(t, "too soon to settle", f.poll(t, settleAfter-time.Minute), "main", "production")
	f.want(t, "sat still long enough", f.poll(t, time.Minute), "main", "production")
	f.want(t, "settled", f.poll(t, time.Hour))
	f.want(t, "almost a day on", f.poll(t, settledRecheck-time.Hour-time.Minute))
	f.want(t, "a day on", f.poll(t, time.Minute), "main", "production")
	f.want(t, "settled again", f.poll(t, time.Hour))

	next := commitFile(t, f.gh, f.prod, "n.txt", "n\n")
	mustUpdateRef(t, f.gh, "refs/heads/production", next)
	f.prov.byRef["production"] = []githubapp.GitHubCheck{ghCheck(next, "completed", "success", "2026-07-19T11:00:00Z")}
	f.want(t, "production moved", f.poll(t, time.Hour), "production")
	f.want(t, "at its new tip", f.poll(t, settleAfter), "production")
	f.want(t, "settled at it", f.poll(t, time.Hour))
}

// A check that has not finished keeps its branch on every poll: one GitHub
// still runs, and a re-run whose start a webhook reported and whose end was
// lost.
func TestReconcileChecksKeepsAskingAboutUnfinishedChecks(t *testing.T) {
	f := newCheckPollFixture(t)
	f.prov.byRef["production"] = []githubapp.GitHubCheck{ghCheck(f.prod, "in_progress", "", "2026-07-18T11:00:00Z")}
	f.poll(t, 0)
	f.poll(t, settleAfter)
	f.want(t, "still running", f.poll(t, time.Hour), "production")
	f.prov.byRef["production"] = []githubapp.GitHubCheck{ghCheck(f.prod, "completed", "success", "2026-07-18T15:00:00Z")}
	f.want(t, "finished", f.poll(t, time.Hour), "production")
	f.want(t, "settled", f.poll(t, time.Hour))

	if err := f.inbound.UpsertCheck(context.Background(), githubinbound.Check{
		Namespace: "tester", Name: "app", CommitSHA: f.main, CheckName: "test", GitHubID: 2,
		Kind: "check_run", Status: "in_progress", UpdatedAt: "2026-07-18T18:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	rerun := ghCheck(f.main, "completed", "failure", "2026-07-18T18:05:00Z")
	rerun.ID = 2
	f.prov.byRef["main"] = []githubapp.GitHubCheck{rerun}
	f.want(t, "a re-run was reported", f.poll(t, time.Hour), "main")
	if c, ok, err := f.inbound.GetCheck(context.Background(), "tester", "app", f.main, "test"); err != nil || !ok || c.Conclusion != "failure" {
		t.Fatalf("main's check = %+v, %v, %v; want the re-run's failure", c, ok, err)
	}
	f.want(t, "settled once it ended", f.poll(t, time.Hour))
}

// A branch an open review is at stays on every poll, unless the repo is
// archived, where nothing can land.
func TestReconcileChecksKeepsAskingAboutOpenReviews(t *testing.T) {
	f := newCheckPollFixture(t)
	f.settle(t)
	rev := openReviewWithPatchset("R1", "production", 1, f.main, f.prod)
	rev.Repo = "tester/app"
	save := func(ref string) string {
		t.Helper()
		ref, err := storetest.SaveReview(context.Background(), repotest.Path(f.srv.cfg.RepoRoot, "tester", "app"), rev, ref)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	ref := save("")
	f.want(t, "open review", f.poll(t, time.Hour), "production")
	f.want(t, "open review, later", f.poll(t, time.Hour), "production")
	f.rec.ArchivedAt = "2026-07-18T20:00:00Z"
	f.want(t, "archived repo", f.poll(t, time.Hour))
	f.rec.ArchivedAt, rev.Status = "", store.StatusAbandoned
	save(ref)
	f.want(t, "review closed", f.poll(t, time.Hour))
}

// A failed read settles nothing, and an operator's resync skips nothing.
func TestReconcileChecksFailuresAndResync(t *testing.T) {
	f := newCheckPollFixture(t)
	f.prov.fail["production"] = true
	f.poll(t, 0)
	f.poll(t, settleAfter)
	f.want(t, "production never read", f.poll(t, time.Hour), "production")
	f.prov.fail["production"] = false
	f.want(t, "read at last", f.poll(t, time.Hour), "production")
	f.want(t, "settled", f.poll(t, time.Hour))

	f.prov.checkRefs = nil
	if err := f.poller.Resync(context.Background(), f.rec); err != nil {
		t.Fatal(err)
	}
	slices.Sort(f.prov.checkRefs)
	f.want(t, "resync", f.prov.checkRefs, "main", "production")

	f.srv.checks = nil
	f.want(t, "checks can't be read", f.poll(t, time.Hour), "main", "production")
}
