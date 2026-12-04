package socket

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

const hygieneLane = "01HPABCDEFGHJKMNPQRSTVWXYZ"

// Deleting a lane tip moves no lane, so it costs no new-account daily push.
func TestLaneMovesSkipsDeletes(t *testing.T) {
	lane := refs.LaneStack(hygieneLane, "fix")
	got := laneMoves([]Update{
		{Ref: lane.TipRef(), Old: "1111111111111111111111111111111111111111", New: zeroSHA},
		{Ref: refs.LaneStack(hygieneLane, "new").TipRef(), Old: zeroSHA, New: "3333333333333333333333333333333333333333"},
	})
	if len(got) != 1 || got[0] != refs.LaneStack(hygieneLane, "new").Key() {
		t.Fatalf("laneMoves = %v; want only the pushed lane", got)
	}
}

// A signed-in push whose repo the hook cannot name is refused: skipping
// the app would skip the check that keeps a contributor in their lane.
func TestAuthorizePushRefusesAnUnnamedRepo(t *testing.T) {
	s := &server{}
	ref := s.authorizePush(context.Background(), Request{GitEnv: map[string]string{PusherULIDEnv: hygieneLane}})
	if ref == nil || ref.code != "push_refused" {
		t.Fatalf("authorizePush with a pusher and no repo = %+v; want push_refused", ref)
	}
	if ref := s.authorizePush(context.Background(), Request{GitEnv: map[string]string{}}); ref != nil {
		t.Fatalf("authorizePush with no pusher and no repo = %+v; want it to proceed", ref)
	}
}
