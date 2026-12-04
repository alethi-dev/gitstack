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

	state, err := ReReviewRequests(context.Background(), reader(t, bare), reviewID, bob)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := state[alice]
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
	state, err := ReReviewRequests(context.Background(), reader(t, bare),
		"R1", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(state) != 0 {
		t.Errorf("len = %d; want 0 when change-author is empty", len(state))
	}
}
