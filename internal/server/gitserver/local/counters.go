package local

import (
	"context"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// errNoRepoAdmin refuses a repair of a repo's review rows on a server with
// no review database wired.
var errNoRepoAdmin = &gitserver.Refusal{Code: "review_storage_unavailable",
	Message: "no review database is wired, so the repo's review rows cannot be reached"}

// raiseCounters is RepairRaiseCounters: the review database's counters past
// every review number the repo's patchset pins and manifests name and
// floor, and its push counter past every P<n> its records hold.
func (s *Server) raiseCounters(ctx context.Context, repo gitserver.RepoID, bare string, floor int) (_ *gitserver.ReviewCountersReport, err error) {
	c := store.RepoAdmins()
	if c == nil {
		return nil, errNoRepoAdmin
	}
	wl, err := lockRepo(ctx, repo, bare)
	if err != nil {
		return nil, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	review, err := store.PinnedReviewNumber(ctx, bare)
	if err != nil {
		return nil, err
	}
	review = max(review, floor)
	push := 0
	sr := store.Repo{ID: repo.ID, Bare: bare}
	h, err := store.Open(ctx, sr)
	if err != nil {
		return nil, err
	}
	_, err = h.ScanReviewRecords(ctx, func(r store.Record) {
		if n := reviewNumber(r.Review.ReviewID); n > review {
			review = n
		}
		for _, p := range r.Review.Patchsets {
			if n := pushNumber(p.BranchPushID); n > push {
				push = n
			}
		}
	})
	h.Close()
	if err != nil {
		return nil, err
	}
	if err := c.RaiseCounters(ctx, sr, review, push); err != nil {
		return nil, err
	}
	st, err := c.State(ctx, sr)
	if err != nil {
		return nil, err
	}
	return &gitserver.ReviewCountersReport{NextReview: st.NextReview, NextPush: st.NextPush}, nil
}

// reviewNumber is the n of R<n>, 0 for anything else.
func reviewNumber(id string) int {
	var n int
	if _, err := fmt.Sscanf(id, "R%d", &n); err != nil || fmt.Sprintf("R%d", n) != id {
		return 0
	}
	return n
}

// pushNumber is the n of a P<n> push id, 0 for anything else.
func pushNumber(id string) int {
	var n int
	if _, err := fmt.Sscanf(id, "P%d", &n); err != nil || fmt.Sprintf("P%d", n) != id {
		return 0
	}
	return n
}
