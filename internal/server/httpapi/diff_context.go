package httpapi

import (
	"errors"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"net/http"
	"strconv"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// handleDiffContext serves
// GET /api/v1/repos/{ns}/{name}/diff-context?path=…&sha=…&start=…&end=…
// returning a range of unchanged, syntax-highlighted lines from path's blob
// at commit sha. The diff viewer uses it to expand the collapsed context
// between hunks. GET-only, immutable by SHA, so it ETags on the query
// identity.
func (s *Server) handleDiffContext(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	path := q.Get("path")
	sha := q.Get("sha")
	if path == "" {
		writeErr(w, 400, "invalid_request", "path is required")
		return
	}
	// The response is cached as immutable by (sha, path, range), so only
	// a full object id is taken: a ref would serve stale content.
	if !store.ValidSHA(sha) {
		writeErr(w, 400, "invalid_request", "sha must be a full commit sha")
		return
	}
	start, err := strconv.Atoi(q.Get("start"))
	if err != nil || start < 1 {
		writeErr(w, 400, "invalid_request", "start must be a positive integer")
		return
	}
	end, err := strconv.Atoi(q.Get("end"))
	if err != nil || end < start {
		writeErr(w, 400, "invalid_request", "end must be an integer >= start")
		return
	}
	if end-start+1 > uiserver.MaxContextRequestLines {
		writeErr(w, 400, "invalid_request", "range too large")
		return
	}
	// mode=block clamps the range to the semantic block enclosing the anchor
	// line (the hunk-boundary line adjacent to the collapsed gap), stepping
	// out to the nearest block in the gap when the enclosing block does not
	// reach it; see uiserver.ComputeContextLines.
	anchor := 0
	switch q.Get("mode") {
	case "":
	case "block":
		anchor, err = strconv.Atoi(q.Get("anchor"))
		if err != nil || anchor < 1 {
			writeErr(w, 400, "invalid_request", "mode=block requires a positive anchor")
			return
		}
	default:
		writeErr(w, 400, "invalid_request", "mode must be block when present")
		return
	}

	repoRec := ctxRepo(r)
	if err := gsrepo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	repo := repoRec.RepoID()

	etag := uiserver.ContextETag(sha, path, start, end, anchor)
	w.Header().Set("ETag", etag)
	if match := r.Header.Get("If-None-Match"); match != "" && match == etag {
		// The lines of a commit never change, but a history rewrite can take
		// the commit away, and its lines with it.
		commits, err := s.git.Commits(r.Context(), repo, []string{sha})
		if err != nil {
			writeInternalErr(r.Context(), w, "context_failed", err)
			return
		}
		if len(commits) == 1 && commits[0].SHA == sha {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}

	cl, err := uiserver.ComputeContextLines(r.Context(), s.diffs, repo, sha, path, start, end, anchor)
	switch {
	case errors.Is(err, uiserver.ErrContextFileNotFound):
		// The git side reads sha:path in one step, so a commit it does not
		// have ends here too.
		w.Header().Del("ETag")
		s.writeUnknownRev(w, r, sha, "file_not_found", "file not found at sha")
		return
	case errors.Is(err, uiserver.ErrContextTooLarge):
		writeErr(w, 413, "blob_too_large", "file too large for context expansion")
		return
	case errors.Is(err, uiserver.ErrContextBinary):
		writeErr(w, 422, "binary_file", "binary files have no context lines")
		return
	case err != nil:
		writeInternalErr(r.Context(), w, "context_failed", err)
		return
	}
	writeJSON(w, 200, cl)
}
