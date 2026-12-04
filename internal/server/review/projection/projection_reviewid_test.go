package projection

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// TestProjectReviewCommentsByReviewID confirms the projection works against the new
// review-id-shaped ref namespace (refs/reviews/R<n>/users/<ulid>).
func TestProjectReviewCommentsByReviewID(t *testing.T) {
	bare := initBare(t)
	authorULID, _ := ulid.New()
	ref := "refs/reviews/R142/users/" + authorULID
	cmtID, _ := ulid.New()
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{
			"op":         "comment_created",
			"comment_id": cmtID,
			"body":       "review-level",
			"anchor":     ops.Anchor{Kind: ops.AnchorReview},
		},
	})
	proj, err := ProjectReview(context.Background(), reader(t, bare), "R142", "")
	if err != nil {
		t.Fatal(err)
	}
	got := proj.Comments
	if len(got) != 1 || got[0].ID != cmtID {
		t.Errorf("got %+v", got)
	}
}

func TestLookupCommentByIDByReviewID(t *testing.T) {
	bare := initBare(t)
	authorULID, _ := ulid.New()
	ref := "refs/reviews/R7/users/" + authorULID
	cmtID, _ := ulid.New()
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "comment_created", "comment_id": cmtID, "body": "x", "anchor": ops.Anchor{Kind: ops.AnchorReview}},
	})
	got, err := LookupCommentByID(context.Background(), reader(t, bare), "R7", cmtID)
	if err != nil {
		t.Fatalf("LookupCommentByID: %v", err)
	}
	if got.Body != "x" {
		t.Errorf("got %+v", got)
	}
}
