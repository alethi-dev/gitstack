package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/codesearch"
)

// GET /api/v1/repos/{ns}/{name}/search?q=&rev=&case=&word=&regex=&paths=&limit=
//
// Code search over the files at one commit, for agents and scripts that
// have no clone. It runs the web UI's search engine with the same
// parameters and limits as the navbar's code search (ui/server
// handleCodeSearch): case, word and regex are flags ("1", "true" or
// "on"); paths holds globs, comma-separated or repeated; limit caps the
// matching lines (default codesearch.DefaultMaxResults, at most
// codesearch.MaxResultsCap). rev defaults to the default branch.

// searchResponse is the JSON body of GET .../search.
type searchResponse struct {
	Rev         string             `json:"rev"`
	ResolvedSHA string             `json:"resolved_sha"`
	Query       string             `json:"query"`
	Files       []searchFileResult `json:"files"`
	// MatchCount is the number of matching lines returned; FileCount the
	// number of files.
	MatchCount int `json:"match_count"`
	FileCount  int `json:"file_count"`
	// Truncated is set when more matches may exist than were returned: a
	// result or per-file cap was hit, the file listing was capped, or the
	// search ran out of time (TimedOut).
	Truncated bool `json:"truncated"`
	TimedOut  bool `json:"timed_out"`
	// SearchedFiles counts the text files searched; SkippedFiles those
	// skipped as binary or too large.
	SearchedFiles int `json:"searched_files"`
	SkippedFiles  int `json:"skipped_files"`
}

// searchFileResult is one file's matching lines.
type searchFileResult struct {
	Path  string       `json:"path"`
	Lines []searchLine `json:"lines"`
	// Truncated is set when the file had more matching lines than the
	// per-file cap.
	Truncated bool `json:"truncated,omitempty"`
}

// searchLine is one matching line.
type searchLine struct {
	// Line is 1-based.
	Line int    `json:"line"`
	Text string `json:"text"`
	// Ranges are the matches' [start, end) byte offsets into Text.
	Ranges [][2]int `json:"ranges"`
}

func (s *Server) handleRepoSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	pattern := q.Get("q")
	if pattern == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "q is required")
		return
	}
	query := codesearch.Query{
		Pattern:       pattern,
		CaseSensitive: readFlag(q.Get("case")),
		WholeWord:     readFlag(q.Get("word")),
		Regex:         readFlag(q.Get("regex")),
	}
	for _, v := range q["paths"] {
		for p := range strings.SplitSeq(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				query.Paths = append(query.Paths, p)
			}
		}
	}
	limit, ok := readLimit(w, q.Get("limit"), 0)
	if !ok {
		return
	}
	query.MaxResults = limit
	rev, sha, ok := s.resolveReadRev(w, r, q.Get("rev"))
	if !ok {
		return
	}
	res, err := s.search.Search(r.Context(), ctxRepo(r).RepoID(), sha, query)
	if err != nil {
		writeSearchErr(w, r, err)
		return
	}
	out := searchResponse{
		Rev: rev, ResolvedSHA: sha, Query: pattern,
		Files:      make([]searchFileResult, 0, len(res.Files)),
		MatchCount: res.MatchCount, FileCount: res.FileCount,
		Truncated: res.Truncated, TimedOut: res.TimedOut,
		SearchedFiles: res.SearchedFiles, SkippedFiles: res.SkippedFiles,
	}
	for _, f := range res.Files {
		out.Files = append(out.Files, searchFileResult{Path: f.Path, Lines: searchLines(f.Lines), Truncated: f.Truncated})
	}
	writeReadJSON(w, out)
}

// searchLines maps the engine's line matches to the API's shape.
func searchLines(in []codesearch.LineMatch) []searchLine {
	out := make([]searchLine, 0, len(in))
	for _, l := range in {
		ranges := l.Ranges
		if ranges == nil {
			ranges = [][2]int{}
		}
		out = append(out, searchLine{Line: l.Line, Text: l.Text, Ranges: ranges})
	}
	return out
}

// readFlag reads a boolean query flag the way the web UI's code search
// does.
func readFlag(v string) bool {
	return v == "1" || v == "true" || v == "on"
}

// readLimit parses a positive limit parameter; "" is def. On ok=false a
// 400 bad_request has been written.
func readLimit(w http.ResponseWriter, v string, def int) (int, bool) {
	if v == "" {
		return def, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid limit")
		return 0, false
	}
	return n, true
}

// writeSearchErr maps a search engine error onto the error envelope:
// invalid input is a 400 invalid_query with the reason, a full engine a
// 503 search_busy with Retry-After, anything else a 500.
func writeSearchErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, codesearch.ErrBadPattern), errors.Is(err, codesearch.ErrBadGlob),
		errors.Is(err, codesearch.ErrBadIdentifier), errors.Is(err, codesearch.ErrBadRevision):
		writeErr(w, http.StatusBadRequest, "invalid_query", strings.TrimPrefix(err.Error(), "codesearch: "))
	case errors.Is(err, codesearch.ErrBusy):
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusServiceUnavailable, "search_busy", "search is busy; try again")
	case r.Context().Err() != nil:
		// The client went away; nobody reads the answer.
	default:
		writeInternalErr(r.Context(), w, "search_failed", err)
	}
}

// writeReadJSON writes a content read's answer. File content leaves only
// as JSON strings, and the response is not stored by any cache: a private
// repo's content stays out of shared caches.
func writeReadJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, v)
}
