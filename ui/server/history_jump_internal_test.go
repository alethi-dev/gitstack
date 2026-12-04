package server

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
)

func TestHistoryJumpable(t *testing.T) {
	t.Parallel()
	for q, want := range map[string]bool{
		"8cdd": true, "8CDD4450": true, "R883": true, "r9": true,
		"8cd": false, "R": false, "gaps": false, "R88x": false,
	} {
		if got := historyJumpable(q); got != want {
			t.Errorf("historyJumpable(%q) = %v, want %v", q, got, want)
		}
	}
}

// TestHistoryJumpFindsCommitAndReview resolves a SHA prefix to the commit
// (tied to the review that landed it) and an R-id to its review.
func TestHistoryJumpFindsCommitAndReview(t *testing.T) {
	t.Parallel()
	bare, shas := fixtures.RepoLinearHistoryWithLanding(t, 3)
	ctx := context.Background()
	reviews := fixtures.ReviewReads(bare)
	landed, err := historyLanded(ctx, reviews, repotest.RepoID("tester", "demo"), "main")
	if err != nil || len(landed) != 1 {
		t.Fatalf("landed = %v, %v", landed, err)
	}
	c := historyClock{Now: time.Now(), Loc: time.UTC}
	people := newHistoryPeople(nil)

	newest := shas[2]
	j := historyJump(ctx, reviews, fixtures.Local(bare), repotest.RepoID("tester", "demo"), newest[:6], landed, people, c)
	if len(j.Items) != 1 {
		t.Fatalf("jump %q = %+v", newest[:6], j)
	}
	it := j.Items[0]
	if it.SHA != newest || it.Match != newest[:6] || it.Rest != newest[6:8] || it.ReviewID != "R1" ||
		it.Subject != "commit 3" || it.CommitURL != "/tester/demo/commit/"+newest || it.WhenAt != "2026-05-21T09:30:00Z" {
		t.Fatalf("item = %+v", it)
	}
	if target, err := historyJumpTarget(j); err != nil || target != "/tester/demo/commit/"+newest {
		t.Fatalf("target = %q, %v", target, err)
	}

	j = historyJump(ctx, reviews, fixtures.Local(bare), repotest.RepoID("tester", "demo"), "r1", landed, people, c)
	if !j.Review || len(j.Items) != 1 || j.Items[0].ReviewURL != "/tester/demo/reviews/R1" || j.Items[0].SHA != newest {
		t.Fatalf("R-id jump = %+v", j)
	}
	if target, _ := historyJumpTarget(j); target != "/tester/demo/reviews/R1" {
		t.Fatalf("R-id target = %q", target)
	}

	if j := historyJump(ctx, reviews, fixtures.Local(bare), repotest.RepoID("tester", "demo"), "R99", landed, people, c); len(j.Items) != 0 || j.Query != "R99" {
		t.Fatalf("unknown review = %+v", j)
	}
	if j := historyJump(ctx, reviews, fixtures.Local(bare), repotest.RepoID("tester", "demo"), "ffff", landed, people, c); len(j.Items) != 0 || j.Query != "" {
		t.Fatalf("unknown prefix = %+v", j)
	}
}
