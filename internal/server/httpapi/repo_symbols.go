package httpapi

import (
	"net/http"
	"strconv"

	"github.com/alethi-dev/gitstack/internal/codesearch"
)

// GET /api/v1/repos/{ns}/{name}/symbols?q=&rev=&limit=
// GET /api/v1/repos/{ns}/{name}/references?name=&rev=&path=&line=&member=&qual=&call=
//
// Symbol lookup and go-to-references at one commit, over the same engine
// and caches as the web UI's navbar symbol search and the code browser's
// "find references" (ui/server handleReferences), with its parameters and
// limits. rev defaults to the default branch.

// referencesMaxLine caps the references line parameter, as the web UI
// does.
const referencesMaxLine = 10_000_000

// symbolsResponse is the JSON body of GET .../symbols: the best matching
// declarations, ranked, and how many matched in all.
type symbolsResponse struct {
	Rev         string         `json:"rev"`
	ResolvedSHA string         `json:"resolved_sha"`
	Query       string         `json:"query"`
	Symbols     []symbolResult `json:"symbols"`
	Total       int            `json:"total"`
	// Truncated is set when the symbol index does not hold every
	// declaration at the commit.
	Truncated bool `json:"truncated"`
}

// symbolResult is one declaration.
type symbolResult struct {
	Name string `json:"name"`
	// Kind is func, type, const or var.
	Kind string `json:"kind"`
	Path string `json:"path"`
	Line int    `json:"line"`
}

// referencesResponse is the JSON body of GET .../references: every
// whole-word, case-sensitive mention of name, split into definitions and
// uses, ranked for the file at path.
type referencesResponse struct {
	Rev              string            `json:"rev"`
	ResolvedSHA      string            `json:"resolved_sha"`
	Name             string            `json:"name"`
	Definitions      []referenceResult `json:"definitions"`
	OtherDefinitions []referenceResult `json:"other_definitions,omitempty"`
	// External is the import the name resolves through when it names
	// nothing in this repo; ExternalLikely marks a member access whose
	// type most likely comes from outside the repo.
	External        string                `json:"external,omitempty"`
	ExternalLikely  bool                  `json:"external_likely,omitempty"`
	Files           []referenceFileResult `json:"files"`
	DefinitionCount int                   `json:"definition_count"`
	UseCount        int                   `json:"use_count"`
	FileCount       int                   `json:"file_count"`
	Truncated       bool                  `json:"truncated"`
	TimedOut        bool                  `json:"timed_out"`
}

// referenceResult is one definition line.
type referenceResult struct {
	Path string `json:"path"`
	// Kind is "local" or "field" when the definition was resolved at the
	// clicked site, "" for a repo-wide declaration.
	Kind string `json:"kind,omitempty"`
	searchLine
}

// referenceFileResult is one file's uses of the name.
type referenceFileResult struct {
	Path string       `json:"path"`
	Uses []searchLine `json:"uses"`
}

func (s *Server) handleRepoSymbols(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := q.Get("q")
	if query == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "q is required")
		return
	}
	limit, ok := readLimit(w, q.Get("limit"), 0)
	if !ok {
		return
	}
	rev, sha, ok := s.resolveReadRev(w, r, q.Get("rev"))
	if !ok {
		return
	}
	res, err := s.search.Symbols(r.Context(), ctxRepo(r).RepoID(), sha, query, limit)
	if err != nil {
		writeSearchErr(w, r, err)
		return
	}
	out := symbolsResponse{Rev: rev, ResolvedSHA: sha, Query: query, Total: res.Total, Truncated: res.Truncated,
		Symbols: make([]symbolResult, 0, len(res.Symbols))}
	for _, sym := range res.Symbols {
		out.Symbols = append(out.Symbols, symbolResult{Name: sym.Name, Kind: sym.Kind, Path: sym.Path, Line: sym.Line})
	}
	writeReadJSON(w, out)
}

func (s *Server) handleRepoReferences(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name := q.Get("name")
	if !codesearch.ValidIdentifier(name) {
		writeErr(w, http.StatusBadRequest, "bad_request", "name must be an identifier")
		return
	}
	from, ok := cleanReadPath(w, q.Get("path"))
	if !ok {
		return
	}
	// line, member (x.name), qual (the x) and call (name(...)) say where
	// and how the name is used in path, so the answer resolves it there.
	// Without them it is the plain name match.
	site := codesearch.Site{Member: readFlag(q.Get("member")), Call: readFlag(q.Get("call"))}
	if qual := q.Get("qual"); qual != "" {
		if !codesearch.ValidIdentifier(qual) {
			writeErr(w, http.StatusBadRequest, "bad_request", "qual must be an identifier")
			return
		}
		site.Qual = qual
	}
	if l := q.Get("line"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > referencesMaxLine {
			writeErr(w, http.StatusBadRequest, "bad_request", "invalid line")
			return
		}
		site.Line = n
	}
	rev, sha, ok := s.resolveReadRev(w, r, q.Get("rev"))
	if !ok {
		return
	}
	refs, err := s.search.References(r.Context(), ctxRepo(r).RepoID(), sha, name, from, site)
	if err != nil {
		writeSearchErr(w, r, err)
		return
	}
	out := referencesResponse{
		Rev: rev, ResolvedSHA: sha, Name: refs.Name,
		Definitions:      referenceResults(refs.Definitions),
		OtherDefinitions: referenceResults(refs.OtherDefinitions),
		External:         refs.External, ExternalLikely: refs.ExternalLikely,
		Files:           make([]referenceFileResult, 0, len(refs.Files)),
		DefinitionCount: refs.DefinitionCount, UseCount: refs.UseCount, FileCount: refs.FileCount,
		Truncated: refs.Truncated, TimedOut: refs.TimedOut,
	}
	if len(out.OtherDefinitions) == 0 {
		out.OtherDefinitions = nil
	}
	for _, f := range refs.Files {
		out.Files = append(out.Files, referenceFileResult{Path: f.Path, Uses: searchLines(f.Uses)})
	}
	writeReadJSON(w, out)
}

func referenceResults(in []codesearch.Reference) []referenceResult {
	out := make([]referenceResult, 0, len(in))
	for _, ref := range in {
		line := searchLines([]codesearch.LineMatch{ref.LineMatch})[0]
		out = append(out, referenceResult{Path: ref.Path, Kind: ref.Kind, searchLine: line})
	}
	return out
}
