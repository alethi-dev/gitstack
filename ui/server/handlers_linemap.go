package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/linemap"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// The line map endpoint: where a code browser link's lines are now.
//
//	GET /{ns}/{name}/-/line-map?rev=&from=&path=&start=&end=
//
// A line link carries the commit it was made on (#L10-L14@<commit>). When
// the page shows another commit, codebrowse.js asks here where lines
// start..end of path at from are at rev, and selects them there. The
// answer is line numbers only, never file content, behind the same read
// gate as the page (codeSearchTarget): a link tells someone without access
// nothing, since it holds only line numbers and a commit id.

// lineMapMaxBytes caps each version of the file the map reads. Larger
// files keep the link's own line numbers.
const lineMapMaxBytes = 4 << 20

// lineMapCommit is a commit id or a prefix of one, as line links carry it.
var lineMapCommit = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// lineMapResult answers a line map: found says the lines are unchanged at
// rev, and start..end is where they are there. Not found, start..end (when
// set) is where their code is at rev now, edited, and changed lists the
// lines of it that are not the link's lines unchanged.
type lineMapResult struct {
	Found   bool  `json:"found"`
	Start   int   `json:"start,omitempty"`
	End     int   `json:"end,omitempty"`
	Changed []int `json:"changed,omitempty"`
}

// handleLineMap serves GET /{ns}/{name}/-/line-map.
func (s *Server) handleLineMap(w http.ResponseWriter, r *http.Request) {
	repo, sha, ok := s.codeSearchTarget(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	from := q.Get("from")
	if !lineMapCommit.MatchString(from) {
		writeCodeSearchError(w, http.StatusBadRequest, "invalid from")
		return
	}
	path := strings.Trim(q.Get("path"), "/")
	if path == "" || len(path) > codeSearchMaxPath || strings.ContainsAny(path, "\x00\r\n") {
		writeCodeSearchError(w, http.StatusBadRequest, "invalid path")
		return
	}
	start, err1 := strconv.Atoi(q.Get("start"))
	end, err2 := strconv.Atoi(q.Get("end"))
	if err1 != nil || err2 != nil || start < 1 || end < start || end > codeSearchMaxLine {
		writeCodeSearchError(w, http.StatusBadRequest, "invalid lines")
		return
	}
	// from must name a commit by its own id: a branch or tag that happens
	// to be spelled in hex resolves elsewhere, and reads as unknown.
	fromSHA, err := resolveCommitID(r.Context(), s.gitReads(), repo, from)
	if err != nil && !errors.Is(err, ErrUnknownRev) {
		log.WarnContext(r.Context(), "line map resolve from", "err", err)
		writeCodeSearchError(w, http.StatusInternalServerError, "rev lookup failed")
		return
	}
	if err != nil || !strings.HasPrefix(fromSHA, from) {
		writeCodeSearchJSON(w, lineMapResult{})
		return
	}
	in := linemap.Range{Start: start, End: end}
	if fromSHA == sha {
		writeCodeSearchJSON(w, lineMapResult{Found: true, Start: start, End: end})
		return
	}
	old, err := s.lineMapBlob(r.Context(), repo, fromSHA, path)
	if err != nil {
		s.writeLineMapReadError(w, r, err)
		return
	}
	cur, err := s.lineMapBlob(r.Context(), repo, sha, path)
	if err != nil {
		s.writeLineMapReadError(w, r, err)
		return
	}
	got, found := linemap.Map(old, cur, in)
	if !found {
		at, changed, ok := linemap.Locate(old, cur, in)
		if !ok {
			writeCodeSearchJSON(w, lineMapResult{})
			return
		}
		writeCodeSearchJSON(w, lineMapResult{Start: at.Start, End: at.End, Changed: changed})
		return
	}
	writeCodeSearchJSON(w, lineMapResult{Found: true, Start: got.Start, End: got.End})
}

// lineMapBlob reads path at commit, up to lineMapMaxBytes.
func (s *Server) lineMapBlob(ctx context.Context, repo gitserver.RepoID, commit, path string) ([]byte, error) {
	_, rd, err := s.gitReads().OpenBlob(ctx, gitserver.BlobRequest{
		Repo: repo, Commit: commit, Path: path, MaxBytes: lineMapMaxBytes,
	})
	if err != nil {
		return nil, err
	}
	defer rd.Close()
	return io.ReadAll(rd)
}

// writeLineMapReadError answers a file that cannot be read on either side:
// gone, not a file, or too large to map is "not found" (the page keeps the
// link's line numbers); anything else is a server error.
func (s *Server) writeLineMapReadError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrPathNotFound), errors.Is(err, ErrNotABlob),
		errors.Is(err, ErrBlobTooLarge), errors.Is(err, ErrUnknownRev):
		writeCodeSearchJSON(w, lineMapResult{})
	default:
		log.WarnContext(r.Context(), "line map read", "err", err)
		writeCodeSearchError(w, http.StatusInternalServerError, "read failed")
	}
}
