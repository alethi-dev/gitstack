package httpapi

import (
	"net/http"
	"path"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// Shared request handling for the repo content reads that work without a
// clone (/search, /symbols, /references, /log, /compare): the rev and path
// parameters, validated and resolved the way the code browser does.

// readPathMaxBytes caps a path parameter.
const readPathMaxBytes = 1024

// resolveReadRev resolves rev to a full commit id in-process, the way the
// tree and blob routes do: a branch name wins over a tag or commit prefix
// of the same spelling. rev is held to the reads' grammar first
// (gitserver.ParseRev: a branch, tag or commit id with plain ~N/^N steps),
// so no request asks for a history search; anything else is a 400
// invalid_ref. An empty rev means the repo's default branch, and the
// returned rev names it. On ok=false the error response has been written.
func (s *Server) resolveReadRev(w http.ResponseWriter, r *http.Request, rev string) (name, sha string, ok bool) {
	rec := ctxRepo(r)
	if rev == "" {
		rev = rec.BaseBranch()
	}
	if !gitserver.ValidRev(rev) {
		writeErr(w, http.StatusBadRequest, "invalid_ref", "invalid rev")
		return "", "", false
	}
	commits, err := s.git.Commits(r.Context(), rec.RepoID(), []string{rev})
	if err != nil {
		writeInternalErr(r.Context(), w, "resolve_rev", err)
		return "", "", false
	}
	if len(commits) == 0 || commits[0].SHA == "" {
		s.writeUnknownRev(w, r, rev, "unknown_rev", "rev not found: "+rev)
		return "", "", false
	}
	return rev, commits[0].SHA, true
}

// writeUnknownRev answers a request for rev, which names no commit of the
// request's repo: 410 commit_rewritten with the commit it is now when a
// history rewrite replaced it, else 404 with code and msg.
func (s *Server) writeUnknownRev(w http.ResponseWriter, r *http.Request, rev, code, msg string) {
	if s.rewrites != nil {
		now, err := s.rewrites.CurrentRev(r.Context(), ctxRepo(r).RepoID(), rev)
		if err != nil {
			writeInternalErr(r.Context(), w, "rewritten_commit", err)
			return
		}
		if now != "" {
			writeErrDetails(w, http.StatusGone, "commit_rewritten",
				rev+" was replaced when an owner rewrote this repo's history; it is now "+now, map[string]any{"rev": now})
			return
		}
	}
	writeErr(w, http.StatusNotFound, code, msg)
}

// cleanReadPath validates a path parameter: a clean path relative to the
// repo root, with surrounding slashes trimmed ("" for the root). ok is
// false, after a 400 invalid_path, for a "." or ".." segment, a
// backslash, a control byte, or an over-long path.
func cleanReadPath(w http.ResponseWriter, p string) (string, bool) {
	p = strings.Trim(p, "/")
	if p == "" {
		return "", true
	}
	bad := len(p) > readPathMaxBytes || strings.Contains(p, "\\") || path.Clean(p) != p
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			bad = true
		}
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "." || seg == ".." {
			bad = true
		}
	}
	if bad {
		writeErr(w, http.StatusBadRequest, "invalid_path", "invalid path: "+p)
		return "", false
	}
	return p, true
}
