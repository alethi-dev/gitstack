package httpapi

import (
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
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

// maxRewrittenAsk caps the ids one rewritten-commits request names.
const maxRewrittenAsk = 100

// handleRewrittenCommits serves GET .../rewritten-commits?sha=...&sha=...:
// for each of those full commit ids that a history rewrite replaced, the
// commit it is now. gs sync asks it where a clone from before a rewrite has
// its own commits.
func (s *Server) handleRewrittenCommits(w http.ResponseWriter, r *http.Request) {
	shas := r.URL.Query()["sha"]
	if len(shas) == 0 || len(shas) > maxRewrittenAsk || slices.ContainsFunc(shas, func(sha string) bool { return !store.ValidSHA(sha) }) {
		writeErr(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("name 1 to %d full commit ids, each as sha", maxRewrittenAsk))
		return
	}
	commits := map[string]string{}
	if s.rewrites != nil {
		found, err := s.rewrites.RewrittenCommits(r.Context(), ctxRepo(r).RepoID(), shas)
		if err != nil {
			writeInternalErr(r.Context(), w, "rewritten_commits", err)
			return
		}
		maps.Copy(commits, found)
	}
	writeJSON(w, http.StatusOK, map[string]any{"commits": commits})
}

// rewrittenMinClient is the first gs whose sync moves a clone from before a
// history rewrite. Delete refuseOldSync when buildinfo.MinClient reaches it.
const rewrittenMinClient = "0.25.0"

// refuseOldSync answers an older gs with the 426 it prints as "Upgrade gs to
// continue: gs update", on a repo whose history was rewritten: its sync
// would change nothing and its push would send the person back to sync. It
// waits until the release check knows a gs that can.
func (s *Server) refuseOldSync(w http.ResponseWriter, r *http.Request, rec *registry.Repo) bool {
	cv, latest := r.Header.Get(protocol.HeaderClient), s.latestRelease()
	if s.rewrites == nil || cv == "" || protocol.Compare(cv, rewrittenMinClient) >= 0 ||
		!protocol.Valid(latest) || protocol.Compare(latest, rewrittenMinClient) < 0 {
		return false
	}
	all, err := s.rewrites.ListRewrites(r.Context(), rec.RepoID())
	if err != nil {
		log.WarnContext(r.Context(), "manifest: was the repo's history rewritten?", "repo", rec.QualifiedName(), "err", err)
		return false
	}
	if !slices.ContainsFunc(all, func(rw gitserver.Rewrite) bool {
		return rw.State == gitserver.RewriteSwitched || rw.State == gitserver.RewriteDone
	}) {
		return false
	}
	w.Header().Set(protocol.HeaderMinClient, rewrittenMinClient)
	writeErrDetails(w, http.StatusUpgradeRequired, "client_upgrade_required",
		"an owner removed something from this repo's history; its clones need gs "+rewrittenMinClient+" or newer; upgrade gs",
		map[string]any{"min": rewrittenMinClient})
	return true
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
