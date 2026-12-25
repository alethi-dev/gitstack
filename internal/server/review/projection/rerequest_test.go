package projection

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

func TestReReviewRequestsLatestPerAddresseeWins(t *testing.T) {
	bare := initBare(t)
	const reviewID = "R1"
	bob, _ := ulid.New()
	alice, _ := ulid.New()
	ref := "refs/reviews/" + reviewID + "/users/" + bob
	writeOp(t, bare, ref, bob, []map[string]any{
		{"op": "request_re_review", "addressee": alice, "message": "please look"},
	})
	time.Sleep(1 * time.Second)
	writeOp(t, bare, ref, bob, []map[string]any{
		{"op": "request_re_review", "addressee": alice, "message": "again"},
	})

	proj, err := ProjectReview(context.Background(), reader(t, bare), reviewID, bob)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := proj.ReReviewRequests[alice]
	if !ok {
		t.Fatalf("no request for alice")
	}
	if r.Message != "again" {
		t.Errorf("Message = %q; want 'again' (latest)", r.Message)
	}
	if r.Author != bob {
		t.Errorf("Author = %q; want bob", r.Author)
	}
}

func TestReReviewRequestsEmptyWhenNoChangeAuthor(t *testing.T) {
	bare := initBare(t)
	bob, _ := ulid.New()
	alice, _ := ulid.New()
	writeOp(t, bare, "refs/reviews/R1/users/"+bob, bob, []map[string]any{
		{"op": "request_re_review", "addressee": alice},
	})
	proj, err := ProjectReview(context.Background(), reader(t, bare), "R1", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(proj.ReReviewRequests) != 0 {
		t.Errorf("requests = %v; want none when the review names no author", proj.ReReviewRequests)
	}
}
