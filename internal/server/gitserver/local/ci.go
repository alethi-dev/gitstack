package local

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// The forge records each CI request in the review store (a ci_requests
// row) naming the requested tip: the source of truth for which GitHub CI
// branches exist.

// RequestCI implements gitserver.GitHub. It runs under the repo lock, so
// the review it checks is the review it records.
func (s *Server) RequestCI(ctx context.Context, repo gitserver.RepoID, reviewID string) (gitserver.CIRequest, error) {
	return s.requestCI(ctx, repo, reviewID, false, "")
}

// RequestLandCI implements gitserver.GitHub.
func (s *Server) RequestLandCI(ctx context.Context, repo gitserver.RepoID, reviewID, tip string) (gitserver.CIRequest, error) {
	return s.requestCI(ctx, repo, reviewID, true, tip)
}

// requestCI records a CI request; forLand is a writer's land of a lane or
// approval of its CI (RequestLandCI), the only request a lane review or a
// pull request's review may have. A tip other than "" must be the review's
// latest, as it reads under the lock; a pull request's review must name its
// tip.
func (s *Server) requestCI(ctx context.Context, repo gitserver.RepoID, reviewID string, forLand bool, want string) (_ gitserver.CIRequest, err error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.RequestCI", attribute.String("repo", repo.String()))
	defer endSpan()
	if !reviewid.Valid(reviewID) {
		return gitserver.CIRequest{}, fmt.Errorf("invalid review_id %q", reviewID)
	}
	bare, err := s.path(repo)
	if err != nil {
		return gitserver.CIRequest{}, err
	}
	defer s.touchSize(repo, bare)
	var owed []gitserver.Event
	defer func() { s.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, repo, bare)
	if err != nil {
		return gitserver.CIRequest{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return gitserver.CIRequest{}, err
	}
	defer h.Close()
	// CI runs on the review's latest tip: one a push still owes is recorded
	// first, so the request names it rather than the tip before it.
	if owed, err = catchUpReviews(ctx, h, repo, bare, "", reviewID); err != nil {
		return gitserver.CIRequest{}, catchUpRefusal(err)
	}

	rev, _, err := h.LoadReview(ctx, reviewID)
	if errors.Is(err, store.ErrNotFound) {
		return gitserver.CIRequest{}, gitserver.ErrReviewNotFound
	}
	if err != nil {
		return gitserver.CIRequest{}, &gitserver.StepError{Step: "load", Err: err}
	}
	if rev.Status != store.StatusOpen || len(rev.Patchsets) == 0 {
		return gitserver.CIRequest{}, &gitserver.Refusal{Code: "not_open", Message: "review is not open"}
	}
	lane := refs.IsLaneKey(rev.BranchName)
	// A pull request's head is an outsider's code, often a fork's, that
	// GitHub moves. Its gh-pr/<n> branch never reaches the mirror; only
	// the tip a writer approved does, as its CI branch.
	pr := rev.Origin == "github-pr"
	if pr && !forLand {
		return gitserver.CIRequest{}, &gitserver.Refusal{Code: "pr_ci",
			Message: "a pull request's review runs CI only on a maintainer's approval of its latest tip"}
	}
	if pr && want == "" {
		// Only the tip a writer approved runs; an unpinned request never
		// pushes a pull request's head.
		return gitserver.CIRequest{}, &gitserver.Refusal{Code: "tip_required",
			Message: "a pull request's review runs CI only on a maintainer's approval of its latest tip"}
	}
	if lane && !forLand {
		// A CI request pushes the tip to the GitHub mirror, whose
		// workflows run with the repo's secrets. A contributor's lane
		// reaches GitHub only when a maintainer lands it or approves its
		// CI (RequestLandCI).
		return gitserver.CIRequest{}, &gitserver.Refusal{Code: "lane_ci",
			Message: "a contributor's lane runs CI only when a maintainer lands it or approves its CI"}
	}
	if !lane && !pr && forLand {
		return gitserver.CIRequest{}, &gitserver.Refusal{Code: "not_a_lane", Message: reviewID + " is not in a contributor's lane"}
	}
	tip := rev.Patchsets[len(rev.Patchsets)-1].TipSHA
	if want != "" && want != tip {
		// A push moved the review since the caller read it: what it let
		// run is not what would run.
		return gitserver.CIRequest{}, &gitserver.Refusal{Code: "tip_moved",
			Message: fmt.Sprintf("%s has a new patchset since its CI was approved; approve it again", reviewID)}
	}
	head, err := refs.ReadTip(ctx, bare, refs.StackTipRef(rev.BranchName))
	if err != nil && !errors.Is(err, refs.ErrNoSuchRef) {
		return gitserver.CIRequest{}, &gitserver.StepError{Step: "branch_ref", Err: err}
	}
	// A lane's head and a pull request's gh-pr/<n> are on no mirror, so CI
	// never runs on them by themselves.
	if head == tip && !lane && !pr {
		return gitserver.CIRequest{}, &gitserver.Refusal{Code: "ci_branch_head",
			Message: fmt.Sprintf("%s is the head of branch %s, so CI already runs on it", reviewID, rev.BranchName)}
	}
	// A newer tip replaces an older request.
	prev, err := h.CIRequest(ctx, reviewID)
	if err != nil {
		return gitserver.CIRequest{}, err
	}
	if prev != tip {
		if err := store.Apply(ctx, h, func(w store.Writer) error {
			return w.SetCIRequest(ctx, reviewID, tip, prev)
		}); err != nil {
			return gitserver.CIRequest{}, err
		}
	}
	return gitserver.CIRequest{ReviewID: reviewID, Branch: rev.BranchName, TipSHA: tip, Already: prev == tip}, nil
}

// CIRequests implements gitserver.GitHub.
func (s *Server) CIRequests(ctx context.Context, repo gitserver.RepoID) (map[string]string, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.CIRequests", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (map[string]string, error) {
		return ciRequests(ctx, repo, bare)
	})
}

func ciRequests(ctx context.Context, repo gitserver.RepoID, bare string) (map[string]string, error) {
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return nil, err
	}
	defer h.Close()
	return h.CIRequests(ctx)
}

// StaleCIRequests implements gitserver.GitHub: the requests whose review is
// gone, no longer open, or has a latest patchset past the requested tip. A
// request whose review cannot be read is logged and left out.
func (s *Server) StaleCIRequests(ctx context.Context, repo gitserver.RepoID) (map[string]string, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.StaleCIRequests", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (map[string]string, error) {
		h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
		if err != nil {
			return nil, err
		}
		defer h.Close()
		reqs, err := h.CIRequests(ctx)
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(reqs))
		for reviewID := range reqs {
			if reviewid.Valid(reviewID) {
				ids = append(ids, reviewID)
			}
		}
		// The requests' records, in one read. A record that cannot be read
		// fails the list; then each is read alone, so only it is left out.
		byID := make(map[string]*store.Review, len(ids))
		recs, err := h.ListReviewRecords(ctx, store.Filter{ReviewIDs: ids})
		batched := err == nil
		for _, r := range recs {
			byID[r.Review.ReviewID] = r.Review
		}
		stale := map[string]string{}
		for _, reviewID := range ids {
			rev := byID[reviewID]
			if !batched {
				r, _, err := h.LoadReview(ctx, reviewID)
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					log.WarnContext(ctx, "ci runs: load review", "repo", repo.String(), "review", reviewID, "err", err)
					continue
				}
				rev = r
			}
			if sha := reqs[reviewID]; ciRequestStale(rev, sha) {
				stale[reviewID] = sha
			}
		}
		return stale, nil
	})
}

// ciRequestStale reports whether a CI request for sha is stale against its
// review's record rev: the review is gone (nil), no longer open, or its
// latest patchset is past sha.
func ciRequestStale(rev *store.Review, sha string) bool {
	if rev == nil || rev.Status != store.StatusOpen || len(rev.Patchsets) == 0 {
		return true
	}
	return rev.Patchsets[len(rev.Patchsets)-1].TipSHA != sha
}

// DropCIRequest implements gitserver.GitHub.
func (s *Server) DropCIRequest(ctx context.Context, repo gitserver.RepoID, reviewID, sha string) error {
	ctx, endSpan := tracing.Start(ctx, "gitserver.DropCIRequest", attribute.String("repo", repo.String()))
	defer endSpan()
	if !reviewid.Valid(reviewID) {
		return fmt.Errorf("invalid review_id %q", reviewID)
	}
	bare, err := s.path(repo)
	if err != nil {
		return err
	}
	err = s.writeReviews(ctx, repo, func(h *store.Handle) error {
		return store.Apply(ctx, h, func(w store.Writer) error {
			return w.DropCIRequest(ctx, reviewID, sha)
		})
	})
	if err == nil {
		s.touchSize(repo, bare)
	}
	return err
}
