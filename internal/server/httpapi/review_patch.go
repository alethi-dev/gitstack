package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// GET /api/v1/repos/{ns}/{name}/reviews/{review_id}/patch?patchset=&cursor=&limit=
//
// A review patchset's whole diff, one page of files at a time, each file
// as /compare lists it. It is the diff gs review diff shows: from the
// patchset's own base (gitserver.Diffs.PatchsetDiff, the commit the
// review page also diffs the latest patchset against) to its tip.
// patchset defaults to the latest.
//
// Pages hold at most limit files (default and cap reviewPatchMaxFiles)
// and about reviewPatchPageBytes of patches: a page ends early at the
// first file whose patch would not fit, and that file starts the next
// page, so no file is dropped for the page's size. A file whose own patch
// is over reviewPatchFileBytes is listed with patch_omitted and no patch,
// and the page is marked truncated. next_cursor (with more) names the
// next page; a cursor holds to the diff it came from, and one from
// another diff (the review moved to a new patchset while a client paged
// the latest) is refused as cursor_stale. Base and tip are immutable
// commits, so the ETag is theirs, the review and patchset, and the page
// asked for.
// Shape: docs/api/review-content.md.

const (
	reviewPatchMaxFiles  = 100
	reviewPatchFileBytes = compareMaxFilePatchBytes
)

// reviewPatchPageBytes is how many bytes of patches one page holds; a
// variable so tests can page a small fixture by size.
var reviewPatchPageBytes = int64(compareMaxPatchBytes)

// reviewPatchResponse is the JSON body of GET .../reviews/{id}/patch.
type reviewPatchResponse struct {
	ReviewID string `json:"review_id"`
	Patchset int    `json:"patchset"`
	// BaseSHA is the commit the diff starts from, TipSHA the patchset's
	// tip.
	BaseSHA string `json:"base_sha"`
	TipSHA  string `json:"tip_sha"`
	// TotalFiles counts the whole diff's files, on every page.
	TotalFiles int           `json:"total_files"`
	Files      []compareFile `json:"files"`
	// Truncated is set when a file on this page left out its patch for
	// size.
	Truncated bool `json:"truncated"`
	// More is set when files follow this page; NextCursor asks for them.
	More       bool   `json:"more"`
	NextCursor string `json:"next_cursor,omitempty"`
}

func (s *Server) handleReviewPatch(w http.ResponseWriter, r *http.Request) {
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, http.StatusBadRequest, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	psNum, ok := readPatchsetParam(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, ok := readLimit(w, q.Get("limit"), reviewPatchMaxFiles)
	if !ok {
		return
	}
	limit = min(limit, reviewPatchMaxFiles)
	repo := ctxRepo(r).RepoID()
	pd, err := s.diffs.PatchsetDiff(r.Context(), gitserver.PatchsetDiffRequest{Repo: repo, ReviewID: reviewID, Patchset: psNum})
	switch {
	case errors.Is(err, gitserver.ErrReviewNotFound):
		writeErr(w, http.StatusNotFound, "unknown_review_id", "no such review")
		return
	case errors.Is(err, gitserver.ErrPatchsetNotFound):
		writeErr(w, http.StatusNotFound, "unknown_patchset", "no such patchset")
		return
	case err != nil:
		writeInternalErr(r.Context(), w, "diff_failed", err)
		return
	}
	offset := 0
	if c := q.Get("cursor"); c != "" {
		var code string
		if offset, code = parsePatchCursor(c, pd.Base, pd.Tip); code == "cursor_stale" {
			writeErr(w, http.StatusConflict, code, "the cursor is from another diff of this review; start again without one")
			return
		} else if code != "" {
			writeErr(w, http.StatusBadRequest, code, "malformed cursor")
			return
		}
	}

	etag := reviewPatchETag(reviewID, pd.Patchset, pd.Base, pd.Tip, offset, limit)
	if r.Header.Get("If-None-Match") == etag {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}

	rng := gitserver.DiffRange{Base: pd.Base, Tip: pd.Tip}
	list, err := s.diffs.FileList(r.Context(), repo, rng)
	if err != nil {
		writeInternalErr(r.Context(), w, "diff_failed", err)
		return
	}
	if offset > len(list.Files) {
		writeErr(w, http.StatusBadRequest, "invalid_cursor", "malformed cursor")
		return
	}
	out := reviewPatchResponse{
		ReviewID: reviewID, Patchset: pd.Patchset, BaseSHA: pd.Base, TipSHA: pd.Tip,
		TotalFiles: len(list.Files), Files: []compareFile{},
	}
	next, err := s.fillReviewPatchPage(r, rng, list.Files, offset, limit, &out)
	if err != nil {
		writeInternalErr(r.Context(), w, "diff_failed", err)
		return
	}
	if next < len(list.Files) {
		out.More = true
		out.NextCursor = patchCursor(next, pd.Base, pd.Tip)
	}
	w.Header().Set("ETag", etag)
	writeJSON(w, http.StatusOK, out)
}

// fillReviewPatchPage lists files[offset:] onto out with their patches
// until the page holds limit files or its patch bytes run out, and
// returns the index of the first file it left for the next page.
func (s *Server) fillReviewPatchPage(r *http.Request, rng gitserver.DiffRange, files []gitserver.FileChange, offset, limit int, out *reviewPatchResponse) (int, error) {
	budget := reviewPatchPageBytes
	i := offset
	for ; i < len(files) && len(out.Files) < limit; i++ {
		fc := files[i]
		f := compareFile{
			Path: fc.Path, OldPath: fc.OldPath, Status: fc.Status,
			Added: fc.Added, Removed: fc.Removed, Binary: fc.Binary,
		}
		// The page's first file may always use a whole file's allowance,
		// so every page makes progress.
		maxBytes := int64(reviewPatchFileBytes)
		if len(out.Files) > 0 {
			if budget <= 0 {
				break
			}
			maxBytes = min(budget, maxBytes)
		}
		var buf bytes.Buffer
		info, err := s.diffs.FileDiff(r.Context(), gitserver.FileDiffRequest{
			Repo: ctxRepo(r).RepoID(), Range: rng, Path: fc.Path, MaxBytes: maxBytes,
		}, &buf)
		switch {
		case errors.Is(err, gitserver.ErrPathNotFound):
			// Listed by numstat but not by name-status; nothing to show.
		case err != nil:
			return i, err
		case info.Truncated && maxBytes < reviewPatchFileBytes:
			// It does not fit what is left of this page; it starts the
			// next one.
			return i, nil
		case info.Truncated:
			f.PatchOmitted, out.Truncated = true, true
		default:
			f.Patch = buf.String()
			budget -= int64(buf.Len())
		}
		out.Files = append(out.Files, f)
	}
	return i, nil
}

// patchCursor names the page starting at file offset of the diff
// base..tip: the offset and a tag of the diff, so a cursor is never read
// against another diff.
func patchCursor(offset int, base, tip string) string {
	return strconv.Itoa(offset) + "." + patchDiffTag(base, tip)
}

// parsePatchCursor reads a patchCursor for the diff base..tip. code is
// "invalid_cursor" for a cursor of no diff, "cursor_stale" for one of
// another diff, "" when it is good.
func parsePatchCursor(c, base, tip string) (offset int, code string) {
	n, tag, found := strings.Cut(c, ".")
	if !found {
		return 0, "invalid_cursor"
	}
	offset, err := strconv.Atoi(n)
	if err != nil || offset < 0 || strconv.Itoa(offset) != n {
		return 0, "invalid_cursor"
	}
	if tag != patchDiffTag(base, tip) {
		return 0, "cursor_stale"
	}
	return offset, ""
}

// patchDiffTag is a short digest of the diff base..tip.
func patchDiffTag(base, tip string) string {
	sum := sha256.Sum256([]byte(base + "\x00" + tip))
	return hex.EncodeToString(sum[:6])
}

// reviewPatchETag is a page's ETag: its review and patchset, its diff,
// where it starts, how many files it may hold and the size caps it was
// cut with.
func reviewPatchETag(reviewID string, patchset int, base, tip string, offset, limit int) string {
	h := sha256.New()
	for _, part := range []string{"review-patch/2", reviewID, strconv.Itoa(patchset), base, tip, strconv.Itoa(offset), strconv.Itoa(limit),
		strconv.FormatInt(reviewPatchPageBytes, 10), strconv.Itoa(reviewPatchFileBytes)} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return `"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`
}
