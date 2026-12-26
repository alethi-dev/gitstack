package githubinbound_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

type fakeProvider struct {
	issues       []githubapp.GitHubIssue
	prs          []githubapp.GitHubPullRequest
	prReviews    []githubapp.GitHubPRReview
	prReviewCmts []githubapp.GitHubPRReviewComment
	prSince      string // records the `since` last passed to ListPullRequests
	checks       []githubapp.GitHubCheck
	checkRefs    []string // records every ref passed to ListChecksForRef
	statuses     []githubapp.GitHubCheck
	statusRefs   []string // records every ref passed to ListStatusesForRef
	// applySince, when true, makes ListIssues/ListPullRequests model GitHub's
	// inclusive `since` filter (provider.go:1591): rows strictly older than
	// `since` are dropped while the boundary row (UpdatedAt == since) is kept.
	// Default false leaves the existing fakes returning the full slice.
	applySince bool
}

func (f *fakeProvider) ListIssues(_ context.Context, _ registry.GitHubLink, since string) ([]githubapp.GitHubIssue, error) {
	if !f.applySince {
		return f.issues, nil
	}
	out := make([]githubapp.GitHubIssue, 0, len(f.issues))
	for _, gi := range f.issues {
		if since != "" && gi.UpdatedAt != "" && gi.UpdatedAt < since {
			continue
		}
		out = append(out, gi)
	}
	return out, nil
}
func (f *fakeProvider) ListChecksForRef(_ context.Context, _ registry.GitHubLink, ref string) ([]githubapp.GitHubCheck, error) {
	f.checkRefs = append(f.checkRefs, ref)
	return f.checks, nil
}
func (f *fakeProvider) ListStatusesForRef(_ context.Context, _ registry.GitHubLink, ref string) ([]githubapp.GitHubCheck, error) {
	f.statusRefs = append(f.statusRefs, ref)
	return f.statuses, nil
}
func (f *fakeProvider) ListPullRequests(_ context.Context, _ registry.GitHubLink, since string) ([]githubapp.GitHubPullRequest, error) {
	f.prSince = since
	if !f.applySince {
		return f.prs, nil
	}
	out := make([]githubapp.GitHubPullRequest, 0, len(f.prs))
	for _, gp := range f.prs {
		if since != "" && gp.UpdatedAt != "" && gp.UpdatedAt < since {
			continue
		}
		out = append(out, gp)
	}
	return out, nil
}
func (f *fakeProvider) ListPRReviews(context.Context, registry.GitHubLink, int) ([]githubapp.GitHubPRReview, error) {
	return f.prReviews, nil
}
func (f *fakeProvider) ListPRReviewComments(context.Context, registry.GitHubLink, int) ([]githubapp.GitHubPRReviewComment, error) {
	return f.prReviewCmts, nil
}

// TestPollResyncFullSyncsPullRequests covers the operator-repair semantics: a
// manual resync must re-list and re-materialize EVERY open PR, not just those
// updated since the incremental MAX(updated_at) watermark. A backlog that was
// upserted-but-never-materialized (older than the watermark — e.g. behind a
// recently-merged PR) would otherwise be skipped, which is exactly why a resync
// can run clean yet heal nothing.
func TestPollResyncFullSyncsPullRequests(t *testing.T) {
	store := &fakeStore{}
	// A stranded PR already in the projection: its updated_at sets the watermark,
	// so an incremental sync would filter it back out.
	if err := store.UpsertPullRequest(context.Background(), githubinbound.PullRequest{
		Namespace: "acme", Name: "site", Number: 40, State: "open",
		HeadSHA: "h40", BaseRef: "main", UpdatedAt: "2026-06-13T05:00:00Z",
	}); err != nil {
		t.Fatalf("seed pr: %v", err)
	}
	prov := &fakeProvider{prs: []githubapp.GitHubPullRequest{
		{Number: 40, State: "open", HeadSHA: "h40", BaseRef: "main", UpdatedAt: "2026-06-13T05:00:00Z"},
	}}
	var materialized []int
	p := githubinbound.NewPoller(prov, store).WithMaterializer(func(_ context.Context, _, _ string, n int) error {
		materialized = append(materialized, n)
		return nil
	})
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	if err := p.Resync(context.Background(), rec); err != nil {
		t.Fatalf("resync: %v", err)
	}
	if prov.prSince != "" {
		t.Errorf("resync listed PRs with since=%q; want \"\" (full re-sync, ignoring the watermark)", prov.prSince)
	}
	if len(materialized) != 1 || materialized[0] != 40 {
		t.Errorf("materialized = %v; want [40] (the stranded backlog re-materialized)", materialized)
	}
}

// TestPollSyncCallsBranchSync verifies the periodic Sync and the operator's
// Resync (which asks for the full one) run the injected
// branch-sync backstop, so a default branch that drifted from GitHub (a dropped
// push webhook) self-heals within a poll cycle.
func TestPollSyncCallsBranchSync(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeProvider{}
	var synced []string
	p := githubinbound.NewPoller(prov, store).WithBranchSync(func(_ context.Context, rec registry.Repo, full bool) error {
		synced = append(synced, fmt.Sprintf("%s full=%v", rec.QualifiedName(), full))
		return nil
	})
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}
	if _, err := p.Sync(context.Background(), rec); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if err := p.Resync(context.Background(), rec); err != nil {
		t.Fatalf("resync: %v", err)
	}
	if want := []string{"acme/site full=false", "acme/site full=true"}; !slices.Equal(synced, want) {
		t.Fatalf("branchSync calls = %v; want %v", synced, want)
	}
}

// TestSyncChecksForRefUpsertsCurrentState verifies the check backstop re-pulls
// GitHub's current check state for a ref and upserts it, so a tip left at a
// stale pending state (because GitHub dropped the completing check_run delivery)
// self-heals instead of blocking a land forever.
func TestSyncChecksForRefUpsertsCurrentState(t *testing.T) {
	store := &fakeStore{}
	// A stale in-progress row, exactly as a dropped completion webhook leaves it.
	if err := store.UpsertCheck(context.Background(), githubinbound.Check{
		Namespace: "acme", Name: "site", CommitSHA: "sha1", CheckName: "build-and-test",
		Kind: "check_run", Status: "in_progress", UpdatedAt: "2026-06-13T01:00:00Z",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	prov := &fakeProvider{checks: []githubapp.GitHubCheck{
		{ID: 1, CommitSHA: "sha1", CheckName: "build-and-test", Kind: "check_run",
			Status: "completed", Conclusion: "success", UpdatedAt: "2026-06-13T02:00:00Z"},
	}}
	p := githubinbound.NewPoller(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	if err := p.SyncChecksForRef(context.Background(), rec, "feature"); err != nil {
		t.Fatalf("sync checks: %v", err)
	}
	if len(prov.checkRefs) != 1 || prov.checkRefs[0] != "feature" {
		t.Fatalf("ListChecksForRef refs = %v; want [feature]", prov.checkRefs)
	}
	// The upsert must record the now-terminal success, superseding the stale row.
	got := store.checks[len(store.checks)-1]
	if got.CommitSHA != "sha1" || got.Status != "completed" || got.Conclusion != "success" {
		t.Fatalf("upserted check = %+v; want sha1 completed/success", got)
	}
}

// TestSyncChecksForRefReportsChangedCommits verifies the backstop names the
// commits whose checks it moved, so open review pages hear about a result a
// dropped webhook would have delivered, and stays quiet on a cycle that
// re-pulls the same state.
func TestSyncChecksForRefReportsChangedCommits(t *testing.T) {
	store := &fakeStore{}
	if err := store.UpsertCheck(context.Background(), githubinbound.Check{
		Namespace: "acme", Name: "site", CommitSHA: "sha1", CheckName: "build-and-test",
		Kind: "check_run", Status: "in_progress", UpdatedAt: "2026-06-13T01:00:00Z",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	prov := &fakeProvider{checks: []githubapp.GitHubCheck{
		{ID: 1, CommitSHA: "sha1", CheckName: "build-and-test", Kind: "check_run",
			Status: "completed", Conclusion: "success", UpdatedAt: "2026-06-13T02:00:00Z"},
	}}
	var reported [][]string
	p := githubinbound.NewPoller(prov, store).WithCheckChange(func(_ context.Context, _ registry.Repo, shas []string) {
		reported = append(reported, shas)
	})
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	for range 2 {
		if err := p.SyncChecksForRef(context.Background(), rec, "feature"); err != nil {
			t.Fatalf("sync checks: %v", err)
		}
	}
	if len(reported) != 1 || len(reported[0]) != 1 || reported[0][0] != "sha1" {
		t.Fatalf("reported = %v; want one report of [sha1]", reported)
	}
}

// TestSyncChecksForRefReconcilesStatuses verifies the backstop also re-pulls
// GitHub commit statuses, not just check-runs. A commit status left pending by a
// dropped completion delivery is invisible to the check-runs API, so without a
// statuses pass it would stay pending forever; the backstop must fetch and upsert
// current statuses so the stale row heals.
func TestSyncChecksForRefReconcilesStatuses(t *testing.T) {
	store := &fakeStore{}
	// A stale pending commit status, as a dropped terminal delivery leaves it.
	if err := store.UpsertCheck(context.Background(), githubinbound.Check{
		Namespace: "acme", Name: "site", CommitSHA: "sha1", CheckName: "ci/deploy",
		Kind: "status", Status: "in_progress", Conclusion: "pending", UpdatedAt: "2026-06-13T01:00:00Z",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	prov := &fakeProvider{statuses: []githubapp.GitHubCheck{
		{ID: 9, CommitSHA: "sha1", CheckName: "ci/deploy", Kind: "status",
			Status: "completed", Conclusion: "success", UpdatedAt: "2026-06-13T02:00:00Z"},
	}}
	p := githubinbound.NewPoller(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	if err := p.SyncChecksForRef(context.Background(), rec, "feature"); err != nil {
		t.Fatalf("sync checks: %v", err)
	}
	if len(prov.statusRefs) != 1 || prov.statusRefs[0] != "feature" {
		t.Fatalf("ListStatusesForRef refs = %v; want [feature]", prov.statusRefs)
	}
	got := store.checks[len(store.checks)-1]
	if got.Kind != "status" || got.CheckName != "ci/deploy" || got.Conclusion != "success" {
		t.Fatalf("upserted status = %+v; want ci/deploy status/success", got)
	}
}

// TestSyncChecksForRefPrunesOrphanedChecks verifies the backstop deletes a local
// row whose check_name GitHub no longer reports for the commit (a renamed or
// removed job). The upsert-by-(commit,name) path can only overwrite names GitHub
// still returns, so without a prune a stale pending row is a permanent phantom
// that pins the tip as forever-pending. The live check must survive.
func TestSyncChecksForRefPrunesOrphanedChecks(t *testing.T) {
	store := &fakeStore{}
	// Two rows on the same commit: one live check-run, and one orphan left pending
	// under a name GitHub no longer reports because the job was renamed.
	for _, c := range []githubinbound.Check{
		{Namespace: "acme", Name: "site", CommitSHA: "sha1", CheckName: "build-and-test", Kind: "check_run", Status: "in_progress", UpdatedAt: "2026-06-13T01:00:00Z"},
		{Namespace: "acme", Name: "site", CommitSHA: "sha1", CheckName: "old-integration", Kind: "check_run", Status: "in_progress", UpdatedAt: "2026-06-13T01:00:00Z"},
	} {
		if err := store.UpsertCheck(context.Background(), c); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	prov := &fakeProvider{checks: []githubapp.GitHubCheck{
		{ID: 1, CommitSHA: "sha1", CheckName: "build-and-test", Kind: "check_run",
			Status: "completed", Conclusion: "success", UpdatedAt: "2026-06-13T02:00:00Z"},
	}}
	p := githubinbound.NewPoller(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	if err := p.SyncChecksForRef(context.Background(), rec, "feature"); err != nil {
		t.Fatalf("sync checks: %v", err)
	}
	var liveKept, orphanKept bool
	for _, c := range store.checks {
		switch c.CheckName {
		case "old-integration":
			orphanKept = true
		case "build-and-test":
			liveKept = true
		}
	}
	if orphanKept {
		t.Errorf("orphaned check row not pruned; store=%+v", store.checks)
	}
	if !liveKept {
		t.Errorf("live check row wrongly pruned; store=%+v", store.checks)
	}
}

// TestSyncPullRequestsBestEffortMaterialize asserts one PR's materialize failure
// does not abort the rest of the batch — a single unprocessable PR must not
// strand its siblings.
func TestSyncPullRequestsBestEffortMaterialize(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeProvider{prs: []githubapp.GitHubPullRequest{
		{Number: 1, State: "open", UpdatedAt: "2026-06-13T01:00:00Z"},
		{Number: 2, State: "open", UpdatedAt: "2026-06-13T02:00:00Z"},
	}}
	var seen []int
	p := githubinbound.NewPoller(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	p.WithMaterializer(func(_ context.Context, _, _ string, n int) error {
		seen = append(seen, n)
		if n == 1 {
			return errors.New("boom")
		}
		return nil
	})
	_, err := p.SyncPullRequests(context.Background(), rec)
	if err != nil {
		t.Fatalf("sync returned %v; want nil (a per-PR materialize failure is best-effort)", err)
	}
	if len(seen) != 2 {
		t.Errorf("materialize attempts = %v; want both PRs attempted despite #1 failing", seen)
	}
}

// TestSyncPullRequestsQuietRepoReportsNoActivity proves the change-signal fix:
// a repo whose only PR sits exactly at the watermark (UpdatedAt == since) is
// re-listed by GitHub's inclusive `since` filter and re-upserted every cycle,
// but that boundary re-list is NOT recent activity. SyncPullRequests must count
// it as changed==0 so the reconcile scheduler backs the quiet repo off instead
// of pinning it to the floor forever.
func TestSyncPullRequestsQuietRepoReportsNoActivity(t *testing.T) {
	store := &fakeStore{}
	if err := store.UpsertPullRequest(context.Background(), githubinbound.PullRequest{
		Namespace: "acme", Name: "site", Number: 12, State: "open",
		HeadSHA: "abc", BaseRef: "main", UpdatedAt: "2026-06-13T05:00:00Z",
	}); err != nil {
		t.Fatalf("seed pr: %v", err)
	}
	prov := &fakeProvider{applySince: true, prs: []githubapp.GitHubPullRequest{
		{Number: 12, State: "open", HeadSHA: "abc", BaseRef: "main", UpdatedAt: "2026-06-13T05:00:00Z"},
	}}
	p := githubinbound.NewPoller(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	changed, err := p.SyncPullRequests(context.Background(), rec)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if changed != 0 {
		t.Fatalf("SyncPullRequests changed = %d; want 0 (boundary PR re-listed but not newer than the watermark)", changed)
	}
}

func TestPollBackfillsIssues(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeProvider{issues: []githubapp.GitHubIssue{
		{Number: 7, ID: 1001, Title: "Bug", State: "open", UpdatedAt: "2026-06-13T01:00:00Z"},
	}}
	p := githubinbound.NewPoller(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9, MirrorEnabled: true}}

	if n, err := p.SyncIssues(context.Background(), rec); err != nil {
		t.Fatalf("sync: %v", err)
	} else if n != 1 {
		t.Fatalf("SyncIssues changed = %d; want 1 (one issue upserted)", n)
	}
	if len(store.issues) != 1 || store.issues[0].Namespace != "acme" || store.issues[0].Number != 7 {
		t.Fatalf("issues not backfilled: %+v", store.issues)
	}
}

func TestPollBackfillsPullRequests(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeProvider{prs: []githubapp.GitHubPullRequest{
		{Number: 12, ID: 9001, Title: "Add widget", State: "open", HeadSHA: "abc123", BaseRef: "main", UpdatedAt: "2026-06-13T01:00:00Z",
			AuthorLogin: "hubot", AuthorID: 2,
			RequestedReviewers: []githubapp.GitHubUserRef{{ID: 583231, Login: "octocat"}, {}}},
	}}
	var materialized []int
	p := githubinbound.NewPoller(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}
	p.WithMaterializer(func(_ context.Context, _, _ string, n int) error { materialized = append(materialized, n); return nil })
	if n, err := p.SyncPullRequests(context.Background(), rec); err != nil {
		t.Fatalf("sync: %v", err)
	} else if n != 1 {
		t.Fatalf("SyncPullRequests changed = %d; want 1 (one PR upserted)", n)
	}
	if len(store.pullRequests) != 1 || store.pullRequests[0].Number != 12 || len(materialized) != 1 {
		t.Fatalf("prs=%+v materialized=%v", store.pullRequests, materialized)
	}
	if store.pullRequests[0].Namespace != "acme" || store.pullRequests[0].HeadSHA != "abc123" ||
		store.pullRequests[0].AuthorLogin != "hubot" || store.pullRequests[0].AuthorID != 2 {
		t.Fatalf("pr mismapped: %+v", store.pullRequests[0])
	}
	// The backstop carries requested reviewers like the webhook does; an
	// entry naming no one is dropped.
	if got := store.pullRequests[0].RequestedReviewers; len(got) != 1 || got[0] != (githubinbound.PRReviewer{ID: 583231, Login: "octocat"}) {
		t.Fatalf("requested reviewers = %+v; want [octocat 583231]", got)
	}
}

func TestPollerSyncRunsIssuesAndPullRequests(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeProvider{
		issues: []githubapp.GitHubIssue{{Number: 7, ID: 1001, Title: "Bug", State: "open", UpdatedAt: "2026-06-13T01:00:00Z"}},
		prs:    []githubapp.GitHubPullRequest{{Number: 12, ID: 9001, Title: "Add widget", State: "open", HeadSHA: "abc123", BaseRef: "main", UpdatedAt: "2026-06-13T01:00:00Z"}},
	}
	var materialized []int
	p := githubinbound.NewPoller(prov, store).WithMaterializer(
		func(_ context.Context, _, _ string, n int) error { materialized = append(materialized, n); return nil })
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	changed, err := p.Sync(context.Background(), rec)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if changed != 2 {
		t.Fatalf("Sync changed = %d; want 2 (one issue + one PR upserted)", changed)
	}
	if len(store.issues) != 1 || store.issues[0].Number != 7 {
		t.Fatalf("issues not synced: %+v", store.issues)
	}
	if len(store.pullRequests) != 1 || store.pullRequests[0].Number != 12 {
		t.Fatalf("pull requests not synced: %+v", store.pullRequests)
	}
	if len(materialized) != 1 {
		t.Fatalf("poller materializer not used by Sync: %v", materialized)
	}
}

// TestPollResyncSyncsIssuesAndPullRequests covers the admin resync path: it must
// re-pull BOTH issues and pull requests (the endpoint historically synced only
// issues, so PRs on a drifted repo never recovered without a delete + re-import).
func TestPollResyncSyncsIssuesAndPullRequests(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeProvider{
		issues: []githubapp.GitHubIssue{
			{Number: 7, ID: 1001, Title: "Bug", State: "open", UpdatedAt: "2026-06-13T01:00:00Z"},
		},
		prs: []githubapp.GitHubPullRequest{
			{Number: 12, ID: 9001, Title: "Add widget", State: "open", HeadSHA: "abc123", BaseRef: "main", UpdatedAt: "2026-06-13T01:00:00Z"},
		},
	}
	p := githubinbound.NewPoller(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	if err := p.Resync(context.Background(), rec); err != nil {
		t.Fatalf("resync: %v", err)
	}
	if len(store.issues) != 1 || store.issues[0].Number != 7 {
		t.Fatalf("issues not resynced: %+v", store.issues)
	}
	if len(store.pullRequests) != 1 || store.pullRequests[0].Number != 12 {
		t.Fatalf("pull requests not resynced: %+v", store.pullRequests)
	}
}

func TestSyncPullRequestsNilMaterialize(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeProvider{prs: []githubapp.GitHubPullRequest{
		{Number: 5, ID: 50, State: "open", UpdatedAt: "2026-06-13T01:00:00Z"},
	}}
	p := githubinbound.NewPoller(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}
	if _, err := p.SyncPullRequests(context.Background(), rec); err != nil {
		t.Fatalf("sync with nil materialize: %v", err)
	}
	if len(store.pullRequests) != 1 {
		t.Fatalf("pr not upserted: %+v", store.pullRequests)
	}
}

// sinceRecorder is a fakeProvider that records each ListIssues since.
type sinceRecorder struct {
	*fakeProvider
	sinces []string
}

func (r *sinceRecorder) ListIssues(ctx context.Context, link registry.GitHubLink, since string) ([]githubapp.GitHubIssue, error) {
	r.sinces = append(r.sinces, since)
	return r.fakeProvider.ListIssues(ctx, link, since)
}

// Labels stored before label colors were kept stayed grey: the incremental
// sync lists only issues GitHub changed since the newest one stored. A
// sync lists every issue while a stored label has no color, which stores
// the colors; later syncs are incremental again.
func TestSyncIssuesFillsMissingLabelColors(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	store := githubinbound.NewPostgresStore(sqlDB)
	old := githubinbound.Issue{Namespace: "acme", Name: "site", Number: 3, GitHubID: 33, Title: "Old", State: "open",
		Labels: []githubinbound.Label{{Name: "later"}}, CreatedAt: "2026-06-01T00:00:00Z", UpdatedAt: "2026-06-01T00:00:00Z"}
	recent := githubinbound.Issue{Namespace: "acme", Name: "site", Number: 9, GitHubID: 99, Title: "Recent", State: "open",
		Labels: []githubinbound.Label{{Name: "bug", Color: "d73a4a"}}, CreatedAt: "2026-06-10T00:00:00Z", UpdatedAt: "2026-06-10T00:00:00Z"}
	for _, in := range []githubinbound.Issue{old, recent} {
		if err := store.UpsertIssue(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	prov := &sinceRecorder{fakeProvider: &fakeProvider{applySince: true, issues: []githubapp.GitHubIssue{
		{Number: 3, ID: 33, Title: "Old", State: "open", Labels: []githubapp.GitHubLabel{{Name: "later", Color: "fbca04"}},
			CreatedAt: "2026-06-01T00:00:00Z", UpdatedAt: "2026-06-01T00:00:00Z"},
		{Number: 9, ID: 99, Title: "Recent", State: "open", Labels: []githubapp.GitHubLabel{{Name: "bug", Color: "d73a4a"}},
			CreatedAt: "2026-06-10T00:00:00Z", UpdatedAt: "2026-06-10T00:00:00Z"},
	}}}
	p := githubinbound.NewPoller(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}
	for range 2 {
		if _, err := p.SyncIssues(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	if len(prov.sinces) != 2 || prov.sinces[0] != "" || prov.sinces[1] != "2026-06-10T00:00:00Z" {
		t.Errorf("sync sinces = %q; want a full sync, then the watermark", prov.sinces)
	}
	got, _, err := store.GetIssue(ctx, "acme", "site", 3)
	if err != nil || len(got.Labels) != 1 || got.Labels[0].Color != "fbca04" {
		t.Errorf("old issue labels = %+v, %v; want later with its color", got.Labels, err)
	}
	if missing, err := store.IssueLabelsMissingColor(ctx, "acme", "site"); err != nil || missing {
		t.Errorf("missing colors after the sync = %v, %v", missing, err)
	}
}

// A sync that lists every issue only to fill in label colors is not
// activity: it counts only issues GitHub updated past the stored watermark,
// so the reconcile scheduler still backs off a quiet repo. That holds when
// the legacy row never refreshes (GitHub no longer lists it), which keeps
// every sync a full one.
func TestSyncIssuesLabelColorFillIsNotActivity(t *testing.T) {
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}
	recentGH := githubapp.GitHubIssue{Number: 9, ID: 99, Title: "Recent", State: "open", Labels: []githubapp.GitHubLabel{{Name: "bug", Color: "d73a4a"}},
		CreatedAt: "2026-06-10T00:00:00Z", UpdatedAt: "2026-06-10T00:00:00Z"}
	seed := func(t *testing.T) *githubinbound.PostgresStore {
		t.Helper()
		sqlDB := dbtest.Open(t)
		seedRepo(t, db.New(sqlDB))
		store := githubinbound.NewPostgresStore(sqlDB)
		for _, in := range []githubinbound.Issue{
			{Namespace: "acme", Name: "site", Number: 3, GitHubID: 33, Title: "Old", State: "open",
				Labels: []githubinbound.Label{{Name: "later"}}, CreatedAt: "2026-06-01T00:00:00Z", UpdatedAt: "2026-06-01T00:00:00Z"},
			{Namespace: "acme", Name: "site", Number: 9, GitHubID: 99, Title: "Recent", State: "open",
				Labels: []githubinbound.Label{{Name: "bug", Color: "d73a4a"}}, CreatedAt: "2026-06-10T00:00:00Z", UpdatedAt: "2026-06-10T00:00:00Z"},
		} {
			if err := store.UpsertIssue(context.Background(), in); err != nil {
				t.Fatal(err)
			}
		}
		return store
	}

	t.Run("listed legacy row", func(t *testing.T) {
		ctx := context.Background()
		store := seed(t)
		prov := &sinceRecorder{fakeProvider: &fakeProvider{applySince: true, issues: []githubapp.GitHubIssue{
			{Number: 3, ID: 33, Title: "Old", State: "open", Labels: []githubapp.GitHubLabel{{Name: "later", Color: "fbca04"}},
				CreatedAt: "2026-06-01T00:00:00Z", UpdatedAt: "2026-06-01T00:00:00Z"},
			recentGH,
		}}}
		changed, err := githubinbound.NewPoller(prov, store).SyncIssues(ctx, rec)
		if err != nil {
			t.Fatal(err)
		}
		if changed != 0 {
			t.Errorf("changed = %d; want 0, nothing is past the watermark", changed)
		}
		if len(prov.sinces) != 1 || prov.sinces[0] != "" {
			t.Errorf("sync sinces = %q; want one full list", prov.sinces)
		}
	})

	t.Run("unlisted legacy row", func(t *testing.T) {
		ctx := context.Background()
		store := seed(t)
		prov := &sinceRecorder{fakeProvider: &fakeProvider{applySince: true, issues: []githubapp.GitHubIssue{recentGH}}}
		p := githubinbound.NewPoller(prov, store)
		for i := range 2 {
			changed, err := p.SyncIssues(ctx, rec)
			if err != nil {
				t.Fatal(err)
			}
			if changed != 0 {
				t.Errorf("sync %d changed = %d; want 0", i+1, changed)
			}
		}
		if len(prov.sinces) != 2 || prov.sinces[0] != "" || prov.sinces[1] != "" {
			t.Errorf("sync sinces = %q; want two full lists while the legacy row stays", prov.sinces)
		}
	})
}
