package httpapi

import (
	"errors"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// handleCommitDiff serves one file's diff for a single commit (vs its first
// parent, or the empty tree for a root commit), feeding the diff-viewer widget
// on the commit detail page. Read-only, with no review/comment side effects.
// A commit's diff is fixed by its id, so a request naming the commit by its
// full id with this build's render version (rv=) is cacheable for good; a
// ref name, which can move, is not.
func (s *Server) handleCommitDiff(w http.ResponseWriter, r *http.Request) {
	// Decoded as the tree and blob routes decode {rev} (codeBrowseRev), so
	// the rev rule sees what the git side would.
	sha, err := url.PathUnescape(chi.URLParam(r, "sha"))
	if err != nil {
		writeErr(w, 400, "invalid_ref", "malformed rev")
		return
	}
	if sha == "" {
		writeErr(w, 400, "invalid_request", "sha is required")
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

	base, baseTree, tip, err := uiserver.CommitDiffRefs(r.Context(), s.diffs, repo, sha)
	if errors.Is(err, gitserver.ErrInvalidRev) {
		writeErr(w, 400, "invalid_ref", "invalid rev")
		return
	}
	if errors.Is(err, uiserver.ErrUnknownRev) {
		s.writeUnknownRev(w, r, sha, "commit_not_found", "commit not found")
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "commit_refs", err)
		return
	}

	pinned := store.ValidSHA(tip) && sha == tip && r.URL.Query().Get("rv") == uiserver.DiffRenderVersion()
	etag := uiserver.DiffETag(tip, base, baseTree, file)
	w.Header().Set("ETag", etag)
	if match := r.Header.Get("If-None-Match"); match != "" && match == etag {
		if pinned {
			w.Header().Set("Cache-Control", cachePinnedDiff)
		}
		w.WriteHeader(http.StatusNotModified)
		return
	}

	fd, err := uiserver.ComputeFileDiff(r.Context(), s.diffs, repo, base, tip, baseTree, "", file)
	if errors.Is(err, uiserver.ErrFileNotInDiff) {
		writeErr(w, 404, "file_not_in_diff", "file is not part of this commit diff")
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "diff_failed", err)
		return
	}
	writeFileDiff(w, fd, pinned)
}
