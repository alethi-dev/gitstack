package projection

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

// TestLGTMStatesMatchesPerReviewState pins that the batch loader agrees with
// LGTMState per review, returns an empty state for a review with no refs, and
// picks up a later withdrawal (the moved ref tip is read again).
func TestLGTMStatesMatchesPerReviewState(t *testing.T) {
	ctx := context.Background()
	bare := initBare(t)
	reviewer, _ := ulid.New()
	other, _ := ulid.New()
	writeOp(t, bare, "refs/reviews/R1/users/"+reviewer, reviewer, []map[string]any{
		{"op": "lgtm_given", "patchset": 1},
	})
	writeOp(t, bare, "refs/reviews/R2/users/"+other, other, []map[string]any{
		{"op": "comment_created", "comment_id": "c1", "body": "hi"},
	})
	// R10 shares R1's prefix; it must not leak into R1's state.
	writeOp(t, bare, "refs/reviews/R10/users/"+other, other, []map[string]any{
		{"op": "lgtm_given", "patchset": 2},
	})

	got, err := LGTMStates(ctx, reader(t, bare), []string{"R1", "R2", "R3"})
	if err != nil {
		t.Fatal(err)
	}
	if l := got["R1"][reviewer]; l.Status != "active" || len(got["R1"]) != 1 {
		t.Errorf("R1 = %+v; want one active LGTM from %s", got["R1"], reviewer)
	}
	if len(got["R2"]) != 0 {
		t.Errorf("R2 = %+v; want no LGTMs (comment only)", got["R2"])
	}
	if s, ok := got["R3"]; !ok || len(s) != 0 {
		t.Errorf("R3 = %+v (present %v); want present and empty", s, ok)
	}
	if _, ok := got["R10"]; ok {
		t.Errorf("R10 was not requested but came back")
	}

	writeOp(t, bare, "refs/reviews/R1/users/"+reviewer, reviewer, []map[string]any{
		{"op": "lgtm_withdrawn"},
	})
	got, err = LGTMStates(ctx, reader(t, bare), []string{"R1"})
	if err != nil {
		t.Fatal(err)
	}
	want, err := LGTMState(ctx, reader(t, bare), "R1")
	if err != nil {
		t.Fatal(err)
	}
	if got["R1"][reviewer].Status != "withdrawn" || want[reviewer].Status != "withdrawn" {
		t.Errorf("after withdrawal: batch %+v, single %+v; want withdrawn from both", got["R1"][reviewer], want[reviewer])
	}
}

// TestSignalStatesCountsOpenThreads pins the batch thread count against the review
// page's rule: roots count, replies don't, a resolved thread drops out
// until a newer reply reopens it, and a moved ref tip is read again.
func TestSignalStatesCountsOpenThreads(t *testing.T) {
	ctx := context.Background()
	bare := initBare(t)
	alice, _ := ulid.New()
	bob, _ := ulid.New()
	writeOp(t, bare, "refs/reviews/R1/users/"+alice, alice, []map[string]any{
		{"op": "comment_created", "comment_id": "t1", "body": "open", "created_at": "2026-09-01T10:00:00Z"},
		{"op": "comment_created", "comment_id": "t2", "body": "resolved", "created_at": "2026-09-01T10:00:01Z"},
	})
	writeOp(t, bare, "refs/reviews/R1/users/"+bob, bob, []map[string]any{
		{"op": "comment_created", "comment_id": "r1", "parent_id": "t1", "body": "reply", "created_at": "2026-09-01T10:01:00Z"},
		{"op": "thread_resolved", "thread_id": "t2", "created_at": "2026-09-01T10:02:00Z"},
	})
	writeOp(t, bare, "refs/reviews/R2/users/"+bob, bob, []map[string]any{
		{"op": "lgtm_given", "patchset": 1},
	})

	got, err := SignalStates(ctx, reader(t, bare), []string{"R1", "R2", "R3"})
	if err != nil {
		t.Fatal(err)
	}
	if got["R1"].OpenThreads != 1 || got["R2"].OpenThreads != 0 || got["R3"].OpenThreads != 0 {
		t.Fatalf("signals = %+v; want open threads R1:1 R2:0 R3:0", got)
	}

	// A reply after the resolution reopens t2.
	writeOp(t, bare, "refs/reviews/R1/users/"+alice, alice, []map[string]any{
		{"op": "comment_created", "comment_id": "r2", "parent_id": "t2", "body": "not done", "created_at": "2026-09-01T10:03:00Z"},
	})
	got, err = SignalStates(ctx, reader(t, bare), []string{"R1"})
	if err != nil {
		t.Fatal(err)
	}
	if got["R1"].OpenThreads != 2 {
		t.Errorf("after reopening reply: R1 = %d; want 2", got["R1"].OpenThreads)
	}
}

// TestOpenThreads pins the open-thread count the stack view shows: only thread
// roots count, and a reply newer than the resolve reopens the thread.
func TestOpenThreads(t *testing.T) {
	const (
		author   = "01HAUTHOR000000000000000000"
		reviewer = "01HREVIEWER00000000000000AA"
		opID     = "01OP000000000000000000000Z"
	)
	tests := []struct {
		name       string
		comments   []Comment
		resolution map[string]ThreadResolution
		want       int
	}{
		{
			name: "a reply is not a thread",
			comments: []Comment{
				{ID: "C1", Author: reviewer, CreatedAt: "2026-07-01T10:00:00Z"},
				{ID: "C2", Author: reviewer, CreatedAt: "2026-07-01T10:01:00Z"},
				{ID: "C3", ParentID: "C1", Author: author, CreatedAt: "2026-07-01T10:02:00Z"},
			},
			resolution: map[string]ThreadResolution{
				"C2": {Resolved: true, LatestCreatedAt: "2026-07-01T10:03:00Z", LatestAuthor: author, LatestOpID: opID},
			},
			want: 1,
		},
		{
			name: "a reply after the resolve reopens the thread",
			comments: []Comment{
				{ID: "C1", Author: reviewer, CreatedAt: "2026-07-01T10:00:00Z"},
				{ID: "C2", ParentID: "C1", Author: reviewer, CreatedAt: "2026-07-01T12:00:00Z"},
			},
			resolution: map[string]ThreadResolution{
				"C1": {Resolved: true, LatestCreatedAt: "2026-07-01T11:00:00Z", LatestAuthor: author, LatestOpID: opID},
			},
			want: 1,
		},
		{name: "no comments", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := OpenThreads(tt.comments, tt.resolution); got != tt.want {
				t.Errorf("OpenThreads = %d; want %d", got, tt.want)
			}
		})
	}
}
