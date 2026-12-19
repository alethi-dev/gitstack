package httpapi

import (
	"errors"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// cachePinnedDiff is the Cache-Control of a per-file diff whose URL pins its
// content (diffPinned): the browser keeps it for good and never asks
// again. It stays private, so the CDN in front of production never stores
// a private repo's diff (see cachePrivate).
const cachePinnedDiff = "private, max-age=31536000, immutable"

// diffPinned reports whether a per-file diff request's URL names exactly
// the content the server resolved for it: rv= is this build's
// uiserver.DiffRenderVersion, and tip= and base_sha= are the commits the
// diff is computed from. The parameters are only compared, never used to
// choose what to diff, so a pinned URL reads nothing the same request
// without them would not. Any mismatch (a tab opened before a push or a
// deploy, a default base that moved) leaves the response revalidated as
// before.
func diffPinned(q url.Values, tip, base string) bool {
	return q.Get("rv") == uiserver.DiffRenderVersion() &&
		store.ValidSHA(tip) && store.ValidSHA(base) &&
		q.Get("tip") == tip && q.Get("base_sha") == base
}

// writeFileDiff writes a computed per-file diff. An incomplete one (a blob
// read failed, so highlighting or the expander's line count is missing)
// goes out with no ETag and no-store, so no later 304 can vouch for it and
// no cache keeps it; a complete one under a pinned URL is cacheable for
// good.
func writeFileDiff(w http.ResponseWriter, fd *uiserver.FileDiff, pinned bool) {
	switch {
	case fd.Incomplete:
		w.Header().Del("ETag")
		w.Header().Set("Cache-Control", "private, no-store")
	case pinned:
		w.Header().Set("Cache-Control", cachePinnedDiff)
	}
	writeJSON(w, 200, fd)
}

// handleReviewDiff serves
// GET /api/v1/repos/{ns}/{name}/reviews/{review_id}/diff?file=…&patchset=…[&base=…][&tip=…&base_sha=…&rv=…]
// returning one file's diff for the given patchset. GET-only (no CSRF). The
// per-file diff content is computed in ui/server; this handler only resolves
// the patchset SHAs, handles the conditional GET, and shapes errors. With
// tip, base_sha and rv matching what it resolves (diffPinned), the response
// is cacheable for good.
func (s *Server) handleReviewDiff(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	reviewID := chi.URLParam(r, "review_id")
	q := r.URL.Query()
	file := q.Get("file")
	requestedBase := q.Get("base")
	psNum := 0
	status := http.StatusOK
	outcome := "ok"
	phase := ""
	resolvedBaseSHA := ""
	tipSHA := ""
	pinned := false
	var resolveMS, computeMS int64
	defer func() {
		log.InfoContext(r.Context(), "api review diff timing",
			"ns", chi.URLParam(r, "ns"),
			"name", chi.URLParam(r, "name"),
			"review", reviewID,
			"patchset", psNum,
			"file", file,
			"requested_base", requestedBase,
			"resolved_base", shortTip(resolvedBaseSHA),
			"tip", shortTip(tipSHA),
			"pinned", pinned,
			"status", status,
			"outcome", outcome,
			"phase", phase,
			"resolve_ms", resolveMS,
			"compute_ms", computeMS,
			"total_ms", time.Since(started).Milliseconds(),
		)
	}()
	fail := func(st int, ph, code, msg string) {
		status, outcome, phase = st, "error", ph
		writeErr(w, st, code, msg)
	}
	failInternal := func(ph, what string, err error) {
		status, outcome, phase = http.StatusInternalServerError, "error", ph
		writeInternalErr(r.Context(), w, what, err)
	}

	if !reviewid.Valid(reviewID) {
		fail(http.StatusBadRequest, "validate_review", "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	if file == "" {
		fail(http.StatusBadRequest, "validate_file", "invalid_request", "file is required")
		return
	}
	var err error
	psNum, err = strconv.Atoi(q.Get("patchset"))
	if err != nil || psNum <= 0 {
		fail(http.StatusBadRequest, "validate_patchset", "invalid_request", "patchset must be a positive integer")
		return
	}

	repoRec := ctxRepo(r)
	if err := gsrepo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		fail(http.StatusNotFound, "repo_path", "repo_not_found", err.Error())
		return
	}

	repo := repoRec.RepoID()
	resolveStart := time.Now()
	refs, _, _, err := uiserver.ResolveReviewDiffTarget(r.Context(), s.diffs, repo, reviewID, psNum, requestedBase)
	resolveMS = time.Since(resolveStart).Milliseconds()
	switch {
	case errors.Is(err, aggregate.ErrUnknownReview):
		fail(http.StatusNotFound, "resolve_review", "unknown_review_id", "no such review")
		return
	case errors.Is(err, aggregate.ErrUnknownPatchset):
		fail(http.StatusNotFound, "resolve_patchset", "unknown_patchset", "no such patchset")
		return
	case errors.Is(err, uiserver.ErrUnknownReviewDiffBase):
		fail(http.StatusBadRequest, "resolve_base", "invalid_request", "unknown review base")
		return
	case err != nil:
		failInternal("resolve", "load_review", err)
		return
	}
	resolvedBaseSHA = refs.BaseSHA
	tipSHA = refs.TipSHA

	pinned = diffPinned(q, refs.TipSHA, refs.BaseSHA)
	etag := uiserver.DiffETag(refs.TipSHA, refs.BaseSHA, refs.BaseTreeSHA, file)
	w.Header().Set("ETag", etag)
	if match := r.Header.Get("If-None-Match"); match != "" && match == etag {
		status = http.StatusNotModified
		outcome = "not_modified"
		if pinned {
			w.Header().Set("Cache-Control", cachePinnedDiff)
		}
		w.WriteHeader(http.StatusNotModified)
		return
	}

	computeStart := time.Now()
	fd, err := uiserver.ComputeFileDiff(r.Context(), s.diffs, repo, refs.BaseSHA, refs.TipSHA, refs.BaseTreeSHA, refs.BaseBranch, file)
	computeMS = time.Since(computeStart).Milliseconds()
	if errors.Is(err, uiserver.ErrFileNotInDiff) {
		fail(http.StatusNotFound, "compute_file_missing", "file_not_in_diff", "file is not part of this patchset diff")
		return
	}
	if err != nil {
		failInternal("compute", "diff_failed", err)
		return
	}
	writeFileDiff(w, fd, pinned)
}
