package httpapi

import (
	"bytes"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// GET /api/v1/repos/{ns}/{name}/compare/{base}...{head}?path=&patch=
//
// What head changes relative to base, as a file list with each file's
// unified diff. The spec is git's: base...head diffs head against the
// commit where it forked from base (what a review of head would show),
// base..head diffs the two commits directly. Either side is a branch name
// (slashes are fine, the spec is the rest of the URL path), a tag or a
// commit id. path picks one file; patch=0 lists the files without diffs.
//
// Diffs are capped so one request stays bounded: at most
// compareMaxPatchFiles files carry a patch, all patches together at most
// compareMaxPatchBytes, one file's at most compareMaxFilePatchBytes. A file
// past a cap is listed with patch_omitted (or patch_truncated) and the
// response is marked truncated; ask for that file with path.

const (
	compareMaxPatchFiles     = 100
	compareMaxPatchBytes     = 2 << 20
	compareMaxFilePatchBytes = 512 << 10
)

// compareResponse is the JSON body of GET .../compare/{spec}.
type compareResponse struct {
	Base    string `json:"base"`
	Head    string `json:"head"`
	BaseSHA string `json:"base_sha"`
	HeadSHA string `json:"head_sha"`
	// ThreeDot is true for base...head. DiffBase is the commit the diff
	// starts from: the merge base for three dots, base_sha for two.
	ThreeDot bool          `json:"three_dot"`
	DiffBase string        `json:"diff_base"`
	Files    []compareFile `json:"files"`
	// Truncated is set when a patch was cut or left out by a cap.
	Truncated bool `json:"truncated"`
}

// compareFile is one changed file.
type compareFile struct {
	Path string `json:"path"`
	// OldPath is a rename's or copy's source path.
	OldPath string `json:"old_path,omitempty"`
	// Status is git's name-status letter: A, M, D, R, C or T.
	Status  string `json:"status"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	Binary  bool   `json:"binary"`
	// Patch is the file's unified diff, git diff's own output for it.
	Patch          string `json:"patch,omitempty"`
	PatchTruncated bool   `json:"patch_truncated,omitempty"`
	PatchOmitted   bool   `json:"patch_omitted,omitempty"`
}

// parseCompareSpec splits "base...head" or "base..head".
func parseCompareSpec(spec string) (base, head string, threeDot, ok bool) {
	if b, h, found := strings.Cut(spec, "..."); found {
		return b, h, true, b != "" && h != ""
	}
	if b, h, found := strings.Cut(spec, ".."); found {
		return b, h, false, b != "" && h != ""
	}
	return "", "", false, false
}

func (s *Server) handleRepoCompare(w http.ResponseWriter, r *http.Request) {
	spec, err := url.PathUnescape(chi.URLParam(r, "*"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_compare", "malformed compare spec")
		return
	}
	base, head, threeDot, ok := parseCompareSpec(spec)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid_compare", "compare spec must be <base>...<head> or <base>..<head>")
		return
	}
	q := r.URL.Query()
	onePath, ok := cleanReadPath(w, q.Get("path"))
	if !ok {
		return
	}
	withPatches := q.Get("patch") != "0" && q.Get("patch") != "false"
	base, baseSHA, ok := s.resolveReadRev(w, r, base)
	if !ok {
		return
	}
	head, headSHA, ok := s.resolveReadRev(w, r, head)
	if !ok {
		return
	}
	repo := ctxRepo(r).RepoID()
	diffBase := baseSHA
	if threeDot {
		mb, found, err := s.diffs.MergeBase(r.Context(), repo, headSHA, baseSHA)
		if err != nil {
			writeInternalErr(r.Context(), w, "merge_base", err)
			return
		}
		if !found {
			writeErr(w, http.StatusBadRequest, "no_merge_base", "base and head share no history; compare them with base..head")
			return
		}
		diffBase = mb
	}
	rng := gitserver.DiffRange{Base: diffBase, Tip: headSHA}
	list, err := s.diffs.FileList(r.Context(), repo, rng)
	if err != nil {
		writeInternalErr(r.Context(), w, "diff_failed", err)
		return
	}
	out := compareResponse{
		Base: base, Head: head, BaseSHA: baseSHA, HeadSHA: headSHA,
		ThreeDot: threeDot, DiffBase: diffBase, Files: []compareFile{},
	}
	for _, fc := range list.Files {
		if onePath != "" && fc.Path != onePath {
			continue
		}
		out.Files = append(out.Files, compareFile{
			Path: fc.Path, OldPath: fc.OldPath, Status: fc.Status,
			Added: fc.Added, Removed: fc.Removed, Binary: fc.Binary,
		})
	}
	if onePath != "" && len(out.Files) == 0 {
		writeErr(w, http.StatusNotFound, "file_not_in_diff", "file is not part of this compare: "+onePath)
		return
	}
	if withPatches {
		if err := s.fillComparePatches(r, rng, &out); err != nil {
			writeInternalErr(r.Context(), w, "diff_failed", err)
			return
		}
	}
	writeReadJSON(w, out)
}

// fillComparePatches reads each listed file's diff, within the caps.
func (s *Server) fillComparePatches(r *http.Request, rng gitserver.DiffRange, out *compareResponse) error {
	budget := int64(compareMaxPatchBytes)
	for i := range out.Files {
		f := &out.Files[i]
		if i >= compareMaxPatchFiles || budget <= 0 {
			f.PatchOmitted, out.Truncated = true, true
			continue
		}
		var buf bytes.Buffer
		info, err := s.diffs.FileDiff(r.Context(), gitserver.FileDiffRequest{
			Repo: ctxRepo(r).RepoID(), Range: rng, Path: f.Path,
			MaxBytes: min(budget, compareMaxFilePatchBytes),
		}, &buf)
		if errors.Is(err, gitserver.ErrPathNotFound) {
			// Listed by numstat but not by name-status; nothing to show.
			continue
		}
		if err != nil {
			return err
		}
		budget -= int64(buf.Len())
		f.Patch = buf.String()
		if info.Truncated {
			f.PatchTruncated, out.Truncated = true, true
		}
	}
	return nil
}
