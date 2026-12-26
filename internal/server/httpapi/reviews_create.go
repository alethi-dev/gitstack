package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// handleReviewsCreate serves POST /api/v1/repos/{ns}/{name}/reviews (design §5).
//
// v1 implementation note: the git side (gitserver.Stacks.CarveReview)
// validates the branch ref exists, then allocates a Review record. It does
// NOT allocate a patchset — that's the pre-receive hook's job on the next
// `gs push` (design §5 Note).
func (s *Server) handleReviewsCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Branch       string `json:"branch"`
		Title        string `json:"title"`
		MergeKind    string `json:"merge_kind"`
		SliceBaseSHA string `json:"slice_base_sha"`
		SliceTipSHA  string `json:"slice_tip_sha"`
		// Base is the branch the stack lands into. Optional: it names the
		// base of a branch's first review; later reviews inherit the stack's
		// base, and naming a different one is refused.
		Base string `json:"base"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	if req.Branch == "" {
		writeErr(w, 400, "bad_request", "branch is required")
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	// A scoped token's stacks land into the default branch only: a stack
	// based on another branch would land into one its patterns may not
	// match, past the token's reach.
	if sp, ok := scopedOf(r); ok && req.Base != "" && req.Base != repoRec.BaseBranch() {
		writeErr(w, 403, "token_scope", s.scopedRefusal(r.Context(), sp.Token,
			"its stacks land only into "+repoRec.BaseBranch()+", the default branch, not "+req.Base))
		return
	}
	// The git side holds the repo lock across the branch check, the base
	// checks and the save, serializing against split/abandon/land, which
	// renumber stack positions.
	rec, err := s.gitStacks().CarveReview(r.Context(), gitserver.CarveRequest{
		Repo:          repoID(repoRec),
		Branch:        req.Branch,
		Title:         req.Title,
		MergeKind:     req.MergeKind,
		Base:          req.Base,
		DefaultBranch: repoRec.BaseBranch(),
		AuthorULID:    actorULID(r),
	})
	if err != nil {
		writeStackErr(r.Context(), w, "save", err)
		return
	}
	// The stack gained a review: branch subscribers (and sibling review pages,
	// which also listen on the branch topic) revalidate their stack context.
	reviewID := rec.Review.ReviewID
	s.publishReviewEventOnBranch(repoRec.RepoID(), req.Branch, reviewID, "review.stack_changed",
		map[string]any{"review_id": reviewID, "branch": req.Branch})
	writeJSON(w, 200, map[string]any{
		"review_id":         reviewID,
		"position_in_stack": rec.Review.PositionInStack,
	})
}
