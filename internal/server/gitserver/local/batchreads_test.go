package local

import (
	"context"
	"fmt"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// These tests pin that a land and a manifest read cost a fixed number of
// round trips plus at most the writes a review needs, however many reviews
// the stack has (docs/design/2026-10-24-storage-performance.md, The retake
// with app queries counted, fix 3): the records are read in one query, not
// one a review.

// linearStack is acme/site-<n> with an n-review stack on feat, one commit
// a review, recorded as a push leaves it. The repo is in the truth of the
// test's storage core (onCore) and bare is its workbench; the name holds
// n, so a test that makes two stacks on its one core makes two repos.
type linearStack struct {
	root, bare string
	repo       gitserver.RepoID
	tips       []string
}

func newLinearStack(t *testing.T, n int) *linearStack {
	t.Helper()
	onCore(t) // before the review data, which it keys by repo id
	root := t.TempDir()
	name := fmt.Sprintf("site-%d", n)
	if err := repotest.Create(root, "acme", name); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", name)
	commits := []gittest.Commit{{Ref: "refs/heads/main", Message: "base", Files: map[string]string{"m.txt": "m\n"}}}
	for i := 1; i <= n; i++ {
		commits = append(commits, gittest.Commit{Ref: "refs/heads/feat", Parent: fmt.Sprintf(":%d", i),
			Message: fmt.Sprintf("step %d", i), Files: map[string]string{fmt.Sprintf("f%d.txt", i): "x\n"}})
	}
	shas := gittest.WriteCommits(t, bare, commits...)
	s := &linearStack{root: root, bare: bare, repo: repotest.RepoID("acme", name), tips: shas[1:]}
	ctx := context.Background()
	m := &manifest.Manifest{Branch: "feat", BranchTip: shas[n]}
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("R%d", i)
		if _, err := storetest.SaveReview(ctx, bare, &store.Review{
			ReviewID: id, Repo: "acme/" + name, BranchName: "feat", BaseBranch: "main", PositionInStack: i,
			AuthorULID: catchUpPusher, Title: "review " + id, Status: store.StatusOpen, DefaultMergeKind: store.MergeKindSquash,
			CreatedAt: "2026-10-21T00:00:00Z",
			Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: shas[i], TipTreeSHA: gitOutT(t, bare, "rev-parse", shas[i]+"^{tree}"),
				BaseSHA: shas[i-1], CommitSHAs: []string{shas[i]}, BranchPushID: "P1", CreatedAt: "2026-10-21T00:00:00Z", PushedByULID: catchUpPusher}},
		}, ""); err != nil {
			t.Fatal(err)
		}
		m.Reviews = append(m.Reviews, manifest.ManifestRow{ReviewID: id, TipSHA: shas[i]})
	}
	writeManifest(t, bare, m)
	storetest.RecordManifest(t, bare, "feat")
	storeOnCore(t, bare)
	return s
}

func (s *linearStack) stacks() *Stacks {
	return NewStacks(s.root, StacksConfig{}, &fakeCallbacks{})
}

// landRoundTrips lands target of an n-review stack and returns the round
// trips the land made.
func landRoundTrips(t *testing.T, n int, target string) []string {
	t.Helper()
	s := newLinearStack(t, n)
	if target == "" {
		target = fmt.Sprintf("R%d", n)
	}
	ctx, queries := reviewdbtest.CountQueries(context.Background())
	if _, err := s.stacks().Land(ctx, gitserver.LandRequest{Repo: s.repo, Branch: "feat", TargetReviewID: target,
		LanderULID: catchUpPusher, DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	return queries()
}

// TestLandRoundTripsPerReview lands a 2-review and a 6-review stack, whole
// and bottom review only: the 4 more reviews cost 4 more round trips, the
// save of each one's record, and nothing else grows. Each count includes
// the two of raising the stack's ready line, which no land here finds
// set (raiseReadyLine).
func TestLandRoundTripsPerReview(t *testing.T) {
	for _, c := range []struct {
		name, target string
		small        int
	}{
		{"whole stack", "", 17},
		{"bottom review", "R1", 19},
	} {
		t.Run(c.name, func(t *testing.T) {
			small := landRoundTrips(t, 2, c.target)
			large := landRoundTrips(t, 6, c.target)
			checkRoundTrips(t, "a land of a 2-review stack", small, c.small)
			checkRoundTrips(t, "a land of a 6-review stack", large, c.small+4)
		})
	}
}

// TestManifestRoundTrips reads the manifest of a 2-review and a 6-review
// stack: the records are one read either way. One of the 5 is the stack's
// ready line.
func TestManifestRoundTrips(t *testing.T) {
	count := func(n int) []string {
		s := newLinearStack(t, n)
		srv := New(s.root)
		ctx, queries := reviewdbtest.CountQueries(context.Background())
		if _, err := srv.BranchManifest(ctx, gitserver.BranchManifestRequest{Repo: s.repo, Branch: "feat", DefaultBranch: "main", Signals: true}); err != nil {
			t.Fatal(err)
		}
		return queries()
	}
	checkRoundTrips(t, "a manifest read of 2 reviews", count(2), 5)
	checkRoundTrips(t, "a manifest read of 6 reviews", count(6), 5)
}

// TestStaleCIRequestsRoundTrips sweeps the CI requests of every review of
// a 2-review and a 6-review stack, one of them stale: the requests'
// records are one read either way.
func TestStaleCIRequestsRoundTrips(t *testing.T) {
	count := func(n int) []string {
		s := newLinearStack(t, n)
		ctx := context.Background()
		h := storetest.MustOpen(t, s.bare)
		if err := store.Apply(ctx, h, func(w store.Writer) error {
			for i, tip := range s.tips {
				if i == 0 {
					tip = s.tips[len(s.tips)-1] // R1 moved past it: stale
				}
				if err := w.SetCIRequest(ctx, fmt.Sprintf("R%d", i+1), tip, ""); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		cctx, queries := reviewdbtest.CountQueries(ctx)
		stale, err := New(s.root).StaleCIRequests(cctx, s.repo)
		if err != nil {
			t.Fatal(err)
		}
		if len(stale) != 1 || stale["R1"] == "" {
			t.Fatalf("stale = %v, want R1 alone", stale)
		}
		return queries()
	}
	checkRoundTrips(t, "a CI sweep of 2 requests", count(2), 2)
	checkRoundTrips(t, "a CI sweep of 6 requests", count(6), 2)
}
