package projection

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func TestProjectReviewCommentsMergesAcrossUsers(t *testing.T) {
	bare := initBare(t)
	reviewID := "R1"
	alice, _ := ulid.New()
	bob, _ := ulid.New()
	aliceRef := "refs/reviews/" + reviewID + "/users/" + alice
	bobRef := "refs/reviews/" + reviewID + "/users/" + bob

	idA, _ := ulid.New()
	writeOp(t, bare, aliceRef, alice, []map[string]any{
		{"op": "comment_created", "comment_id": idA, "body": "from-alice", "anchor": ops.Anchor{Kind: ops.AnchorChange}, "created_at": "2026-05-09T10:00:00Z"},
	})
	idB, _ := ulid.New()
	writeOp(t, bare, bobRef, bob, []map[string]any{
		{"op": "comment_created", "comment_id": idB, "body": "from-bob", "anchor": ops.Anchor{Kind: ops.AnchorChange}, "created_at": "2026-05-09T11:00:00Z"},
	})

	proj, err := ProjectReview(context.Background(), reader(t, bare), reviewID, "")
	if err != nil {
		t.Fatal(err)
	}
	got := proj.Comments
	if len(got) != 2 {
		t.Fatalf("got %d; want 2", len(got))
	}
	if got[0].Author != alice || got[1].Author != bob {
		t.Errorf("order = [%s, %s]; want [%s, %s]", got[0].Author, got[1].Author, alice, bob)
	}
}

func TestProjectReviewCommentsNoUsersIsEmpty(t *testing.T) {
	bare := initBare(t)
	proj, err := ProjectReview(context.Background(), reader(t, bare), "R1", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(proj.Comments) != 0 {
		t.Errorf("got %d; want 0", len(proj.Comments))
	}
}

func TestProjectReviewCommentsCrossUserEditIsIgnored(t *testing.T) {
	bare := initBare(t)
	reviewID := "R1"
	alice, _ := ulid.New()
	bob, _ := ulid.New()
	aliceRef := "refs/reviews/" + reviewID + "/users/" + alice
	bobRef := "refs/reviews/" + reviewID + "/users/" + bob

	idA, _ := ulid.New()
	writeOp(t, bare, aliceRef, alice, []map[string]any{
		{"op": "comment_created", "comment_id": idA, "body": "v1", "anchor": ops.Anchor{Kind: ops.AnchorChange}, "created_at": "2026-05-09T10:00:00Z"},
	})
	time.Sleep(1 * time.Second)
	// Bob attempts to edit Alice's comment via Bob's own ref. Should be ignored.
	writeOp(t, bare, bobRef, bob, []map[string]any{
		{"op": "comment_edited", "comment_id": idA, "body": "v2"},
	})

	proj, _ := ProjectReview(context.Background(), reader(t, bare), reviewID, "")
	got := proj.Comments
	if len(got) != 1 || got[0].Body != "v1" {
		t.Errorf("got %+v; want one comment with body v1", got)
	}
}
