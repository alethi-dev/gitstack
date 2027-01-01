package server

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// renderUnknownRev answers a page about rev, which names no commit of
// repo. When a history rewrite replaced the commit, it redirects to the
// same page of the commit it is now; else it is a 404. rev is the path
// segment after /{ns}/{name}/{page}/, or the branch query parameter. The
// redirect is a temporary one, since a rewrite can be undone.
func (s *Server) renderUnknownRev(w http.ResponseWriter, r *http.Request, repo gitserver.RepoID, rev string) {
	if s.opts.Rewrites == nil {
		s.renderNotFound(w, r)
		return
	}
	now, err := s.opts.Rewrites.CurrentRev(r.Context(), repo, rev)
	if err != nil {
		s.serverError(w, r, "rewritten commit lookup failed", err)
		return
	}
	if now == "" {
		s.renderNotFound(w, r)
		return
	}
	// "", ns, name, page, rev, rest of the path
	segs := strings.SplitN(r.URL.EscapedPath(), "/", 6)
	q := r.URL.Query()
	switch {
	case q.Get("branch") == rev:
		q.Set("branch", now)
	case len(segs) > 4:
		segs[4] = url.PathEscape(now)
	}
	to := strings.Join(segs, "/")
	if enc := q.Encode(); enc != "" {
		to += "?" + enc
	}
	http.Redirect(w, r, to, http.StatusFound)
}
