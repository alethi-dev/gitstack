package local

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestSetReadyLine moves the line on the fixture's "stack" branch (R1, R2)
// and reads it back through every read that serves it.
func TestSetReadyLine(t *testing.T) {
	s, _, _ := newReviewFixture(t)
	ctx := context.Background()
	move := func(id string, ready bool) gitserver.ReadyLineResult {
		t.Helper()
		res, err := s.SetReadyLine(ctx, gitserver.ReadyLineRequest{Repo: fixtureRepo, ReviewID: id, Ready: ready, ActorULID: reviewfixture.Writer})
		if err != nil {
			t.Fatalf("SetReadyLine(%s, %v): %v", id, ready, err)
		}
		return res
	}
	newly := func(res gitserver.ReadyLineResult) []string {
		var ids []string
		for _, r := range res.NewlyReady {
			ids = append(ids, r.Review.ReviewID)
		}
		return ids
	}
	reads := func(want string) {
		t.Helper()
		bm, err := s.BranchManifest(ctx, gitserver.BranchManifestRequest{Repo: fixtureRepo, Branch: "stack", DefaultBranch: "main"})
		if err != nil || bm.ReadyThrough != want {
			t.Errorf("BranchManifest ReadyThrough = %q, %v; want %q", bm.ReadyThrough, err, want)
		}
		sv, err := s.Stack(ctx, fixtureRepo, "stack")
		if err != nil || sv.ReadyThrough != want {
			t.Errorf("Stack ReadyThrough = %q, %v; want %q", sv.ReadyThrough, err, want)
		}
		snap, err := s.Snapshot(ctx, gitserver.SnapshotRequest{Repo: fixtureRepo, ReviewID: "R2"})
		if err != nil || snap.ReadyThrough != want {
			t.Errorf("Snapshot ReadyThrough = %q, %v; want %q", snap.ReadyThrough, err, want)
		}
		rs, err := s.ReadyReviews(ctx, fixtureRepo, "stack")
		if err != nil || rs.ReadyThrough() != want || len(rs.Reviews) != 2 {
			t.Errorf("ReadyReviews = %+v, %v; want ready through %q of 2", rs, err, want)
		}
	}

	reads("")
	etag := func() string {
		t.Helper()
		snap, err := s.Snapshot(ctx, gitserver.SnapshotRequest{Repo: fixtureRepo, ReviewID: "R2"})
		if err != nil {
			t.Fatal(err)
		}
		return snap.ETag
	}
	before := etag()

	res := move("R1", true)
	if res.Branch != "stack" || res.Before != "" || res.ReadyThrough != "R1" || len(newly(res)) != 1 || newly(res)[0] != "R1" {
		t.Errorf("ready R1 = %+v (newly %v)", res, newly(res))
	}
	reads("R1")
	if etag() == before {
		t.Error("the review ETag did not move with the ready line")
	}
	rs, _ := s.ReadyReviews(ctx, fixtureRepo, "stack")
	if !rs.IsReady("R1") || rs.IsReady("R2") {
		t.Errorf("IsReady R1, R2 = %v, %v; want true, false", rs.IsReady("R1"), rs.IsReady("R2"))
	}

	res = move("R2", true)
	if res.Before != "R1" || len(newly(res)) != 1 || newly(res)[0] != "R2" {
		t.Errorf("ready R2 = %+v (newly %v)", res, newly(res))
	}
	reads("R2")

	res = move("R2", false)
	if res.Before != "R2" || res.ReadyThrough != "R1" || len(res.NewlyReady) != 0 {
		t.Errorf("draft R2 = %+v", res)
	}
	reads("R1")
	res = move("R1", false)
	if res.ReadyThrough != "" {
		t.Errorf("draft R1 = %+v; want nothing ready", res)
	}
	reads("")

	_, err := s.SetReadyLine(ctx, gitserver.ReadyLineRequest{Repo: fixtureRepo, ReviewID: "R4", Ready: true})
	var refusal *gitserver.Refusal
	if !errors.As(err, &refusal) || refusal.Code != "not_open" {
		t.Errorf("ready on landed R4: err = %v; want not_open", err)
	}
	if _, err := s.SetReadyLine(ctx, gitserver.ReadyLineRequest{Repo: fixtureRepo, ReviewID: "R99", Ready: true}); !errors.Is(err, gitserver.ErrReviewNotFound) {
		t.Errorf("ready on R99: err = %v; want ErrReviewNotFound", err)
	}
}

// A land request raises the stack's ready line to its top even when the
// app refuses the plan (a missing LGTM), and says so in the refusal; one
// refused before it reads the stack moves nothing.
func TestLandRequestRaisesReadyLine(t *testing.T) {
	for _, tc := range []struct {
		stage gitserver.LandStage
		want  string
	}{
		{gitserver.LandStarting, ""},
		{gitserver.LandPlanned, "R1"},
	} {
		t.Run(string(tc.stage), func(t *testing.T) {
			root, bare, _, _ := landRepo(t)
			v := gitserver.Verdict{Status: 409, Code: "no_lgtm", Message: "needs 1 more LGTM"}
			cb := &fakeCallbacks{refuse: map[gitserver.LandStage]gitserver.Verdict{tc.stage: v}}
			_, err := NewStacks(root, StacksConfig{}, cb).Land(context.Background(), landReq())
			var se *gitserver.StackError
			if !errors.As(err, &se) {
				t.Fatalf("err = %v; want a refusal", err)
			}
			if got, _ := se.Details["ready_raised"].(string); got != tc.want {
				t.Errorf("ready_raised = %q; want %q", got, tc.want)
			}
			h := storetest.MustOpen(t, bare)
			line, err := h.ReadyLine(context.Background(), "feat")
			if err != nil || line != tc.want {
				t.Errorf("line = %q, %v; want %q", line, err, tc.want)
			}
		})
	}
}
