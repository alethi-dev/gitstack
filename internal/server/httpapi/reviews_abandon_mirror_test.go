package httpapi

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// seedAbandonStack builds the 2-review fixture the abandon tests share: main
// at base, feat at c2, manifest R1@c1 R2@c2, both reviews open.
func seedAbandonStack(t *testing.T, srv *Server, bare string) (baseSHA, c1, c2 string) {
	t.Helper()
	baseSHA, c1, c2, _ = seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c2))
	writeServerManifest(t, bare, &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
		},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c1}},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 2, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: c1, TipSHA: c2}},
	})
	return baseSHA, c1, c2
}

// TestReviewsAbandonTopMirrorsBranchMove guards the mirror half of an
// abandon-of-top (issue #243). The rewrite moves refs/heads/<branch> down to
// the new branch_tip; a GitHub-mirrored repo must enqueue that move, or the
// mirror keeps serving the abandoned slice's commits as the branch head.
func TestReviewsAbandonTopMirrorsBranchMove(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, c1, c2 := seedAbandonStack(t, srv, bare)

	target, provider := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/abandon", `{"reason":"scrap top"}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	waitMirrorRef(t, target, "refs/heads/feat", c1)
	if got := provider.calls.Load(); got != 1 {
		t.Errorf("mirror pushes = %d; want 1", got)
	}
}

// Abandoning a NON-top review absorbs its slice into the review above and
// moves no branch ref, so nothing may be enqueued.
func TestReviewsAbandonNonTopDoesNotMirror(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, _, c2 := seedAbandonStack(t, srv, bare)

	target, provider := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/abandon", `{"reason":"absorb"}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	mirrorBarrier(t, srv, "tester", "demo", "refs/heads/barrier", c2)
	if got := provider.calls.Load(); got != 1 {
		t.Errorf("mirror pushes = %d; want 1 (non-top abandon must not enqueue)", got)
	}
}

// Abandoning the ONLY review leaves the branch ref alone (there is no lower
// tip to move to), so nothing may be enqueued.
func TestReviewsAbandonOnlyReviewDoesNotMirror(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	baseSHA, c1, _, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c1))
	writeServerManifest(t, bare, &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c1,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c1}},
	})

	target, provider := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c1)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/abandon", `{"reason":"bye"}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if got := mustRevParse(t, bare, "refs/heads/feat"); got != c1 {
		t.Fatalf("branch ref moved on only-review abandon: %s", got)
	}
	mirrorBarrier(t, srv, "tester", "demo", "refs/heads/barrier", c1)
	if got := provider.calls.Load(); got != 1 {
		t.Errorf("mirror pushes = %d; want 1 (only-review abandon must not enqueue)", got)
	}
}

// A refused abandon (branch ref diverged from the manifest) mutates nothing
// and must enqueue nothing.
func TestReviewsAbandonDivergedDoesNotMirror(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, _, c2 := seedAbandonStack(t, srv, bare)
	// The on-disk ref sits ahead of the manifest's branch_tip.
	c3 := commitFile(t, bare, c2, "extra.txt", "diverged\n")
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c3))

	target, provider := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c3)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/abandon", `{"reason":"scrap top"}`)
	res.Body.Close()
	if res.StatusCode != 409 {
		t.Fatalf("status = %d, want 409", res.StatusCode)
	}
	mirrorBarrier(t, srv, "tester", "demo", "refs/heads/barrier", c3)
	if got := provider.calls.Load(); got != 1 {
		t.Errorf("mirror pushes = %d; want 1 (refused abandon must not enqueue)", got)
	}
}

// TestReviewsAbandonAfterPartialLandRenumbersOpenFromOne pins the partial-land
// abandon bug: the manifest keeps landed rows, so numbering open reviews by
// manifest row index left the survivor at position 2 of 1 open review, and
// the land gates refused the stack as "a review below is not open".
func TestReviewsAbandonAfterPartialLandRenumbersOpenFromOne(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c2))
	writeServerManifest(t, bare, &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: baseSHA}, // landed; its row stays in the manifest
			{ReviewID: "R2", TipSHA: c1},
			{ReviewID: "R3", TipSHA: c2},
		},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusLanded, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: baseSHA}},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c1}},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R3", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 2, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: c1, TipSHA: c2}},
	})

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R3/abandon", `{"reason":"scrap top"}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	r2, _, err := storetest.LoadReview(t.Context(), bare, "R2")
	if err != nil {
		t.Fatal(err)
	}
	if r2.PositionInStack != 1 {
		t.Errorf("R2 position = %d; want 1 (the only open review)", r2.PositionInStack)
	}
}
