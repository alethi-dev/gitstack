package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// Match kinds of a commit review lookup.
const (
	// commitMatchLanded: the commit is the review's landed commit (a squash
	// or merge commit, or a rebase land's tip).
	commitMatchLanded = "landed_commit"
	// commitMatchRange: the commit is another commit the review landed (a
	// rebase land's lower commit, or a merge land's merged-in commit).
	commitMatchRange = "landed_range"
)

// handleCommitReview serves GET /api/v1/repos/{ns}/{name}/commit/{sha}/review:
// the landed review a commit reached its base branch through, so a SHA from
// git log, git blame or the GitHub mirror leads straight to its review. sha
// is a full or abbreviated (at least 4 hex digits) commit id. 404 with code
// commit_not_found when the repo has no such commit, and not_landed when no
// review landed it (a commit pushed straight to the branch, or history from
// before the repo came to GitStack).
func (s *Server) handleCommitReview(w http.ResponseWriter, r *http.Request) {
	sha := chi.URLParam(r, "sha")
	if !validCommitPrefix(sha) {
		writeErr(w, 400, "invalid_request", "sha must be a commit id of 4 to 64 hex digits")
		return
	}
	repoRec := ctxRepo(r)
	if err := gsrepo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	res, err := s.reviews.ReviewForCommit(r.Context(), repoRec.RepoID(), strings.ToLower(sha))
	switch {
	case errors.Is(err, gitserver.ErrRepoNotFound):
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	case errors.Is(err, gitserver.ErrUnknownRev):
		s.writeUnknownRev(w, r, sha, "commit_not_found", "no single commit matches "+sha+" in this repository")
		return
	case errors.Is(err, gitserver.ErrReviewNotFound):
		writeErr(w, 404, "not_landed", "commit "+sha+" was not landed through a GitStack review")
		return
	case err != nil:
		if isRequestCanceled(err) {
			writeClientClosed(w)
			return
		}
		writeInternalErr(r.Context(), w, "review_for_commit", err)
		return
	}
	rev := &res.Record.Review
	match := commitMatchRange
	if res.Exact {
		match = commitMatchLanded
	}
	writeJSON(w, 200, map[string]any{
		"commit": res.SHA,
		"match":  match,
		"url": s.publicBaseURL(r) + "/" + url.PathEscape(repoRec.Namespace) + "/" +
			url.PathEscape(repoRec.Name) + "/reviews/" + url.PathEscape(rev.ReviewID),
		"review": s.toAPIReview(r.Context(), rev),
	})
}

// validCommitPrefix reports whether s is 4 to 64 lowercase or uppercase hex
// digits: a commit id git can resolve, never a ref name or an option.
func validCommitPrefix(s string) bool {
	if len(s) < 4 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}
