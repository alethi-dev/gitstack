package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// The code search endpoints: read-only JSON over a repo's files at one
// commit, for the code browser's "find references" and the navbar search's
// Code section.
//
//	GET /{ns}/{name}/-/references?rev=&name=&path=&line=&member=&qual=&call=&tokens=
//	GET /{ns}/{name}/-/code-search?rev=&q=&case=&word=&regex=&paths=&limit=
//
// Both pass the code browser's read gate (gateRepoRead: a private repo is a
// login redirect for anonymous callers and a 404 for signed-in non-readers),
// hold rev to the reads' grammar (gitserver.ParseRev), resolve it
// in-process to a full commit id, and hand the git side's search only that
// id.

const (
	// codeSearchMaxPath caps the references path parameter.
	codeSearchMaxPath = 4096
	// codeSearchMaxLine caps the references line parameter.
	codeSearchMaxLine = 10_000_000
)

// codeSearchTarget gates the request and resolves its repo and rev (the
// default branch when empty) to the repo id and full commit id. On
// ok=false the response has been written.
func (s *Server) codeSearchTarget(w http.ResponseWriter, r *http.Request) (repo gitserver.RepoID, sha string, ok bool) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	rec, _ := s.opts.Repos.Get(r.Context(), ns, name)
	if _, _, ok := s.gateRepoRead(w, r, rec); !ok {
		return gitserver.RepoID{}, "", false
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		writeCodeSearchError(w, http.StatusNotFound, "not found")
		return gitserver.RepoID{}, "", false
	}
	repo = rec.RepoID()
	rev := r.URL.Query().Get("rev")
	if rev == "" {
		rev = rec.BaseBranch()
	}
	if !gitserver.ValidRev(rev) {
		writeCodeSearchError(w, http.StatusBadRequest, "invalid rev")
		return gitserver.RepoID{}, "", false
	}
	sha, err := resolveCommitID(r.Context(), s.gitReads(), repo, rev)
	if err != nil {
		if errors.Is(err, ErrUnknownRev) {
			writeCodeSearchError(w, http.StatusNotFound, "unknown rev")
		} else {
			log.WarnContext(r.Context(), "code search resolve rev", "repo", ns+"/"+name, "err", err)
			writeCodeSearchError(w, http.StatusInternalServerError, "rev lookup failed")
		}
		return gitserver.RepoID{}, "", false
	}
	return repo, sha, true
}

// handleReferences serves GET /{ns}/{name}/-/references: every whole-word
// mention of the identifier name at rev, definitions first, ranked for the
// file at path.
func (s *Server) handleReferences(w http.ResponseWriter, r *http.Request) {
	repo, sha, ok := s.codeSearchTarget(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	ident := q.Get("name")
	if !codesearch.ValidIdentifier(ident) {
		writeCodeSearchError(w, http.StatusBadRequest, "name must be an identifier")
		return
	}
	from := strings.Trim(q.Get("path"), "/")
	if len(from) > codeSearchMaxPath {
		from = ""
	}
	// line, member (x.name), qual (the x) and call (name(...)) say where
	// and how the name was clicked, so the answer resolves it there: a
	// local or parameter, a field or method, a package-qualified name
	// through the file's imports. Without them it is the plain name match.
	site := codesearch.Site{Member: queryFlag(q.Get("member")), Call: queryFlag(q.Get("call"))}
	if qual := q.Get("qual"); qual != "" {
		if !codesearch.ValidIdentifier(qual) {
			writeCodeSearchError(w, http.StatusBadRequest, "qual must be an identifier")
			return
		}
		site.Qual = qual
	}
	if l := q.Get("line"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > codeSearchMaxLine {
			writeCodeSearchError(w, http.StatusBadRequest, "invalid line")
			return
		}
		site.Line = n
	}
	refs, err := s.search().References(r.Context(), repo, sha, ident, from, site)
	if err != nil {
		s.writeCodeSearchEngineError(w, r, err)
		return
	}
	// tokens=1 colors every returned line; tokens=defs only the
	// definitions (all a hover card shows, and much cheaper cold).
	if t := q.Get("tokens"); t == "defs" || queryFlag(t) {
		s.addReferenceTokens(r.Context(), repo, sha, refs, t == "defs")
	}
	writeCodeSearchJSON(w, refs)
}

// handleCodeSearch serves GET /{ns}/{name}/-/code-search: q over the files
// at rev. case, word and regex are flags ("1" or "true"); paths holds globs,
// comma-separated or repeated; limit caps the matching lines.
func (s *Server) handleCodeSearch(w http.ResponseWriter, r *http.Request) {
	repo, sha, ok := s.codeSearchTarget(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	query := codesearch.Query{
		Pattern:       q.Get("q"),
		CaseSensitive: queryFlag(q.Get("case")),
		WholeWord:     queryFlag(q.Get("word")),
		Regex:         queryFlag(q.Get("regex")),
	}
	for _, v := range q["paths"] {
		for p := range strings.SplitSeq(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				query.Paths = append(query.Paths, p)
			}
		}
	}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 {
			writeCodeSearchError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		query.MaxResults = n
	}
	res, err := s.search().Search(r.Context(), repo, sha, query)
	if err != nil {
		s.writeCodeSearchEngineError(w, r, err)
		return
	}
	writeCodeSearchJSON(w, res)
}

func queryFlag(v string) bool {
	return v == "1" || v == "true" || v == "on"
}

// writeCodeSearchEngineError maps an engine error to a status: invalid input
// is a 400 with the reason, a full engine a 503, anything else a 500.
func (s *Server) writeCodeSearchEngineError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, codesearch.ErrBadPattern), errors.Is(err, codesearch.ErrBadGlob),
		errors.Is(err, codesearch.ErrBadIdentifier), errors.Is(err, codesearch.ErrBadRevision):
		writeCodeSearchError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "codesearch: "))
	case errors.Is(err, codesearch.ErrBusy):
		w.Header().Set("Retry-After", "1")
		writeCodeSearchError(w, http.StatusServiceUnavailable, "search is busy; try again")
	case r.Context().Err() != nil:
		// The client went away; nobody reads the answer.
	default:
		log.WarnContext(r.Context(), "code search", "path", r.URL.Path, "err", err)
		writeCodeSearchError(w, http.StatusInternalServerError, "search failed")
	}
}

func writeCodeSearchError(w http.ResponseWriter, status int, msg string) {
	writeCodeSearchJSONStatus(w, status, map[string]string{"error": msg})
}

func writeCodeSearchJSON(w http.ResponseWriter, v any) {
	writeCodeSearchJSONStatus(w, http.StatusOK, v)
}

// writeCodeSearchJSONStatus writes v as JSON. File content only ever leaves
// as JSON strings (encoding/json escapes <, > and &), never as HTML, and
// the response is not cached: a private repo's content stays out of shared
// caches.
func writeCodeSearchJSONStatus(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
