package store_test

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Benchmark repositories model an aging repo: most reviews are landed
// history, a small tail is open. Reviews are grouped into 4-review stacks
// (one branch per stack), mirroring how gs carves work.
//
// Seeding goes through raw git plumbing (hash-object --stdin-paths +
// update-ref --stdin) instead of SaveReview so that building a
// thousands-of-reviews fixture costs two subprocesses, not thousands.
// The blob bodies are produced by the same JSON marshaling SaveReview
// uses, so ListReviews decodes exactly what production writes.

// benchBranch returns the branch that review i (0-based) belongs to.
func benchBranch(i int) string {
	return fmt.Sprintf("stack-%04d", i/4)
}

// benchStatus marks the newest 10% of reviews open and the rest landed.
func benchStatus(i, n int) string {
	if i >= n-n/10 {
		return store.StatusOpen
	}
	return store.StatusLanded
}

// benchReview builds a representative Review record: three patchsets,
// a handful of commits per patchset, one reviewer.
func benchReview(i, n int) *store.Review {
	sha := func(k int) string { return fmt.Sprintf("%040x", i*97+k+1) }
	r := &store.Review{
		ReviewID:         fmt.Sprintf("R%d", i+1),
		Repo:             "bench/repo",
		BranchName:       benchBranch(i),
		BaseBranch:       "main",
		PositionInStack:  i%4 + 1,
		AuthorULID:       "01HPABCDEFGHJKMNPQRSTVWXYZ",
		Title:            fmt.Sprintf("bench: slice %d of a representative stack", i+1),
		Status:           benchStatus(i, n),
		CreatedAt:        "2026-05-17T10:00:00Z",
		DefaultMergeKind: store.MergeKindSquash,
		ReviewerULIDs:    []string{"01HPZYXWVTSRQPNMKJHGFEDCBA"},
	}
	if r.Status == store.StatusLanded {
		r.LandedAt = "2026-05-18T10:00:00Z"
		r.LandedMergeKind = store.MergeKindSquash
		r.LandedCommitSHA = sha(90)
	}
	for ps := 1; ps <= 3; ps++ {
		commits := []string{sha(ps * 10), sha(ps*10 + 1), sha(ps*10 + 2)}
		kind := store.PatchsetKindInitial
		if ps > 1 {
			kind = store.PatchsetKindForcePush
		}
		r.Patchsets = append(r.Patchsets, store.Patchset{
			Num:          ps,
			Kind:         kind,
			TipSHA:       commits[len(commits)-1],
			TipTreeSHA:   sha(ps*10 + 3),
			BaseSHA:      sha(ps*10 + 4),
			BaseTreeSHA:  sha(ps*10 + 5),
			CommitSHAs:   commits,
			BranchPushID: fmt.Sprintf("P%d", i*3+ps),
			CreatedAt:    "2026-05-17T10:00:00Z",
			PushedByULID: r.AuthorULID,
		})
	}
	return r
}

// seedBenchReviews saves n review records into bare's review data, in one
// unit of work, and reports the branch that holds open reviews.
func seedBenchReviews(tb testing.TB, bare string, n int) (openBranch string) {
	tb.Helper()
	ctx := store.WithUnitTimeout(context.Background(), store.MaxUnitTimeout)
	if err := store.Apply(ctx, openBare(bare), func(w store.Writer) error {
		for i := 0; i < n; i++ {
			if _, err := w.SaveReview(ctx, benchReview(i, n), ""); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		tb.Fatalf("seed %d reviews: %v", n, err)
	}
	return benchBranch(n - 1)
}

func newBenchBare(b *testing.B) string {
	b.Helper()
	bare := filepath.Join(b.TempDir(), repotest.ID("acme", "bench")+".git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		b.Fatalf("git init: %v\n%s", err, out)
	}
	return bare
}

// BenchmarkListReviews measures the three shapes production leans on:
//
//   - all: unfiltered enumeration (allocator, restore paths)
//   - open: Status=open across the repo (repo home, pending-review rails;
//     the production repo-home call passes Status only, no Repo filter —
//     same cost profile, since every seeded review shares one repo)
//   - branch_open: Branch+Status filter (review page siblings, landing,
//     automerge, create — the hottest shape)
//
// Regression guard for issue #142: latency must stay flat-ish as landed
// history accumulates, not grow by two subprocesses per accumulated review.
func BenchmarkListReviews(b *testing.B) {
	ctx := context.Background()
	for _, n := range []int{100, 1000, 5000} {
		bare := newBenchBare(b)
		openBranch := seedBenchReviews(b, bare, n)
		run := func(name string, f store.Filter, wantAtLeast int) {
			b.Run(fmt.Sprintf("%s/n=%d", name, n), func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					got, err := store.ListReviews(ctx, openBare(bare), f)
					if err != nil {
						b.Fatal(err)
					}
					if len(got) < wantAtLeast {
						b.Fatalf("got %d reviews; want >= %d", len(got), wantAtLeast)
					}
				}
			})
		}
		run("all", store.Filter{}, n)
		run("open", store.Filter{Repo: "bench/repo", Status: store.StatusOpen}, n/10)
		run("branch_open", store.Filter{Repo: "bench/repo", Branch: openBranch, Status: store.StatusOpen}, 1)
	}
}
