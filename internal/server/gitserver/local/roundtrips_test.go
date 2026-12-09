package local

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
)

// These tests pin how many round trips to Postgres a carve and a land
// make (docs/design/2026-10-24-storage-performance.md, Where a push's
// queries go): each unit of work sends its BEGIN and lock with its first
// statement, and its COMMIT with the writes before it that nothing waits
// for. A test that fails lists the round trips, one line each.

func checkRoundTrips(t *testing.T, what string, got []string, want int) {
	t.Helper()
	if len(got) != want {
		t.Errorf("%s made %d round trips to Postgres, want %d:\n%s", what, len(got), want, strings.Join(got, "\n"))
	}
}

func TestCarveRoundTrips(t *testing.T) {
	s := newUnitStack(t)
	ctx, queries := reviewdbtest.CountQueries(context.Background())
	if _, err := s.stacks().CarveReview(ctx, gitserver.CarveRequest{Repo: s.repo, Branch: "feat", Title: "four", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	// One of them reads the stack's reviewer list, which the new review
	// requests (store.SeedReviewers).
	checkRoundTrips(t, "a carve", queries(), 8)
}

func TestLandRoundTrips(t *testing.T) {
	s := newUnitStack(t)
	ctx, queries := reviewdbtest.CountQueries(context.Background())
	if _, err := s.stacks().Land(ctx, gitserver.LandRequest{Repo: s.repo, Branch: "feat", TargetReviewID: "R1",
		LanderULID: catchUpPusher, DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	// Two of them raise the ready line to R1 (raiseReadyLine): its read,
	// and the unit that moves it.
	checkRoundTrips(t, "a land of R1 under R2 and R3", queries(), 19)
}
