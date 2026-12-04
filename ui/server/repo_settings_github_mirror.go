package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// githubSection is the ?section= value and anchor of the GitHub section,
// which routes a Mirror to GitHub outcome there.
const githubSection = "github"

// repoSettingsGitHubMirror is the GitHub section of a repo with no working
// mirror (repoSettingsGitHub returned nil): the Mirror to GitHub form, or
// the wait on the GitHub App when the repo is linked to a GitHub repository
// the app cannot reach yet. nil when the server has no GitHub App.
func (s *Server) repoSettingsGitHubMirror(ctx context.Context, rec *registry.Repo, viewer *users.User, q url.Values) *views.RepoSettingsGitHubMirror {
	if !s.githubAppOn() || s.opts.MirrorRepoToGitHub == nil {
		return nil
	}
	m := &views.RepoSettingsGitHubMirror{Action: repoGitHubMirrorAction(rec.Namespace, rec.Name)}
	if link := rec.GitHubLink; link.Owner != "" || link.Repo != "" {
		m.PendingRepo = link.Owner + "/" + link.Repo
		m.InstallURL = repoSettingsBackURL("/github/install/start", rec)
		m.StillPending = q.Get("section") == githubSection && q.Get("pending") != ""
		if q.Get("section") == githubSection && q.Get("err") != "" {
			m.Error, m.FixLabel, m.FixURL = s.githubMirrorErrMessage(ctx, rec, q.Get("err"))
		}
		return m
	}
	m.Owner, m.Name, m.Visibility = s.githubMirrorDefaultOwner(ctx, rec, viewer), rec.Name, string(registry.VisibilityPrivate)
	if q.Get("section") == githubSection && q.Get("err") != "" {
		// Refill what was submitted, so a refusal is fixed in place.
		if q.Has("owner") {
			m.Owner = q.Get("owner")
		}
		if v := q.Get("gh_name"); v != "" {
			m.Name = v
		}
		if q.Get("visibility") == string(registry.VisibilityPublic) {
			m.Visibility = string(registry.VisibilityPublic)
		}
		m.Error, m.FixLabel, m.FixURL = s.githubMirrorErrMessage(ctx, rec, q.Get("err"))
	}
	return m
}

// githubMirrorDefaultOwner fills the form's owner: an org namespace's
// GitHub account, else the viewer's GitHub login. Left empty, the server
// picks (the namespace, when the app is installed on it).
func (s *Server) githubMirrorDefaultOwner(ctx context.Context, rec *registry.Repo, viewer *users.User) string {
	if s.opts.OrgNamespaces != nil {
		if org, ok := s.opts.OrgNamespaces.ByHandle(ctx, rec.Namespace); ok && org.GitHubOwner != "" {
			return org.GitHubOwner
		}
	}
	if viewer != nil {
		return viewer.GitHubLogin
	}
	return ""
}

// githubMirrorErrMessage is how a refused mirror reads under the form,
// with the link that fixes it when there is one.
func (s *Server) githubMirrorErrMessage(ctx context.Context, rec *registry.Repo, code string) (msg, fixLabel, fixURL string) {
	switch code {
	case "github_link_exists":
		return "This repository already mirrors to GitHub.", "", ""
	case "github_app_install_required":
		return "The GitStack app is not installed on that GitHub account.", "Install the app", repoSettingsBackURL("/github/install/start", rec)
	case "github_app_user_auth_required":
		return "Connect GitHub first.", "Connect GitHub", repoSettingsBackURL("/github/app/user/start", rec)
	case "github_repo_exists":
		return "GitHub already has a repository with that name. Pick another name.", "", ""
	case "repo_too_large":
		return "This repository is over the size limit for a mirror.", "", ""
	case "invalid_github_owner":
		if s.opts.OrgNamespaces != nil {
			if org, ok := s.opts.OrgNamespaces.ByHandle(ctx, rec.Namespace); ok && org.GitHubOwner != "" {
				return "This organization mirrors under the " + org.GitHubOwner + " GitHub account.", "", ""
			}
		}
		return "Enter a GitHub account or organization name.", "", ""
	case "invalid_github_repo":
		return "Repository names use letters, numbers, dots, hyphens and underscores.", "", ""
	case "invalid_visibility":
		return "Choose private or public.", "", ""
	case "github_app_disabled":
		return "GitHub is not set up on this server.", "", ""
	case "create_import_overloaded":
		return "The server is busy. Try again in a minute.", "", ""
	}
	return "Could not mirror to GitHub. Try again.", "", ""
}

// handleRepoGitHubMirror serves POST /{ns}/{name}/settings/github/mirror:
// the settings page's Mirror to GitHub. The mirror itself, every guard
// included, is the JSON API's (Options.MirrorRepoToGitHub).
func (s *Server) handleRepoGitHubMirror(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	if s.opts.MirrorRepoToGitHub == nil || !s.githubAppOn() {
		s.redirectGitHubMirror(w, r, rec, url.Values{"err": {"github_app_disabled"}})
		return
	}
	if r.ParseForm() != nil {
		s.redirectGitHubMirror(w, r, rec, url.Values{"err": {"bad_form"}})
		return
	}
	owner := strings.TrimSpace(r.FormValue("github_owner"))
	name := strings.TrimSpace(r.FormValue("name"))
	visibility := strings.TrimSpace(r.FormValue("visibility"))
	res, err := s.opts.MirrorRepoToGitHub(r.Context(), GitHubMirrorRequest{
		Caller: viewer, Repo: rec, GitHubOwner: owner, Name: name, Visibility: visibility,
	})
	if err != nil {
		code := "failed"
		var refusal *GitHubRepoError
		if errors.As(err, &refusal) {
			code = refusal.Code
		}
		if refusal == nil || refusal.Status >= http.StatusInternalServerError {
			log.WarnContext(r.Context(), "repo settings mirror to github", "repo", rec.QualifiedName(), "err", err)
		}
		s.redirectGitHubMirror(w, r, rec, url.Values{
			"err": {code}, "owner": {owner}, "gh_name": {name}, "visibility": {visibility},
		})
		return
	}
	if res.PendingInstall {
		// A repository the app cannot reach yet: the section waits on it,
		// and Check again (the same post) finishes the mirror once it can.
		s.redirectGitHubMirror(w, r, rec, url.Values{"pending": {"1"}})
		return
	}
	s.redirectGitHubMirror(w, r, rec, url.Values{"mirrored": {"1"}})
}

func (s *Server) redirectGitHubMirror(w http.ResponseWriter, r *http.Request, rec *registry.Repo, q url.Values) {
	q.Set("section", githubSection)
	s.redirectRepoSettingsTarget(w, r, rec, q.Encode(), githubSection)
}

func repoGitHubMirrorAction(ns, name string) string {
	return "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/settings/github/mirror"
}

// repoSettingsBackURL is a GitHub App flow start that returns to rec's
// settings.
func repoSettingsBackURL(start string, rec *registry.Repo) string {
	return start + "?next=" + url.QueryEscape(repoSettingsPath(rec.Namespace, rec.Name))
}

// githubMirrorRailItem is the GitHub section's rail entry for a repo with
// no working mirror.
func githubMirrorRailItem(m *views.RepoSettingsGitHubMirror) views.SettingsRailItem {
	if m.PendingRepo != "" {
		return views.SettingsRailItem{Key: githubSection, Label: "GitHub", Status: "Waiting for the GitHub App", Tone: views.ToneAmber}
	}
	return views.SettingsRailItem{Key: githubSection, Label: "GitHub", Status: "Not mirrored", Tone: views.ToneGray}
}
