package server

import (
	"context"
	"net/http"
	"net/url"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The GitHub section's Remove mirror strip (connectors doc, Removing the
// mirror): its blockers show before anyone presses Remove, from the same
// check the owner API's DELETE .../mirror/github runs.

// repoSettingsGitHubRemoval is the strip for rec, nil without the wiring
// or when what removal meets can't be read.
func (s *Server) repoSettingsGitHubRemoval(ctx context.Context, rec *registry.Repo, q url.Values) *views.RepoSettingsGitHubRemoval {
	if s.opts.GitHubMirrorRemoval == nil || s.opts.RemoveGitHubMirror == nil {
		return nil
	}
	m, err := s.opts.GitHubMirrorRemoval(ctx, rec)
	if err != nil {
		log.WarnContext(ctx, "repo settings: read what removing the mirror meets", "repo", rec.QualifiedName(), "err", err)
		return nil
	}
	v := removalView(rec, m)
	if q.Get("section") == githubSection && q.Get("remove_err") == "failed" {
		v.Error = "Couldn't remove the mirror. Try again."
	}
	return v
}

func removalView(rec *registry.Repo, m GitHubMirrorRemoval) *views.RepoSettingsGitHubRemoval {
	v := &views.RepoSettingsGitHubRemoval{
		Action:           repoGitHubRemoveAction(rec.Namespace, rec.Name),
		ManagedBranches:  m.ManagedBranches,
		GitHubOnlyChecks: m.GitHubOnlyChecks,
		Rewritten:        m.Rewritten,
		PolicyURL:        "/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name) + "/blob/" + url.PathEscape(rec.BaseBranch()) + "/.gitstack/policy.toml",
	}
	for _, id := range m.PullRequestReviews {
		v.PullRequestReviews = append(v.PullRequestReviews, views.RepoSettingsReviewLink{
			ID: id, URL: "/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name) + "/reviews/" + id,
		})
	}
	return v
}

func repoGitHubRemoveAction(ns, name string) string {
	return "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/settings/github/remove"
}

// handleRepoGitHubRemove serves POST /{ns}/{name}/settings/github/remove:
// the Remove mirror strip's confirm. A blocked removal goes back to the
// section, which lists the blockers; a done one shows the section unlinked.
func (s *Server) handleRepoGitHubRemove(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	if s.opts.RemoveGitHubMirror == nil || rec.GitHubLink.Owner == "" {
		s.redirectGitHubMirror(w, r, rec, url.Values{})
		return
	}
	_, removed, err := s.opts.RemoveGitHubMirror(r.Context(), viewer, rec)
	switch {
	case err != nil:
		log.WarnContext(r.Context(), "repo settings: remove the GitHub mirror", "repo", rec.QualifiedName(), "err", err)
		s.redirectGitHubMirror(w, r, rec, url.Values{"remove_err": {"failed"}})
	case !removed:
		s.redirectGitHubMirror(w, r, rec, url.Values{"remove_err": {"blocked"}})
	default:
		s.redirectGitHubMirror(w, r, rec, url.Values{"removed": {"1"}})
	}
}
