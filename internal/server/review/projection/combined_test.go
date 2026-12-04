package projection

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// ProjectReviews projects each review as ProjectReview does, from one read:
// comments with edits and deletes, threads, LGTMs and the author's re-review
// requests, an empty projection for a review with no ops, and the author
// check's refusal named by its review.
func TestProjectReviewsMatchesProjectReview(t *testing.T) {
	ctx := context.Background()
	bare := initBare(t)
	author, _ := ulid.New()
	reviewer, _ := ulid.New()
	c1, _ := ulid.New()
	c2, _ := ulid.New()
	anchor := ops.Anchor{Kind: ops.AnchorReview}
	writeOp(t, bare, "refs/reviews/R1/users/"+reviewer, reviewer, []map[string]any{
		{"op": "comment_created", "comment_id": c1, "body": "why?", "anchor": anchor, "created_at": "2026-10-01T10:00:00Z"},
		{"op": "comment_created", "comment_id": c2, "body": "typo", "anchor": anchor, "created_at": "2026-10-01T10:00:01Z"},
		{"op": "comment_edited", "comment_id": c1, "body": "why this?", "created_at": "2026-10-01T10:01:00Z"},
		{"op": "comment_deleted", "comment_id": c2, "created_at": "2026-10-01T10:02:00Z"},
		{"op": "lgtm_given", "patchset": 1, "created_at": "2026-10-01T10:03:00Z"},
	})
	writeOp(t, bare, "refs/reviews/R1/users/"+author, author, []map[string]any{
		{"op": "thread_resolved", "thread_id": c1, "created_at": "2026-10-01T10:04:00Z"},
		{"op": "request_re_review", "addressee": reviewer, "created_at": "2026-10-01T10:05:00Z"},
	})
	writeOp(t, bare, "refs/reviews/R2/users/"+reviewer, reviewer, []map[string]any{
		{"op": "request_re_review", "addressee": author, "created_at": "2026-10-01T10:06:00Z"},
		{"op": "lgtm_given", "patchset": 2, "created_at": "2026-10-01T10:07:00Z"},
	})

	r := reader(t, bare)
	reviews := []ReviewAuthor{{"R1", author}, {"R2", author}, {"R3", author}}
	got, err := ProjectReviews(ctx, r, reviews)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("projected %d reviews; want 3", len(got))
	}
	for _, rev := range reviews {
		want, err := ProjectReview(ctx, r, rev.ReviewID, rev.AuthorULID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got[rev.ReviewID], want) {
			t.Errorf("%s: batch %+v; want %+v", rev.ReviewID, got[rev.ReviewID], want)
		}
	}
	if p := got["R1"]; len(p.Comments) != 1 || p.Comments[0].Body != "why this?" || !p.Resolution[c1].Resolved || len(p.ReReviewRequests) != 1 {
		t.Errorf("R1 = %+v; want the edited comment, resolved, and the author's re-review request", p)
	}
	if p := got["R2"]; len(p.ReReviewRequests) != 0 || len(p.LGTMs) != 1 {
		t.Errorf("R2 = %+v; want the LGTM and no re-review request (not the author's)", p)
	}

	_, err = ProjectReviews(ctx, r, []ReviewAuthor{{"R1", author}, {"R2", "not-a-ulid"}})
	if err == nil || !strings.HasPrefix(err.Error(), "R2: user_ref:") {
		t.Errorf("bad author: err = %v; want R2's user_ref refusal", err)
	}
	if none, err := ProjectReviews(ctx, r, nil); err != nil || len(none) != 0 {
		t.Errorf("no reviews = %v, %v", none, err)
	}
}
