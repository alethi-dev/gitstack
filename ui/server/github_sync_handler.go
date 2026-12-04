package server

import (
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
)

// handleRepoGitHubSync serves POST /:ns/:name/github/sync — the repo home
// page's "Sync GitHub" button. It runs one synchronous inbound sync (issues,
// pull requests, and the advance-only branch fast-forward) so commits pushed
// straight to GitHub show up without waiting for a webhook delivery or the
// background reconcile poll, then re-reads GitHub's branch protection so the
// page it returns to shows current rules. Write access required, matching the button's
// visibility: a manual sync spends the installation's GitHub API budget, so
// readers don't get the trigger. The outcome rides back to the repo page in
// ?github_sync= rather than an error page, so a failed sync leaves the user
// on the page with a retryable notice instead of a dead end.
func (s *Server) handleRepoGitHubSync(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	rec, _ := s.opts.Repos.Get(r.Context(), ns, name)
	if _, _, ok := s.gateRepoWrite(w, r, rec); !ok {
		return
	}
	if s.opts.GitHubSyncNow == nil || !rec.GitHubLink.Configured() {
		http.NotFound(w, r)
		return
	}
	outcome := "ok"
	if err := s.opts.GitHubSyncNow(r.Context(), ns, name); err != nil {
		log.WarnContext(r.Context(), "manual github sync failed", "repo", ns+"/"+name, "err", err)
		outcome = "failed"
	} else {
		// A manual sync is also how a user checks a rule they just changed
		// on GitHub, so the protection banner shouldn't lag behind it.
		s.recheckProtection(r.Context(), rec)
	}
	target := "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "?github_sync=" + outcome
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}
