package httpapi

import (
	"errors"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"net/http"

	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// handleBranchUncoveredDiff serves one file diff for the branch-tip commits
// that sit above the top review tip. It is intentionally read-only and has no
// review/comment side effects because the uncovered segment is not a review.
// The branch moves under the same path, so only a request whose tip=,
// base_sha= and rv= match the segment it resolves (diffPinned) is cacheable
// for good.
func (s *Server) handleBranchUncoveredDiff(w http.ResponseWriter, r *http.Request) {
	branch, ok := branchURLParam(w, r)
	if !ok {
		return
	}
	file := r.URL.Query().Get("file")
	if file == "" {
		writeErr(w, 400, "invalid_request", "file is required")
		return
	}

	repoRec := ctxRepo(r)
	if err := gsrepo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	repo := repoRec.RepoID()
	target, found, err := uiserver.ResolveUncoveredDiffTarget(r.Context(), s.diffs, repo, branch)
	if err != nil {
		writeInternalErr(r.Context(), w, "load_uncovered", err)
		return
	}
	if !found {
		writeErr(w, 404, "uncovered_not_found", "branch has no uncovered commits")
		return
	}

	pinned := diffPinned(r.URL.Query(), target.Segment.TipSHA, target.Segment.BaseSHA)
	etag := uiserver.DiffETag(target.Segment.TipSHA, target.Segment.BaseSHA, target.BaseTreeSHA, file)
	w.Header().Set("ETag", etag)
	if match := r.Header.Get("If-None-Match"); match != "" && match == etag {
		if pinned {
			w.Header().Set("Cache-Control", cachePinnedDiff)
		}
		w.WriteHeader(http.StatusNotModified)
		return
	}

	fd, err := uiserver.ComputeFileDiff(
		r.Context(),
		s.diffs,
		repo,
		target.Segment.BaseSHA,
		target.Segment.TipSHA,
		target.BaseTreeSHA,
		"",
		file,
	)
	if errors.Is(err, uiserver.ErrFileNotInDiff) {
		writeErr(w, 404, "file_not_in_diff", "file is not part of this uncovered diff")
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "diff_failed", err)
		return
	}
	writeFileDiff(w, fd, pinned)
}
