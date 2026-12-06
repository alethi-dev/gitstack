package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/snaptest"
)

// These tests pin what the review read paths of the dashboard, queue, nav
// search, history, code browse and repo home compute from one fixture repo
// with review state in every shape, and how many git processes they cost,
// so moving those reads behind the gitserver boundary changes neither.
// Regenerate the golden files (testdata/snapshots) with -update only for
// an intended change.

// characterizeNow is the clock the evaluations run at, so relative ages in
// queue items stay fixed.
var characterizeNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

func characterizeServer(t *testing.T) (*Server, reviewfixture.Repo, string) {
	t.Helper()
	// Every test builds the same repo under the same name; start each from
	// cold caches so its git cost is its own.
	repoFactsCache.mu.Lock()
	repoFactsCache.entries, repoFactsCache.order, repoFactsCache.bytes = map[gitserver.RepoID]repoFactsEntry{}, nil, 0
	repoFactsCache.mu.Unlock()
	navReviewIndexCache.mu.Lock()
	navReviewIndexCache.entries, navReviewIndexCache.order = map[string]fingerprintEntry[[]navReviewEntry]{}, nil
	navReviewIndexCache.mu.Unlock()
	root := repocachetest.Root(t)
	fx := reviewfixture.Build(t, root)
	sqlDB := dbtest.Open(t)
	us := users.NewSQLiteStore(sqlDB)
	// The registry names the fixture repo to the git side by its id.
	repos := registry.NewSQLiteStore(sqlDB)
	if err := repos.Create(context.Background(), fx.Rec); err != nil {
		t.Fatal(err)
	}
	for ulid, handle := range map[string]string{
		reviewfixture.Owner:    reviewfixture.OwnerHandle,
		reviewfixture.Writer:   reviewfixture.WriterHandle,
		reviewfixture.Reviewer: reviewfixture.ReviewerHandle,
	} {
		if err := us.Add(context.Background(), users.User{ULID: ulid, Handle: handle, DisplayName: strings.ToUpper(handle), CreatedAt: "2026-05-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	return &Server{opts: Options{RepoRoot: root, Users: us, Repos: repos}}, fx, root
}

func characterizeViewers() map[string]*users.User {
	return map[string]*users.User{
		"owner":     {ULID: reviewfixture.Owner, Handle: reviewfixture.OwnerHandle},
		"writer":    {ULID: reviewfixture.Writer, Handle: reviewfixture.WriterHandle},
		"reviewer":  {ULID: reviewfixture.Reviewer, Handle: reviewfixture.ReviewerHandle},
		"anonymous": nil,
	}
}

// TestCharacterizeDashboardReads pins the dashboard's repo facts, each
// viewer's queue items and stack chips, and the repo home's approval
// verdicts.
func TestCharacterizeDashboardReads(t *testing.T) {
	s, fx, _ := characterizeServer(t)
	ctx := context.Background()
	recs := []registry.Repo{fx.Rec}
	got := map[string]any{}
	got["facts"] = s.loadRepoFactsAll(ctx, recs)
	states := s.loadDashboardStates(ctx, nil, recs)
	st, ok := states[fx.Rec.QualifiedName()]
	if !ok {
		t.Fatal("no dashboard state for the fixture repo")
	}
	got["lgtm"] = st.LGTM
	for name, viewer := range characterizeViewers() {
		items, stacks := evaluateDashboardRepo(viewer, st, s.stateHandles(t.Context(), dashboardRepoState{}), characterizeNow)
		sortQueue(items)
		got["queue/"+name] = items
		got["stacks/"+name] = stacks
	}
	agg, err := LoadOpenReviewsByBranch(ctx, s.reviews(), fx.Rec.RepoID())
	if err != nil {
		t.Fatal(err)
	}
	got["open_by_branch"] = agg
	got["repo_home_approvals"] = s.loadRepoHomeReviews(ctx, &fx.Rec, agg).approvals
	compareGolden(t, "characterize_dashboard.json", got)
}

// TestCharacterizeDashboardGitCost pins the git processes behind the
// dashboard's per-repo state: cold, then warm from the facts and LGTM
// caches.
func TestCharacterizeDashboardGitCost(t *testing.T) {
	s, fx, _ := characterizeServer(t)
	ctx := context.Background()
	count := fixtures.CountGit(t, fx.Rec.ID, fx.Bare)
	recs := []registry.Repo{fx.Rec}
	s.loadDashboardStates(ctx, nil, recs)
	cold := count()
	s.loadDashboardStates(ctx, nil, recs)
	warm := count()
	assertGitCost(t, "cold", cold, 28)
	// Warm, the facts' fingerprint is their one for-each-ref, with the
	// records' version from Postgres joined to it.
	assertGitCost(t, "warm", warm, 3)
}

// TestCharacterizeNavSearchReviews pins review search results (id, landed
// commit, title and description matches) and the commit search's review
// links.
func TestCharacterizeNavSearchReviews(t *testing.T) {
	s, fx, _ := characterizeServer(t)
	ctx := context.Background()
	viewer := characterizeViewers()["owner"]
	got := map[string]any{}
	for _, q := range []string{"R1", "r", "shout", "paragraph", "landed", fx.Commits["main"][:8], "lib", "nothing-matches"} {
		got["reviews/"+q] = s.navSearchReviews(ctx, viewer, navSearchParams{Query: q, Repo: &fx.Rec})
	}
	for _, prefix := range []string{fx.Commits["main"][:7], fx.Commits["c4"][:7]} {
		got["commits/"+prefix] = s.navSearchCommits(ctx, &fx.Rec, prefix)
	}
	compareGolden(t, "characterize_nav_search.json", got)
}

// TestCharacterizeNavSearchGitCost pins one search's git processes once
// the review index is warm.
func TestCharacterizeNavSearchGitCost(t *testing.T) {
	s, fx, _ := characterizeServer(t)
	ctx := context.Background()
	viewer := characterizeViewers()["owner"]
	count := fixtures.CountGit(t, fx.Rec.ID, fx.Bare)
	s.navSearchReviews(ctx, viewer, navSearchParams{Query: "shout", Repo: &fx.Rec})
	cold := count()
	s.navSearchReviews(ctx, viewer, navSearchParams{Query: "lib", Repo: &fx.Rec})
	warm := count()
	assertGitCost(t, "cold", cold, 7)
	assertGitCost(t, "warm", warm, 1)
}

// TestCharacterizeHistoryReviewLookups pins the landed-review lookups of
// the history page, commit detail and the code browser's last-change bar,
// and the branch stack the branch and uncovered pages render.
func TestCharacterizeHistoryReviewLookups(t *testing.T) {
	s, fx, _ := characterizeServer(t)
	ctx := context.Background()
	got := map[string]any{}
	landed, err := historyLanded(ctx, s.reviews(), fx.Rec.RepoID(), "main")
	if err != nil {
		t.Fatal(err)
	}
	got["history_landed"] = landed
	onto, err := landedOntoBranches(ctx, s.reviews(), fx.Rec.RepoID())
	if err != nil {
		t.Fatal(err)
	}
	got["landed_onto"] = onto
	for _, name := range []string{"main", "c4", "c1"} {
		cl, err := s.commitLanded(ctx, fx.Rec.Namespace, fx.Rec.Name, fx.Commits[name], "main")
		if err != nil {
			t.Fatal(err)
		}
		if cl != nil {
			cl.When = ""
		}
		got["commit_landed/"+name] = cl
	}
	for _, p := range []string{"README.md", "solo.txt"} {
		rev := "main"
		if p == "solo.txt" {
			rev = "solo"
		}
		lc := s.codeLastChange(ctx, fx.Rec.Namespace, fx.Rec.Name, rev, fx.Commits[map[string]string{"main": "main", "solo": "c4"}[rev]], p)
		if lc != nil {
			lc.When = ""
		}
		got["last_change/"+p] = lc
	}
	for _, branch := range []string{"stack", "solo", "landed-top", "missing"} {
		bs, err := LoadBranchStack(ctx, s.reviews(), s.diffs(), fx.Rec.RepoID(), branch)
		if err != nil {
			got["branch_stack/"+branch] = err.Error()
			continue
		}
		got["branch_stack/"+branch] = bs
	}
	uncovered, stacked, err := repoHomeUncoveredByBranch(ctx, s.loadRepoHomeReviews(ctx, &fx.Rec, nil), []string{"landed-top", "main", "solo", "stack"})
	if err != nil {
		t.Fatal(err)
	}
	got["repo_home_uncovered"] = uncovered
	got["repo_home_stacked"] = stacked
	compareGolden(t, "characterize_history.json", got)
}

func assertGitCost(t *testing.T, name string, got []string, max int) {
	t.Helper()
	t.Logf("%s: %d git processes", name, len(got))
	if len(got) > max {
		t.Errorf("%s: %d git processes; want at most %d:\n%s", name, len(got), max, strings.Join(got, "\n"))
	}
}

func compareGolden(t *testing.T, name string, v any) {
	t.Helper()
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	snaptest.AssertSnapshot(t, append(body, '\n'), name)
}
