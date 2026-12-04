package projection

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

func TestResolutionStateLatestWins(t *testing.T) {
	bare := initBare(t)
	const reviewID = "R1"
	authorULID, _ := ulid.New()
	root, _ := ulid.New()
	ref := "refs/reviews/" + reviewID + "/users/" + authorULID
	writeOp(t, bare, ref, authorULID, []map[string]any{
		{"op": "thread_resolved", "thread_id": root, "created_at": "2026-05-10T12:00:00Z"},
		{"op": "thread_unresolved", "thread_id": root, "created_at": "2026-05-10T13:00:00Z"},
		{"op": "thread_resolved", "thread_id": root, "created_at": "2026-05-10T14:00:00Z"},
	})

	state, err := ResolutionState(context.Background(), reader(t, bare), reviewID)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := state[root]
	if !ok {
		t.Fatalf("state has no entry for %s", root)
	}
	if !r.Resolved {
		t.Errorf("Resolved = false; want true (latest is thread_resolved)")
	}
	if r.LatestCreatedAt != "2026-05-10T14:00:00Z" {
		t.Errorf("LatestCreatedAt = %q", r.LatestCreatedAt)
	}
}

func TestResolutionStateMergesAcrossUsers(t *testing.T) {
	bare := initBare(t)
	const reviewID = "R1"
	alice, _ := ulid.New()
	bob, _ := ulid.New()
	root, _ := ulid.New()
	aliceRef := "refs/reviews/" + reviewID + "/users/" + alice
	bobRef := "refs/reviews/" + reviewID + "/users/" + bob
	writeOp(t, bare, aliceRef, alice, []map[string]any{
		{"op": "thread_resolved", "thread_id": root, "created_at": "2026-05-10T12:00:00Z"},
	})
	writeOp(t, bare, bobRef, bob, []map[string]any{
		{"op": "thread_unresolved", "thread_id": root, "created_at": "2026-05-10T13:00:00Z"},
	})

	state, err := ResolutionState(context.Background(), reader(t, bare), reviewID)
	if err != nil {
		t.Fatal(err)
	}
	r := state[root]
	if r.Resolved {
		t.Errorf("Resolved = true; want false (bob's later unresolve wins)")
	}
}

func TestResolutionStateTieBreaksByAuthorThenOpID(t *testing.T) {
	// Same created_at on two different refs: lex-greater author wins.
	bare := initBare(t)
	const reviewID = "R1"
	const ts = "2026-05-10T12:00:00Z"
	root, _ := ulid.New()
	low := "01HVAXTH0000000000000000AA" // author lex order: low < high
	high := "01HVAXTH0000000000000000BB"
	writeOp(t, bare, "refs/reviews/"+reviewID+"/users/"+low, low, []map[string]any{
		{"op": "thread_resolved", "thread_id": root, "created_at": ts},
	})
	writeOp(t, bare, "refs/reviews/"+reviewID+"/users/"+high, high, []map[string]any{
		{"op": "thread_unresolved", "thread_id": root, "created_at": ts},
	})

	state, err := ResolutionState(context.Background(), reader(t, bare), reviewID)
	if err != nil {
		t.Fatal(err)
	}
	if state[root].Resolved {
		t.Errorf("Resolved = true; want false (high-author unresolve breaks the tie)")
	}

	// Same created_at AND same author: lex-greater op_id wins.
	bare2 := initBare(t)
	root2, _ := ulid.New()
	authorULID, _ := ulid.New()
	ref := "refs/reviews/" + reviewID + "/users/" + authorULID
	writeOp(t, bare2, ref, authorULID, []map[string]any{
		{"op": "thread_resolved", "thread_id": root2, "created_at": ts, "op_id": "01HVOP00000000000000000001"},
		{"op": "thread_unresolved", "thread_id": root2, "created_at": ts, "op_id": "01HVOP00000000000000000099"},
	})
	state2, err := ResolutionState(context.Background(), reader(t, bare2), reviewID)
	if err != nil {
		t.Fatal(err)
	}
	if state2[root2].Resolved {
		t.Errorf("Resolved = true; want false (later op_id wins on tie)")
	}
}

func TestApplyAutoUnresolveOnLaterReply(t *testing.T) {
	root := "01HVPARNT00000000000000000"
	reply := "01HVCMTABCDEFGHJKMNPQRSTVZ"
	state := map[string]ThreadResolution{
		root: {Resolved: true, LatestCreatedAt: "2026-05-10T12:00:00Z"},
	}
	comments := []Comment{
		{ID: root, CreatedAt: "2026-05-10T11:00:00Z"},
		{ID: reply, ParentID: root, CreatedAt: "2026-05-10T13:00:00Z"},
	}
	out := ApplyAutoUnresolve(comments, state)
	if r := out[root]; r.Resolved {
		t.Errorf("Resolved = true; want false (reply trumps)")
	}
}

func TestApplyAutoUnresolveLeavesEarlierReply(t *testing.T) {
	root := "01HVPARNT00000000000000000"
	reply := "01HVCMTABCDEFGHJKMNPQRSTVZ"
	state := map[string]ThreadResolution{
		root: {Resolved: true, LatestCreatedAt: "2026-05-10T13:00:00Z"},
	}
	comments := []Comment{
		{ID: root, CreatedAt: "2026-05-10T11:00:00Z"},
		{ID: reply, ParentID: root, CreatedAt: "2026-05-10T12:00:00Z"},
	}
	out := ApplyAutoUnresolve(comments, state)
	if r := out[root]; !r.Resolved {
		t.Errorf("Resolved = false; want true (reply pre-dates resolution)")
	}
}

func TestApplyAutoUnresolveLeavesUnresolvedThread(t *testing.T) {
	root := "01HVPARNT00000000000000000"
	reply := "01HVCMTABCDEFGHJKMNPQRSTVZ"
	state := map[string]ThreadResolution{
		root: {Resolved: false, LatestCreatedAt: "2026-05-10T12:00:00Z"},
	}
	comments := []Comment{
		{ID: root, CreatedAt: "2026-05-10T11:00:00Z"},
		{ID: reply, ParentID: root, CreatedAt: "2026-05-10T13:00:00Z"},
	}
	out := ApplyAutoUnresolve(comments, state)
	if r := out[root]; r.Resolved {
		t.Errorf("Resolved = true; want false (was already unresolved)")
	}
}

func TestCollapseResolutionOpsUnresolveStillWorks(t *testing.T) {
	ops := []rawOp{
		{Op: "thread_resolved", ThreadID: "T1", CreatedAt: "2026-05-22T10:00:00Z", Author: "A", OpID: "01"},
		{Op: "thread_unresolved", ThreadID: "T1", CreatedAt: "2026-05-22T11:00:00Z", Author: "A", OpID: "02"},
	}
	state := collapseResolutionOps(ops)
	if state["T1"].Resolved {
		t.Errorf("Resolved = true; want false after thread_unresolved (regression check)")
	}
}
