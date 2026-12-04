package contracttest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// runReviewReads checks gitserver.ReviewReads: review records, stacks,
// manifests and the commit-to-review lookup.
func runReviewReads(t *testing.T, s *seeded) {
	ctx := context.Background()
	r := s.impl.Reviews
	r1, r2 := s.reviews[0], s.reviews[1]

	t.Run("Review", func(t *testing.T) {
		rec, err := r.Review(ctx, s.repo, r1)
		if err != nil {
			t.Fatal(err)
		}
		rv := rec.Review
		if rv.ReviewID != r1 || rv.Title != "readme" || rv.Status != store.StatusOpen || rv.BranchName != "feature" ||
			rv.BaseBranch != "main" || rv.PositionInStack != 1 || rv.AuthorULID != authorULID || rec.Version == "" {
			t.Errorf("Review(%s) = %+v", r1, rec)
		}
		if len(rv.Patchsets) != 1 || rv.Patchsets[0].TipSHA != s.c[2] || rv.Patchsets[0].BaseSHA != s.c[1] ||
			rv.Patchsets[0].TipTreeSHA != s.trees[2] {
			t.Errorf("Review(%s) patchsets = %+v", r1, rv.Patchsets)
		}
		_, err = r.Review(ctx, s.repo, "R999")
		wantErr(t, "Review of an unknown id", err, gitserver.ErrReviewNotFound)
	})

	t.Run("ListReviews", func(t *testing.T) {
		got, err := r.ListReviews(ctx, s.repo, store.Filter{})
		if err != nil || len(got) != 2 || got[0].Review.ReviewID != r1 || got[1].Review.ReviewID != r2 {
			t.Errorf("ListReviews = %+v, %v; want %s, %s", got, err, r1, r2)
		}
		got, err = r.ListReviews(ctx, s.repo, store.Filter{Status: store.StatusLanded})
		if err != nil || len(got) != 0 {
			t.Errorf("ListReviews(landed) = %+v, %v; want none", got, err)
		}
		got, err = r.ListReviews(ctx, s.repo, store.Filter{Branch: "feature", Status: store.StatusOpen})
		if err != nil || len(got) != 2 {
			t.Errorf("ListReviews(feature, open) = %+v, %v", got, err)
		}
	})

	t.Run("Stack", func(t *testing.T) {
		got, err := r.Stack(ctx, s.repo, "feature")
		if err != nil {
			t.Fatal(err)
		}
		if got.Branch != "feature" || got.BaseBranch != "main" || got.BranchSHA != s.c[3] ||
			got.Description != stackDesc || got.Uncovered != nil || len(got.Reviews) != 2 ||
			got.Reviews[0].Review.ReviewID != r1 || got.Reviews[1].Review.ReviewID != r2 {
			t.Errorf("Stack(feature) = %+v", got)
		}
		wantManifest(t, "Stack(feature).Manifest", got.Manifest, s)
	})

	t.Run("StackDescription", func(t *testing.T) {
		if got, err := r.StackDescription(ctx, s.repo, "feature"); err != nil || got != stackDesc {
			t.Errorf("StackDescription = %q, %v", got, err)
		}
	})

	t.Run("Manifest", func(t *testing.T) {
		m, err := r.Manifest(ctx, s.repo, "feature")
		if err != nil {
			t.Fatal(err)
		}
		wantManifest(t, "Manifest(feature)", m, s)
		bm, err := r.BranchManifest(ctx, gitserver.BranchManifestRequest{Repo: s.repo, Branch: "feature", DefaultBranch: "main"})
		if err != nil || bm.Description != stackDesc || len(bm.Reviews) != 2 {
			t.Errorf("BranchManifest = %+v, %v", bm, err)
		}
		wantManifest(t, "BranchManifest(feature).Manifest", bm.Manifest, s)
	})

	t.Run("ReviewForCommit", func(t *testing.T) {
		// Only a landed review answers; Land checks the found case.
		_, err := r.ReviewForCommit(ctx, s.repo, s.c[2])
		wantErr(t, "ReviewForCommit before any land", err, gitserver.ErrReviewNotFound)
	})

	t.Run("Signals", func(t *testing.T) {
		got, err := r.Signals(ctx, s.repo, []string{r1, r2})
		if err != nil || len(got) != 2 || len(got[r1].LGTMs) != 0 || got[r1].OpenThreads != 0 {
			t.Errorf("Signals = %+v, %v; want two reviews with no LGTMs or threads", got, err)
		}
	})
}

// wantManifest checks the fixture stack's manifest.
func wantManifest(t *testing.T, what string, m *manifest.Manifest, s *seeded) {
	t.Helper()
	if m == nil {
		t.Errorf("%s = nil", what)
		return
	}
	want := []manifest.ManifestRow{{ReviewID: s.reviews[0], TipSHA: s.c[2]}, {ReviewID: s.reviews[1], TipSHA: s.c[3]}}
	if m.Branch != "feature" || m.BranchTip != s.c[3] || len(m.Reviews) != 2 || m.Reviews[0] != want[0] || m.Reviews[1] != want[1] {
		t.Errorf("%s = %+v, want branch feature at c3 with rows %+v", what, m, want)
	}
}

// runReviewWrites checks the review writes the app makes most: a title
// edit and a stack description.
func runReviewWrites(t *testing.T, newImpl Factory) {
	ctx := context.Background()
	s := newSeeded(t, newImpl)
	r := s.impl.Reviews
	r1 := s.reviews[0]

	t.Run("EditReview", func(t *testing.T) {
		before, err := r.Review(ctx, s.repo, r1)
		if err != nil {
			t.Fatal(err)
		}
		title := "readme, retitled"
		rec, err := r.EditReview(ctx, gitserver.EditReviewRequest{Repo: s.repo, ReviewID: r1, ActorULID: authorULID, Title: &title})
		if err != nil || rec.Review.Title != title {
			t.Fatalf("EditReview = %+v, %v", rec, err)
		}
		after, err := r.Review(ctx, s.repo, r1)
		if err != nil || after.Review.Title != title || after.Version == before.Version {
			t.Errorf("Review after the edit = %+v, %v; want the new title and a new version", after, err)
		}
		// The edit is dated for activity_at; updated_at stays.
		if after.Review.EditedAt == "" || after.Review.UpdatedAt() != before.Review.UpdatedAt() {
			t.Errorf("after the edit EditedAt = %q, UpdatedAt %q (was %q); want an edit time and UpdatedAt unmoved",
				after.Review.EditedAt, after.Review.UpdatedAt(), before.Review.UpdatedAt())
		}
		// An edit that changes nothing is not dated again.
		again, err := r.EditReview(ctx, gitserver.EditReviewRequest{Repo: s.repo, ReviewID: r1, ActorULID: authorULID, Title: &title})
		if err != nil || again.Review.EditedAt != after.Review.EditedAt {
			t.Errorf("a no-op edit: EditedAt %q -> %q, %v", after.Review.EditedAt, again.Review.EditedAt, err)
		}
	})

	t.Run("ReviewActivity", func(t *testing.T) {
		now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
		body, _, err := ops.ApplyServerOverrides([]byte(`{"op":"lgtm_given","patchset":1}`),
			ops.OverrideArgs{AuthorULID: authorULID, Now: now})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.AppendOps(ctx, gitserver.AppendOpsRequest{
			Repo: s.repo, ReviewID: r1, ActorULID: authorULID, Ops: []json.RawMessage{body}, At: now, Message: "lgtm",
		}); err != nil {
			t.Fatal(err)
		}
		got, err := r.ReviewActivity(ctx, s.repo, []string{r1, s.reviews[1]})
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := got[r1]; !ok || !a.LastAt.Equal(now) || len(a.Participants) != 1 || a.Participants[0] != authorULID {
			t.Errorf("ReviewActivity[%s] = %+v; want the LGTM's time and its author", r1, got[r1])
		}
		if _, ok := got[s.reviews[1]]; ok {
			t.Errorf("ReviewActivity lists %s, which has no ops", s.reviews[1])
		}
	})

	t.Run("SetDescription", func(t *testing.T) {
		if err := r.SetDescription(ctx, s.repo, "feature", "Rewritten.", authorULID); err != nil {
			t.Fatal(err)
		}
		if got, err := r.StackDescription(ctx, s.repo, "feature"); err != nil || got != "Rewritten." {
			t.Errorf("StackDescription after SetDescription = %q, %v", got, err)
		}
	})
}
