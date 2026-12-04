package policy

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// pushedReview is a review by author whose patchsets (kind, pusher) are
// in order.
func pushedReview(author string, patchsets ...[2]string) *store.Review {
	rev := &store.Review{ReviewID: "R1", AuthorULID: author}
	for i, p := range patchsets {
		rev.Patchsets = append(rev.Patchsets, store.Patchset{Num: i + 1, Kind: p[0], PushedByULID: p[1]})
	}
	return rev
}

// TestReviewAuthorsCountsContentPushers: whoever pushed content to a
// review (any patchset but a rebase, which keeps the review's own change)
// counts as one of its authors, once, after the recorded author and the
// PR's authors.
func TestReviewAuthorsCountsContentPushers(t *testing.T) {
	rev := pushedReview("author",
		[2]string{store.PatchsetKindInitial, "author"},
		[2]string{store.PatchsetKindForcePush, "w1"},
		[2]string{store.PatchsetKindRebase, "w2"},
		[2]string{store.PatchsetKindFastForward, "w3"},
		[2]string{store.PatchsetKindForcePush, "w1"},
		[2]string{store.PatchsetKindRebase, "server"},
		[2]string{store.PatchsetKindForcePush, ""},
	)
	if got, want := ReviewAuthors(rev, []string{"pr"}), []string{"author", "pr", "w1", "w3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ReviewAuthors = %v; want %v", got, want)
	}
}

// TestPusherCannotApproveTheirPush pins that a writer cannot approve code
// they pushed into someone else's review (or a contributor's lane): their
// LGTM does not count, they are not waited on as a requested reviewer, and
// the approvers left are counted without them. A rebase they pushed is not
// new content and leaves their LGTM counting.
func TestPusherCannotApproveTheirPush(t *testing.T) {
	one := DefaultFile()
	one.Approvals.MinLGTMs, one.HasApprovals = 1, true
	strict := one
	strict.Approvals.RequireRequestedReviewers = true

	for _, tt := range []struct {
		name       string
		file       File
		rev        *store.Review
		lgtms      []string
		requested  []string
		touches    bool
		code       string
		have       int
		waiting    []string
		unmeetable bool
	}{
		{name: "pusher's LGTM does not count", file: one,
			rev:   pushedReview("author", [2]string{store.PatchsetKindInitial, "author"}, [2]string{store.PatchsetKindForcePush, "w1"}),
			lgtms: []string{"w1"}, code: CodeNoLGTM},
		{name: "an earlier push still counts after the author pushes again", file: one,
			rev: pushedReview("author", [2]string{store.PatchsetKindInitial, "author"}, [2]string{store.PatchsetKindForcePush, "w1"},
				[2]string{store.PatchsetKindFastForward, "author"}),
			lgtms: []string{"w1"}, code: CodeNoLGTM},
		{name: "another writer's LGTM counts", file: one,
			rev:   pushedReview("author", [2]string{store.PatchsetKindInitial, "author"}, [2]string{store.PatchsetKindForcePush, "w1"}),
			lgtms: []string{"w1", "w2"}, have: 1},
		{name: "a rebase is not new content", file: one,
			rev:   pushedReview("author", [2]string{store.PatchsetKindInitial, "author"}, [2]string{store.PatchsetKindRebase, "w1"}),
			lgtms: []string{"w1"}, have: 1},
		{name: "pusher is not waited on", file: strict,
			rev:   pushedReview("author", [2]string{store.PatchsetKindInitial, "author"}, [2]string{store.PatchsetKindForcePush, "w1"}),
			lgtms: []string{"w2"}, requested: []string{"w1"}, have: 1},
		{name: "owner's push to a policy file needs another owner", file: DefaultFile(),
			rev:   pushedReview("author", [2]string{store.PatchsetKindInitial, "author"}, [2]string{store.PatchsetKindForcePush, "owner"}),
			lgtms: []string{"owner"}, touches: true, code: CodeOwnersApproval},
		{name: "lane: maintainer's push, only they could approve", file: one,
			rev: func() *store.Review {
				r := pushedReview("contrib", [2]string{store.PatchsetKindInitial, "contrib"}, [2]string{store.PatchsetKindForcePush, "w1"})
				r.BranchName = refs.LaneStack("01HQABCDEFGHJKMNPQRSTVWXYZ", "fix").Key()
				return r
			}(),
			lgtms: []string{"w1"}, code: CodeNoLGTM},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.rev.ReviewerULIDs = tt.requested
			in := ApprovalInput{Repo: approvalsRepo, Review: tt.rev, LGTMs: lgtms(tt.lgtms...), ResolveUser: resolveTest, TouchesPolicy: touches(tt.touches)}
			st, err := EvaluateApprovals(tt.file, in, nil)
			if err != nil {
				t.Fatal(err)
			}
			if st.Code != tt.code || st.LGTMs != tt.have || !reflect.DeepEqual(st.Waiting, tt.waiting) {
				t.Fatalf("status = %+v; want code %q, %d LGTMs, waiting %v", st, tt.code, tt.have, tt.waiting)
			}
		})
	}
}

// TestPusherUnmeetable: when the only writer who could approve a review
// is the one who pushed content to it, the review can't be approved as the
// repo stands (Unmeetable), so the hint offers the owner's land instead of
// waiting on them. Their rebase leaves them able to approve.
func TestPusherUnmeetable(t *testing.T) {
	f := DefaultFile()
	f.Approvals.MinLGTMs, f.HasApprovals = 1, true
	repo := &registry.Repo{OwnerULID: "owner", WriteCollabs: []string{"w1"}}
	for _, tt := range []struct {
		name string
		kind string
		want bool
	}{
		{"w1 pushed content", store.PatchsetKindForcePush, true},
		{"w1 only rebased", store.PatchsetKindRebase, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rev := pushedReview("owner", [2]string{store.PatchsetKindInitial, "owner"}, [2]string{tt.kind, "w1"})
			st, err := EvaluateApprovals(f, ApprovalInput{Repo: repo, Review: rev}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if st.Unmeetable != tt.want {
				t.Fatalf("Unmeetable = %v; want %v (%+v)", st.Unmeetable, tt.want, st)
			}
		})
	}
}

// absorbPatchset is the patchset an abandon of absorbed writes on the
// review above, pushed by actor.
func absorbPatchset(num int, absorbed, actor string) store.Patchset {
	return store.Patchset{Num: num, Kind: store.PatchsetKindForcePush, BranchPushID: "server-abandon-" + absorbed, PushedByULID: actor}
}

// TestReviewAuthorsSkipsTheAbandonAbsorbActor: the patchset an abandon
// writes on the review above moves the abandoned review's commits, which
// its actor did not write, so the actor does not become an author of it.
func TestReviewAuthorsSkipsTheAbandonAbsorbActor(t *testing.T) {
	rev := pushedReview("c", [2]string{store.PatchsetKindInitial, "c"})
	rev.Patchsets = append(rev.Patchsets, absorbPatchset(2, "R2", "owner"))
	if got, want := ReviewAuthors(rev, nil), []string{"c"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ReviewAuthors = %v; want %v", got, want)
	}
}

// TestPRAuthorsLookupAddsAbsorbedReviewAuthors: the authors of a review
// an abandon absorbed (its author and content pushers) are authors of the
// review that absorbed it, followed through absorbs of absorbs; the
// actors of the absorbs are not. A failed load of an absorbed review is
// Lookup's error, and Of finds no one.
func TestPRAuthorsLookupAddsAbsorbedReviewAuthors(t *testing.T) {
	// b pushed into a's R1; a abandoned R1 into R2; owner abandoned R2
	// into R3.
	r1 := pushedReview("a", [2]string{store.PatchsetKindInitial, "a"}, [2]string{store.PatchsetKindForcePush, "b"})
	r1.ReviewID = "R1"
	r2 := pushedReview("a", [2]string{store.PatchsetKindInitial, "a"})
	r2.ReviewID = "R2"
	r2.Patchsets = append(r2.Patchsets, absorbPatchset(2, "R1", "a"))
	r3 := pushedReview("a", [2]string{store.PatchsetKindInitial, "a"})
	r3.ReviewID = "R3"
	r3.Patchsets = append(r3.Patchsets, absorbPatchset(2, "R2", "owner"))
	reviews := map[string]*store.Review{"R1": r1, "R2": r2, "R3": r3}
	loads := 0
	load := func(_ context.Context, id string) (*store.Review, error) {
		loads++
		if rev, ok := reviews[id]; ok {
			return rev, nil
		}
		return nil, errors.New("no review " + id)
	}
	ctx := context.Background()
	got, err := NewPRAuthors(nil).WithReviews(load).Lookup(ctx, r3)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Lookup(R3) = %v; want %v", got, want)
	}
	if got, want := ReviewAuthors(r3, got), []string{"a", "b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ReviewAuthors(R3) = %v; want %v", got, want)
	}
	if loads != 2 {
		t.Errorf("loaded %d reviews; want R2 and R1", loads)
	}
	// An absorb cycle (no stack makes one) ends.
	r1.Patchsets = append(r1.Patchsets, absorbPatchset(3, "R3", "a"))
	if _, err := NewPRAuthors(nil).WithReviews(load).Lookup(ctx, r3); err != nil {
		t.Fatalf("absorb cycle: %v", err)
	}

	delete(reviews, "R1")
	if _, err := NewPRAuthors(nil).WithReviews(load).Lookup(ctx, r3); err == nil {
		t.Error("a failed load of an absorbed review: Lookup succeeded")
	}
	if got := NewPRAuthors(nil).WithReviews(load).Of(ctx, r3); got != nil {
		t.Errorf("a failed load of an absorbed review: Of = %v; want none", got)
	}
	if got, err := NewPRAuthors(nil).Lookup(ctx, r3); got != nil || err != nil {
		t.Errorf("no loader: Lookup = %v, %v; want none", got, err)
	}
}
