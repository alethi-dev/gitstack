package reviewdbtest

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// CountQueries counts the round trips made under its context and contexts
// derived from it, a unit of work's begin and commit included, and only
// those: a read under another context is not counted. A unit's begin and
// lock go with its first statement, one round trip.
func TestCountQueries(t *testing.T) {
	bare := filepath.Join(t.TempDir(), repotest.ID("acme", "count")+".git")
	if out, err := exec.Command("git", "init", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	h := storetest.MustOpen(t, bare)
	ctx, count := CountQueries(context.Background())

	if _, err := h.ListReviewIDs(ctx); err != nil {
		t.Fatal(err)
	}
	if got := count(); len(got) != 1 || !strings.HasPrefix(got[0], "SELECT num FROM reviews") {
		t.Errorf("one read counted %q; want its one query", got)
	}
	if _, err := h.ListReviewIDs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := count(); len(got) != 0 {
		t.Errorf("a read under an unmarked context counted %q", got)
	}
	derived, cancel := context.WithCancel(ctx)
	defer cancel()
	rec := &store.Review{ReviewID: "R1", Status: store.StatusOpen, BranchName: "b", CreatedAt: "2026-10-21T00:00:00Z"}
	if err := store.Apply(derived, h, func(w store.Writer) error {
		_, err := w.SaveReview(derived, rec, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got := count()
	if len(got) != 2 || !strings.HasPrefix(got[0], "begin; INSERT INTO review_repos") ||
		!strings.Contains(got[0], "INSERT INTO reviews") || got[1] != "commit" {
		t.Errorf("a unit of work under a derived context counted %q; want its begin, lock and save together, then its commit", got)
	}
}
