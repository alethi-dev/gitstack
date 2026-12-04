package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// handleReviewsRebase serves POST .../reviews/{review_id}/rebase. The git
// side (gitserver.Stacks.Rebase) replays the review's slice onto its correct
// base server-side (the bottom review onto `onto`, an upper review onto the
// current tip of the review below it), appends a rebase patchset, and — when
// the review is the top of the stack — advances the branch ref. The client
// (gs review rebase [--stack]) then adopts the rewritten history via gs sync.
// A textual conflict flags the review needs_rebase and returns 409 so the
// author resolves that one review by hand.
//
// With retarget set (gs review rebase --stack --onto <branch>), onto must be
// a branch and the review the bottom of its stack: besides the rebase, every
// open review on the branch and the branch manifest take onto as the stack's
// base, so the stack lands into it from now on. The base is validated like a
// pushed one before anything is rewritten, and it is recorded even when the
// rebase conflicts: the author then resolves onto the new base.
func (s *Server) handleReviewsRebase(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Onto     string `json:"onto"`
		Retarget bool   `json:"retarget"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	actor := ""
	if u := ctxUser(r); u != nil {
		actor = u.ULID
	}
	res, err := s.gitStacks().Rebase(r.Context(), gitserver.RebaseRequest{
		Repo:          repoRec.RepoID(),
		ReviewID:      reviewID,
		Onto:          req.Onto,
		Retarget:      req.Retarget,
		DefaultBranch: repoRec.BaseBranch(),
		ActorULID:     actor,
	})
	if err != nil {
		writeStackErr(r.Context(), w, "rebase", err)
		return
	}
	branch := res.Branch
	if res.BaseBranch != "" {
		s.publishReviewEventOnBranch(repoRec.RepoID(), branch, reviewID, "review.stack_changed",
			map[string]any{"review_id": reviewID, "branch": branch, "base_branch": res.BaseBranch})
	}
	if len(res.NeedsRebase) > 0 {
		files := res.NeedsRebase[0].Files
		s.publishReviewEventOnBranch(repoRec.RepoID(), branch, reviewID, "review.needs_rebase",
			map[string]any{"review_id": reviewID, "conflicting_files": files})
		msg := "rebase hit a conflict; resolve " + reviewID + " locally and gs push"
		details := map[string]any{"review_id": reviewID, "conflicting_files": files}
		if res.BaseBranch != "" {
			// The base is recorded; gs sync replays the stack onto it locally
			// and pauses on the conflict.
			msg = "the stack now lands into " + res.BaseBranch + " but " + reviewID + " conflicts with it; run gs sync, resolve, then gs sync --continue"
			details["base_branch"] = res.BaseBranch
		}
		writeErrDetails(w, 409, "needs_rebase", msg, details)
		return
	}
	if !res.NoOp {
		s.publishReviewEventOnBranch(repoRec.RepoID(), branch, reviewID, "review.restacked",
			map[string]any{"review_id": reviewID, "new_patchset": res.Patchset, "new_tip": res.TipSHA})
	} else if res.Cleared {
		// The slice was already current but a stale needs_rebase flag was cleared;
		// tell subscribers so the UI stops showing the review as needing a rebase.
		s.publishReviewEventOnBranch(repoRec.RepoID(), branch, reviewID, "review.restacked",
			map[string]any{"review_id": reviewID, "new_tip": res.TipSHA})
	}
	writeJSON(w, 200, map[string]any{
		"review_id":    reviewID,
		"new_tip":      res.TipSHA,
		"new_patchset": res.Patchset,
		"no_op":        res.NoOp,
		"base_branch":  res.BaseBranch,
	})
}

// handleReviewsSplit serves POST .../reviews/{review_id}/split.
func (s *Server) handleReviewsSplit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AtCommitSHA  string `json:"at_commit_sha"`
		NewTitle     string `json:"new_title"`
		NewMergeKind string `json:"new_merge_kind"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	if req.AtCommitSHA == "" {
		writeErr(w, 400, "bad_request", "at_commit_sha is required")
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	authorULID, _ := AuthorULID(r.Context())
	change, err := s.gitStacks().SplitReview(r.Context(), gitserver.SplitRequest{
		Repo:      repoRec.RepoID(),
		ReviewID:  reviewID,
		AtSHA:     req.AtCommitSHA,
		Title:     req.NewTitle,
		MergeKind: req.NewMergeKind,
		ActorULID: authorULID,
	})
	if err != nil {
		writeStackErr(r.Context(), w, "split", err)
		return
	}
	newRec := change.Reviews[0].Review
	s.publishReviewEventOnBranch(repoRec.RepoID(), change.Branch,
		reviewID, "review.stack_changed",
		map[string]any{"review_id": reviewID, "new_review_id": newRec.ReviewID, "branch": change.Branch})
	writeJSON(w, 200, map[string]any{
		"new_review_id":     newRec.ReviewID,
		"position_in_stack": newRec.PositionInStack,
	})
}

// handleReviewsRetitle serves POST .../reviews/{review_id}/retitle. It updates
// the review's title in place — the only way to set a title after creation,
// e.g. for a review carved with an empty title by `gs review split`.
func (s *Server) handleReviewsRetitle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		NewTitle string `json:"new_title"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	if req.NewTitle == "" {
		writeErr(w, 400, "bad_request", "new_title is required")
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	// The git side serializes the edit against concurrent lifecycle edits
	// with the repo lock, mirroring split/merge.
	rec, err := s.reviewWrites.EditReview(r.Context(), gitserver.EditReviewRequest{
		Repo: repoID(repoRec), ReviewID: reviewID, ActorULID: actorULID(r), Title: &req.NewTitle,
	})
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	}
	if err != nil && writeOpRefusal(w, err) {
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "retitle", err)
		return
	}
	s.publishReviewEventOnBranch(repoRec.RepoID(), rec.Review.BranchName,
		reviewID, "review.retitled",
		map[string]any{"review_id": reviewID, "title": req.NewTitle})
	writeJSON(w, 200, map[string]any{"review_id": reviewID, "title": req.NewTitle})
}

// handleReviewsMergeAdjacent serves POST .../reviews/merge_adjacent.
func (s *Server) handleReviewsMergeAdjacent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LowerReviewID string `json:"lower_review_id"`
		UpperReviewID string `json:"upper_review_id"`
		NewTitle      string `json:"new_title"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	if !reviewid.Valid(req.LowerReviewID) || !reviewid.Valid(req.UpperReviewID) {
		writeErr(w, 400, "bad_request", "lower_review_id, upper_review_id required")
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	actor, _ := AuthorULID(r.Context())
	change, err := s.gitStacks().FoldReviews(r.Context(), gitserver.FoldRequest{
		Repo:      repoRec.RepoID(),
		Lower:     req.LowerReviewID,
		Upper:     req.UpperReviewID,
		Title:     req.NewTitle,
		ActorULID: actor,
	})
	if err != nil {
		writeStackErr(r.Context(), w, "merge_adjacent", err)
		return
	}
	// Mirror the abandon handler's fan-out: the upper review is gone and the
	// stack composition changed, so both review pages and branch views must
	// revalidate.
	s.publishReviewEventOnBranch(repoRec.RepoID(), change.Branch,
		req.UpperReviewID, "review.abandoned",
		map[string]any{"review_id": req.UpperReviewID})
	s.publishReviewEventOnBranch(repoRec.RepoID(), change.Branch,
		req.LowerReviewID, "review.stack_changed",
		map[string]any{"review_id": req.LowerReviewID, "merged_review_id": req.UpperReviewID, "branch": change.Branch})
	writeJSON(w, 200, map[string]any{"merged_review_id": req.LowerReviewID})
}

// handleReviewsReorder serves POST .../reviews/reorder.
func (s *Server) handleReviewsReorder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Branch string   `json:"branch"`
		Order  []string `json:"order"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	if req.Branch == "" || len(req.Order) == 0 {
		writeErr(w, 400, "bad_request", "branch, order required")
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	actor, _ := AuthorULID(r.Context())
	if _, err := s.gitStacks().ReorderStack(r.Context(), gitserver.ReorderRequest{
		Repo:      repoRec.RepoID(),
		Branch:    req.Branch,
		Order:     req.Order,
		ActorULID: actor,
	}); err != nil {
		writeStackErr(r.Context(), w, "reorder", err)
		return
	}
	// One stack_changed per review topic (each open review page subscribes to
	// its own review), with the branch topic attached to the first publish only
	// so branch subscribers hear it exactly once.
	for i, id := range req.Order {
		branchTopic := ""
		if i == 0 {
			branchTopic = req.Branch
		}
		s.publishReviewEventOnBranch(repoRec.RepoID(), branchTopic,
			id, "review.stack_changed",
			map[string]any{"review_id": id, "branch": req.Branch})
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// handleReviewsAddReviewer serves POST .../reviews/{review_id}/reviewers.
func (s *Server) handleReviewsAddReviewer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ReviewerULID string `json:"reviewer_ulid"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) || req.ReviewerULID == "" {
		writeErr(w, 400, "bad_request", "review_id, reviewer_ulid required")
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	// Entries are ULIDs: a handle (what gs review reviewers --add sends,
	// usually) is resolved to its user here. A value that names no user is
	// kept as written. The event names the reviewer as the request did, as
	// the remove's does.
	entry := req.ReviewerULID
	if u, _, ok := reviewpolicy.UserResolver(r.Context(), s.users)(entry); ok {
		entry = u
	}
	// The git side serializes the edit with lands and lifecycle edits, like
	// retitle: an unlocked record write can fail a land's snapshot CAS after
	// the base moved.
	rec, err := s.reviewWrites.EditReview(r.Context(), gitserver.EditReviewRequest{
		Repo: repoID(repoRec), ReviewID: reviewID, ActorULID: actorULID(r), AddReviewers: []string{entry},
	})
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	}
	if err != nil && writeOpRefusal(w, err) {
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "add_reviewer", err)
		return
	}
	s.publishReviewEventOnBranch(repoRec.RepoID(), rec.Review.BranchName,
		reviewID, "reviewer.added",
		map[string]any{"review_id": reviewID, "reviewer": req.ReviewerULID})
	writeJSON(w, 200, map[string]any{"ok": true})
}

// handleReviewsRemoveReviewer serves DELETE .../reviews/{review_id}/reviewers/{reviewer_ulid}.
func (s *Server) handleReviewsRemoveReviewer(w http.ResponseWriter, r *http.Request) {
	reviewID := chi.URLParam(r, "review_id")
	reviewerULID := chi.URLParam(r, "reviewer_ulid")
	if !reviewid.Valid(reviewID) || reviewerULID == "" {
		writeErr(w, 400, "bad_request", "review_id, reviewer_ulid required")
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	// Entries written before they became ULIDs may be handles, so remove
	// every entry naming the same user, whichever spelling either side used. Which
	// stored entries those are is resolved here, against the users store,
	// from the record as read; the git side then drops exactly them,
	// serialized like handleReviewsAddReviewer. A spelling added between the
	// read and the write is kept, as if added just after the removal.
	loaded, err := s.reviews.Review(r.Context(), repoID(repoRec), reviewID)
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "remove_reviewer", err)
		return
	}
	rec, err := s.reviewWrites.EditReview(r.Context(), gitserver.EditReviewRequest{
		Repo: repoID(repoRec), ReviewID: reviewID, ActorULID: actorULID(r),
		RemoveReviewers: reviewerSpellings(reviewpolicy.UserResolver(r.Context(), s.users), loaded.Review.ReviewerULIDs, reviewerULID),
	})
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	}
	if err != nil && writeOpRefusal(w, err) {
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "remove_reviewer", err)
		return
	}
	s.publishReviewEventOnBranch(repoRec.RepoID(), rec.Review.BranchName,
		reviewID, "reviewer.removed",
		map[string]any{"review_id": reviewID, "reviewer": reviewerULID})
	writeJSON(w, 200, map[string]any{"ok": true})
}

// reviewerSpellings returns the reviewer entries that name the same user as
// spelled: spelled itself, and each entry resolve maps to the user spelled
// resolves to (a ULID matches only its own user; a handle matches in any
// case).
func reviewerSpellings(resolve func(string) (string, string, bool), entries []string, spelled string) []string {
	out := []string{spelled}
	target, _, _ := resolve(spelled)
	for _, u := range entries {
		if u == spelled {
			continue
		}
		if uid, _, ok := resolve(u); ok && target != "" && uid == target {
			out = append(out, u)
		}
	}
	return out
}
