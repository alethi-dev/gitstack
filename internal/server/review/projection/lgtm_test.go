package projection

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

func TestLGTMStateLatestWinsActive(t *testing.T) {
	bare := initBare(t)
	const reviewID = "R1"
	authorULID, _ := ulid.New()
	ref := "refs/reviews/" + reviewID + "/users/" + authorULID
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "lgtm_given", "patchset": 1},
	})

	state, err := LGTMState(context.Background(), reader(t, bare), reviewID)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := state[authorULID]
	if !ok {
		t.Fatalf("no LGTM for %s", authorULID)
	}
	if got.Status != "active" || got.GrantedAtPatchset != 1 {
		t.Errorf("got %+v; want active/ps1", got)
	}
}

func TestLGTMStateWithdrawnPreservesGrantedAt(t *testing.T) {
	bare := initBare(t)
	const reviewID = "R1"
	authorULID, _ := ulid.New()
	ref := "refs/reviews/" + reviewID + "/users/" + authorULID
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "lgtm_given", "patchset": 3},
	})
	time.Sleep(1 * time.Second)
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "lgtm_withdrawn"},
	})

	state, err := LGTMState(context.Background(), reader(t, bare), reviewID)
	if err != nil {
		t.Fatal(err)
	}
	got := state[authorULID]
	if got.Status != "withdrawn" {
		t.Errorf("Status = %q; want withdrawn", got.Status)
	}
	if got.GrantedAtPatchset != 3 {
		t.Errorf("GrantedAtPatchset = %d; want 3 (preserved through withdrawal)", got.GrantedAtPatchset)
	}
}

func TestLGTMStateSystemActorWithdraws(t *testing.T) {
	bare := initBare(t)
	const reviewID = "R1"
	reviewerULID, _ := ulid.New()
	userRef := "refs/reviews/" + reviewID + "/users/" + reviewerULID
	writeOp(t, bare, userRef, reviewerULID, []map[string]any{
		{"op": "lgtm_given", "patchset": 1},
	})
	time.Sleep(1 * time.Second)

	// system-actor lgtm_withdrawn on the system ref, targeting reviewerULID.
	const systemULID = "00000000000000000000SYSTEM"
	sysRef := "refs/reviews/" + reviewID + "/users/" + systemULID
	writeOp(t, bare, sysRef, systemULID, []map[string]any{
		{"op": "lgtm_withdrawn", "client_kind": "system", "tool_name": "lgtm_sticky_reset", "reviewer": reviewerULID},
	})

	state, err := LGTMState(context.Background(), reader(t, bare), reviewID)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := state[reviewerULID]
	if !ok {
		t.Fatalf("no entry keyed by reviewerULID; state=%v", state)
	}
	if got.Status != "withdrawn" {
		t.Errorf("Status = %q; want withdrawn", got.Status)
	}
	if !got.Withdrawn {
		t.Errorf("Withdrawn = false; want true (json field for /lgtms callers)")
	}
	if got.ClientKind != "system" {
		t.Errorf("ClientKind = %q; want system", got.ClientKind)
	}
}

// TestLGTMStateSystemWithdrawWinsOnSameSecond is the regression for the
// LGTM-reset flake. When a user's lgtm_given and the system's
// lgtm_withdrawn share an identical RFC3339 second-precision CreatedAt
// (which happens routinely in tests and on fast pushes), the secondary
// sort key must be OpID — NOT Author. SystemULID sorts before every real
// ULID, so an Author-based tiebreaker would always apply the withdrawal
// FIRST and re-mark the LGTM active.
func TestLGTMStateSystemWithdrawWinsOnSameSecond(t *testing.T) {
	bare := initBare(t)
	const reviewID = "R1"
	reviewerULID, _ := ulid.New()
	sharedTime := "2026-05-19T15:30:45Z"

	// Bob's grant: opID generated first, so its embedded ms timestamp is
	// lower than the system's. With (CreatedAt, OpID) sort, grant comes
	// before withdraw and the final state is correctly "withdrawn".
	grantOpID, _ := ulid.New()
	userRef := "refs/reviews/" + reviewID + "/users/" + reviewerULID
	writeOp(t, bare, userRef, reviewerULID, []map[string]any{
		{"op": "lgtm_given", "patchset": 1, "op_id": grantOpID, "created_at": sharedTime},
	})

	// System reset: generated AFTER, so its OpID is higher.
	withdrawOpID, _ := ulid.New()
	if withdrawOpID <= grantOpID {
		t.Fatalf("test setup: withdrawOpID %s should be > grantOpID %s", withdrawOpID, grantOpID)
	}
	const systemULID = "00000000000000000000SYSTEM"
	sysRef := "refs/reviews/" + reviewID + "/users/" + systemULID
	writeOp(t, bare, sysRef, systemULID, []map[string]any{
		{
			"op": "lgtm_withdrawn", "client_kind": "system",
			"tool_name": "lgtm_sticky_reset", "reviewer": reviewerULID,
			"op_id": withdrawOpID, "created_at": sharedTime,
		},
	})

	state, err := LGTMState(context.Background(), reader(t, bare), reviewID)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := state[reviewerULID]
	if !ok {
		t.Fatalf("no entry keyed by reviewerULID; state=%v", state)
	}
	if got.Status != "withdrawn" {
		t.Errorf("Status = %q; want withdrawn (sort tiebreaker must use OpID, not Author)", got.Status)
	}
}

func TestLGTMStateActiveExposesWithdrawnFalse(t *testing.T) {
	bare := initBare(t)
	const reviewID = "R1"
	authorULID, _ := ulid.New()
	ref := "refs/reviews/" + reviewID + "/users/" + authorULID
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "lgtm_given", "patchset": 1},
	})

	state, _ := LGTMState(context.Background(), reader(t, bare), reviewID)
	got := state[authorULID]
	if got.Withdrawn {
		t.Errorf("Withdrawn = true on an active LGTM")
	}
	if got.Status != "active" {
		t.Errorf("Status = %q; want active", got.Status)
	}
}

func TestLGTMStateReGrantAfterWithdraw(t *testing.T) {
	bare := initBare(t)
	const reviewID = "R1"
	authorULID, _ := ulid.New()
	ref := "refs/reviews/" + reviewID + "/users/" + authorULID
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "lgtm_given", "patchset": 1},
	})
	time.Sleep(1 * time.Second)
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "lgtm_withdrawn"},
	})
	time.Sleep(1 * time.Second)
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "lgtm_given", "patchset": 2},
	})

	state, err := LGTMState(context.Background(), reader(t, bare), reviewID)
	if err != nil {
		t.Fatal(err)
	}
	got := state[authorULID]
	if got.Status != "active" || got.GrantedAtPatchset != 2 {
		t.Errorf("got %+v; want active/ps2 after re-grant", got)
	}
}
