package demoseed_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestSeedMaterializesStack verifies that Seed:
//  1. Creates the demo/acme-pay registry entry.
//  2. Writes exactly 3 open reviews on branch add-auth, ordered bottom-up.
//  3. Writes the feature branch ref.
//  4. Is idempotent (second call returns nil and doesn't duplicate reviews).
func TestSeedMaterializesStack(t *testing.T) {
	onCore(t)
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoRoot := t.TempDir()

	us := users.NewSQLiteStore(sqlDB)
	rs := registry.NewSQLiteStore(sqlDB)

	d := gitDeps(repoRoot, demoseed.Deps{Users: us, Repos: rs})

	// --- First Seed call ---
	if err := demoseed.Seed(ctx, d); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	// Registry should contain the repo.
	if _, ok := rs.Get(ctx, demoseed.Namespace, demoseed.Name); !ok {
		t.Fatalf("expected repo %s/%s in registry after Seed", demoseed.Namespace, demoseed.Name)
	}

	// Derive bare path to interrogate git refs.
	bare := demoBare(t, rs)

	// Should have exactly 3 open reviews on the feature branch.
	reviews, err := storetest.ListReviews(ctx, bare, store.Filter{
		Repo:   demoseed.Namespace + "/" + demoseed.Name,
		Branch: demoseed.Branch,
		Status: store.StatusOpen,
	})
	if err != nil {
		t.Fatalf("ListReviews: %v", err)
	}
	if len(reviews) != 3 {
		t.Fatalf("expected 3 reviews, got %d", len(reviews))
	}

	// Verify ordering: positions 1, 2, 3 bottom-up.
	for i, r := range reviews {
		if r.PositionInStack != i+1 {
			t.Errorf("reviews[%d].PositionInStack = %d, want %d", i, r.PositionInStack, i+1)
		}
		if r.Status != store.StatusOpen {
			t.Errorf("reviews[%d].Status = %q, want open", i, r.Status)
		}
		if len(r.Patchsets) != 1 {
			t.Errorf("reviews[%d] has %d patchsets, want 1", i, len(r.Patchsets))
		}
		if r.AuthorULID != demoseed.AuthorULID {
			t.Errorf("reviews[%d].AuthorULID = %q, want %q", i, r.AuthorULID, demoseed.AuthorULID)
		}
	}

	// Feature branch ref must exist and point at a real commit.
	branchRef := "refs/heads/" + demoseed.Branch
	tipSHA := gitRevParse(t, bare, branchRef)
	if len(tipSHA) != 40 {
		t.Errorf("branch tip SHA %q is not 40 chars", tipSHA)
	}

	// The feature branch tip must match the last review's patchset tip.
	lastReview := reviews[len(reviews)-1]
	lastTip := lastReview.Patchsets[0].TipSHA
	if tipSHA != lastTip {
		t.Errorf("branch tip %s != last review tip %s", tipSHA, lastTip)
	}

	// Spot-check that the seeded branch tip tree contains the expected slice files.
	for _, f := range []string{"auth/user.go", "auth/hash.go", "auth/login.go", "ui/login.go"} {
		out, err := exec.Command("git", "--git-dir", bare, "cat-file", "-e", tipSHA+":"+f).CombinedOutput()
		if err != nil {
			t.Errorf("%s not found in branch tip tree: %v\n%s", f, err, out)
		}
	}

	// --- Conversation assertions (A3) ---
	aggDeps := aggregate.Deps{
		RepoRoot: repoRoot,
		Users:    us,
		Repos:    rs,
	}
	assertConversation(t, ctx, aggDeps, reviews)

	// --- Idempotency: second Seed call must return nil ---
	if err := demoseed.Seed(ctx, d); err != nil {
		t.Fatalf("second Seed call: %v", err)
	}

	// Still exactly 3 reviews after idempotent call.
	reviews2, err := storetest.ListReviews(ctx, bare, store.Filter{
		Repo:   demoseed.Namespace + "/" + demoseed.Name,
		Branch: demoseed.Branch,
		Status: store.StatusOpen,
	})
	if err != nil {
		t.Fatalf("ListReviews after second Seed: %v", err)
	}
	if len(reviews2) != 3 {
		t.Fatalf("after second Seed: expected 3 reviews, got %d", len(reviews2))
	}
}

// TestSeedMaterializesPullRequest verifies that, when a DB handle is supplied,
// Seed also seeds the fake open PR #7: a configured GitHubLink, the
// gh_pull_requests projection (pointed at a synthetic review), the gh-pr/7
// branch ref, and an Origin=github-pr review on that branch.
func TestSeedMaterializesPullRequest(t *testing.T) {
	onCore(t)
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoRoot := t.TempDir()

	us := users.NewSQLiteStore(sqlDB)
	rs := registry.NewSQLiteStore(sqlDB)

	d := gitDeps(repoRoot, demoseed.Deps{Users: us, Repos: rs, DB: sqlDB})
	if err := demoseed.Seed(ctx, d); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	bare := demoBare(t, rs)

	// The demo repo must now carry a configured GitHubLink (Configured() true).
	rec, ok := rs.Get(ctx, demoseed.Namespace, demoseed.Name)
	if !ok {
		t.Fatalf("repo missing after Seed")
	}
	if !rec.GitHubLink.Configured() {
		t.Fatalf("GitHubLink not configured: %+v", rec.GitHubLink)
	}

	// The PR projection must exist and point at a materialized review.
	ghStore := githubinbound.NewSQLiteStore(sqlDB)
	pr, ok, err := ghStore.GetPullRequest(ctx, demoseed.Namespace, demoseed.Name, 7)
	if err != nil {
		t.Fatalf("GetPullRequest: %v", err)
	}
	if !ok {
		t.Fatalf("PR #7 not found")
	}
	if pr.ReviewID == "" {
		t.Fatalf("PR #7 has no synthetic review id (not materialized)")
	}
	if pr.State != "open" {
		t.Errorf("PR #7 state = %q, want open", pr.State)
	}

	// Conversation comments and one formal review must be projected.
	comments, err := ghStore.ListComments(ctx, demoseed.Namespace, demoseed.Name, 7)
	if err != nil {
		t.Fatalf("ListComments: %v", err)
	}
	if len(comments) != 2 {
		t.Errorf("PR #7 comments = %d, want 2", len(comments))
	}
	prReviews, err := ghStore.ListPRReviews(ctx, demoseed.Namespace, demoseed.Name, 7)
	if err != nil {
		t.Fatalf("ListPRReviews: %v", err)
	}
	if len(prReviews) != 1 {
		t.Errorf("PR #7 reviews = %d, want 1", len(prReviews))
	}

	// The gh-pr/7 branch ref must exist.
	branchTip := gitRevParse(t, bare, "refs/heads/gh-pr/7")
	if len(branchTip) != 40 {
		t.Errorf("gh-pr/7 tip %q is not a 40-char SHA", branchTip)
	}

	// The synthetic review must exist on that branch, flagged Origin=github-pr.
	revs, err := storetest.ListReviews(ctx, bare, store.Filter{
		Repo:   demoseed.Namespace + "/" + demoseed.Name,
		Branch: "gh-pr/7",
	})
	if err != nil {
		t.Fatalf("ListReviews(gh-pr/7): %v", err)
	}
	if len(revs) != 1 {
		t.Fatalf("gh-pr/7 reviews = %d, want 1", len(revs))
	}
	rev := revs[0]
	if rev.Origin != githubinbound.OriginGitHubPR {
		t.Errorf("review Origin = %q, want %q", rev.Origin, githubinbound.OriginGitHubPR)
	}
	if rev.ReviewID != pr.ReviewID {
		t.Errorf("review id %q != projection pointer %q", rev.ReviewID, pr.ReviewID)
	}
	if rev.AuthorULID != refs.SystemULID {
		t.Errorf("review author %q, want SystemULID %q", rev.AuthorULID, refs.SystemULID)
	}
	if len(rev.Patchsets) != 1 {
		t.Errorf("review patchsets = %d, want 1", len(rev.Patchsets))
	}

	// Idempotency: a second Seed call (repo already exists) is a no-op.
	if err := demoseed.Seed(ctx, d); err != nil {
		t.Fatalf("second Seed: %v", err)
	}
	revs2, err := storetest.ListReviews(ctx, bare, store.Filter{
		Repo:   demoseed.Namespace + "/" + demoseed.Name,
		Branch: "gh-pr/7",
	})
	if err != nil {
		t.Fatalf("ListReviews after second Seed: %v", err)
	}
	if len(revs2) != 1 {
		t.Errorf("after second Seed: gh-pr/7 reviews = %d, want 1", len(revs2))
	}
}

// TestSeedHealsThePullRequestPusher: a demo repo seeded before pull request
// pushers were recorded (its PR review's patchset names no GitHub account,
// and the projection row has no author id) reads "unknown pusher", so no
// LGTM counts on it. Seed, which otherwise leaves an existing repo alone,
// names the PR's author as the pusher of its head, and a later Seed
// changes nothing.
func TestSeedHealsThePullRequestPusher(t *testing.T) {
	onCore(t)
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	rs := registry.NewSQLiteStore(sqlDB)
	d := gitDeps(t.TempDir(), demoseed.Deps{Users: users.NewSQLiteStore(sqlDB), Repos: rs, DB: sqlDB})
	if err := demoseed.Seed(ctx, d); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	bare := demoBare(t, rs)
	gh := githubinbound.NewSQLiteStore(sqlDB)
	pr, ok, err := gh.GetPullRequest(ctx, demoseed.Namespace, demoseed.Name, 7)
	if err != nil || !ok {
		t.Fatalf("GetPullRequest: ok=%v err=%v", ok, err)
	}
	load := func() (*store.Review, string) {
		t.Helper()
		rev, version, err := storetest.LoadReview(ctx, bare, pr.ReviewID)
		if err != nil {
			t.Fatalf("load %s: %v", pr.ReviewID, err)
		}
		return rev, version
	}

	// The old shape: no pusher on the patchset, no author id anywhere.
	pr.AuthorID = 0
	if err := gh.UpsertPullRequest(ctx, pr); err != nil {
		t.Fatalf("UpsertPullRequest: %v", err)
	}
	if err := storetest.Mutate(ctx, bare, pr.ReviewID, func(rec *store.Review) error {
		rec.Patchsets[0].PushedByGitHubID = 0
		rec.OriginAuthorID = 0
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}
	if rev, _ := load(); !policy.UnknownPusher(rev) {
		t.Fatalf("old shape: UnknownPusher = false; want true (%+v)", rev.Patchsets)
	}

	if err := demoseed.Seed(ctx, d); err != nil {
		t.Fatalf("second Seed: %v", err)
	}
	rev, version := load()
	if got := rev.Patchsets[0].PushedByGitHubID; got != 9_000_007 {
		t.Errorf("patchset 1 pushed by GitHub %d; want 9000007", got)
	}
	if rev.OriginAuthorID != 9_000_007 {
		t.Errorf("OriginAuthorID = %d; want 9000007", rev.OriginAuthorID)
	}
	if policy.UnknownPusher(rev) {
		t.Errorf("after Seed: UnknownPusher = true")
	}

	if err := demoseed.Seed(ctx, d); err != nil {
		t.Fatalf("third Seed: %v", err)
	}
	if _, again := load(); again != version {
		t.Errorf("third Seed changed the review: version %q -> %q", version, again)
	}
}

// TestReseedRebuildsExistingRepo verifies Reseed tears down and rebuilds the
// demo even though it already exists (where Seed no-ops), exercising the full
// DB-backed path including the seeded PR. The registry delete cascades the
// demo's inbound rows and the deterministic seed rebuilds an identical repo, so
// the second materialization succeeds: still three open reviews and the PR is
// present again.
func TestReseedRebuildsExistingRepo(t *testing.T) {
	onCore(t)
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoRoot := t.TempDir()
	us := users.NewSQLiteStore(sqlDB)
	rs := registry.NewSQLiteStore(sqlDB)
	d := gitDeps(repoRoot, demoseed.Deps{Users: us, Repos: rs, DB: sqlDB})

	if err := demoseed.Seed(ctx, d); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	oldBare := demoBare(t, rs)
	oldRec, _ := rs.Get(ctx, demoseed.Namespace, demoseed.Name)
	oldID := oldRec.ID

	// Seed is now a no-op; Reseed must rebuild regardless.
	if err := demoseed.Reseed(ctx, d); err != nil {
		t.Fatalf("Reseed: %v", err)
	}
	if _, ok := rs.Get(ctx, demoseed.Namespace, demoseed.Name); !ok {
		t.Fatal("repo missing after Reseed")
	}

	// The rebuilt repo is a new repo under the same name: a new id, a fresh
	// folder, and the old one deleted in the truth.
	bare := demoBare(t, rs)
	if bare == oldBare {
		t.Fatalf("Reseed kept the repo's id and folder %s; want a new one", bare)
	}
	if st, err := onCore(t).Refs.State(ctx, oldID); err != nil || !st.Deleted {
		t.Fatalf("old repo %s after Reseed = %+v, %v; want deleted", oldID, st, err)
	}
	reviews, err := storetest.ListReviews(ctx, bare, store.Filter{
		Repo:   demoseed.Namespace + "/" + demoseed.Name,
		Branch: demoseed.Branch,
		Status: store.StatusOpen,
	})
	if err != nil {
		t.Fatalf("ListReviews after Reseed: %v", err)
	}
	if len(reviews) != 3 {
		t.Fatalf("after Reseed: want 3 reviews, got %d", len(reviews))
	}
	if _, ok, err := githubinbound.NewSQLiteStore(sqlDB).GetPullRequest(ctx, demoseed.Namespace, demoseed.Name, 7); err != nil || !ok {
		t.Fatalf("PR #7 missing after Reseed (ok=%v, err=%v)", ok, err)
	}
}

// assertConversation checks the seeded review conversation for R1, R2, R3.
// reviews must be in bottom-up order (index 0 = R1, 1 = R2, 2 = R3).
func assertConversation(t *testing.T, ctx context.Context, deps aggregate.Deps, reviews []*store.Review) {
	t.Helper()
	if len(reviews) != 3 {
		t.Fatalf("assertConversation: expected 3 reviews, got %d", len(reviews))
	}

	// R1: one active LGTM, zero unresolved threads.
	r1ID := reviews[0].ReviewID
	agg1, _, err := aggregate.GetReview(ctx, deps, demoseed.Namespace, demoseed.Name, r1ID, "", "all", "")
	if err != nil {
		t.Fatalf("R1 GetReview: %v", err)
	}
	if got := countActiveLGTMs(agg1); got != 1 {
		t.Errorf("R1: want 1 active LGTM, got %d", got)
	}
	if got := countUnresolvedThreads(agg1); got != 0 {
		t.Errorf("R1: want 0 unresolved threads, got %d", got)
	}

	// R2: one RESOLVED thread, one active LGTM.
	r2ID := reviews[1].ReviewID
	agg2, _, err := aggregate.GetReview(ctx, deps, demoseed.Namespace, demoseed.Name, r2ID, "", "all", "")
	if err != nil {
		t.Fatalf("R2 GetReview: %v", err)
	}
	if got := countActiveLGTMs(agg2); got != 1 {
		t.Errorf("R2: want 1 active LGTM, got %d", got)
	}
	resolvedCount, unresolvedCount := countThreads(agg2)
	if resolvedCount != 1 {
		t.Errorf("R2: want 1 resolved thread, got %d", resolvedCount)
	}
	if unresolvedCount != 0 {
		t.Errorf("R2: want 0 unresolved threads, got %d", unresolvedCount)
	}

	// R3: one UNRESOLVED (open) thread, zero LGTMs.
	r3ID := reviews[2].ReviewID
	agg3, _, err := aggregate.GetReview(ctx, deps, demoseed.Namespace, demoseed.Name, r3ID, "", "all", "")
	if err != nil {
		t.Fatalf("R3 GetReview: %v", err)
	}
	if got := countActiveLGTMs(agg3); got != 0 {
		t.Errorf("R3: want 0 LGTMs, got %d", got)
	}
	_, unresolvedR3 := countThreads(agg3)
	if unresolvedR3 != 1 {
		t.Errorf("R3: want 1 unresolved thread, got %d", unresolvedR3)
	}
}

// countActiveLGTMs returns the number of LGTMs with Status == "active" (not
// withdrawn). The LGTM.Status field mirrors projection.LGTMStatus.
func countActiveLGTMs(agg *aggregate.Aggregate) int {
	n := 0
	for _, l := range agg.LGTMs {
		if !l.Withdrawn && l.Status == "active" {
			n++
		}
	}
	return n
}

// countUnresolvedThreads returns the number of root comments (ParentID == "")
// whose Thread.Resolved == false.
func countUnresolvedThreads(agg *aggregate.Aggregate) int {
	_, unresolved := countThreads(agg)
	return unresolved
}

// countThreads returns (resolved, unresolved) counts over root comments only.
func countThreads(agg *aggregate.Aggregate) (resolved, unresolved int) {
	for _, c := range agg.Comments {
		if c.ParentID != "" {
			continue // skip replies; only root comments own the Thread state
		}
		if c.Thread.Resolved {
			resolved++
		} else {
			unresolved++
		}
	}
	return
}

// gitRevParse runs `git --git-dir <bare> rev-parse <ref>` and returns the
// trimmed SHA. Fatals the test on error.
func gitRevParse(t *testing.T, bare, ref string) string {
	t.Helper()
	out, err := exec.Command("git", "--git-dir", bare, "rev-parse", ref).Output()
	if err != nil {
		t.Fatalf("git rev-parse %s: %v", ref, err)
	}
	return strings.TrimSpace(string(out))
}

// demoBare is where a test reads the demo repo: its cache under the
// test's core (onCore), synced to the truth (the seed mints the id).
func demoBare(t *testing.T, rs *registry.SQLiteStore) string {
	t.Helper()
	rec, ok := rs.Get(context.Background(), demoseed.Namespace, demoseed.Name)
	if !ok {
		t.Fatal("demo repo not registered")
	}
	return onCore(t).Dir(t, rec.ID)
}

// gitDeps is d with the in-process git side over root, as the server wires
// it.
func gitDeps(root string, d demoseed.Deps) demoseed.Deps {
	gs := local.New(root)
	d.Git, d.Reviews = gs, gs
	d.PullRequests = func(cb gitserver.PullRequestCallbacks) gitserver.PullRequests {
		return local.NewPullRequests(root, refs.SystemULID, cb)
	}
	return d
}

// TestDemoHandleCannotBeClaimed: the demo user's handle is a real account's
// namespace, so a GitHub user whose login is "demo" cannot sign up into it.
// The signup is refused; the demo account and its repo are untouched.
func TestDemoHandleCannotBeClaimed(t *testing.T) {
	onCore(t)
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	us := users.NewSQLiteStore(sqlDB)
	rs := registry.NewSQLiteStore(sqlDB)
	if err := demoseed.Seed(ctx, gitDeps(t.TempDir(), demoseed.Deps{Users: us, Repos: rs})); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if _, err := us.Create(ctx, users.NewGitHubUser(users.GitHubProfile{ID: 4242, Login: "Demo"}, "", "")); err == nil {
		t.Fatal("a GitHub signup with login Demo claimed the demo handle")
	}
	u, ok := us.ByHandle(ctx, demoseed.AuthorHandle)
	if !ok || u.ULID != demoseed.AuthorULID {
		t.Fatalf("demo user = %+v, %v; want the seeded account %s", u, ok, demoseed.AuthorULID)
	}
}
