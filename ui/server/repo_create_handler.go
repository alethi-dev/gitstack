package server

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// RepoCreateRequest asks Options.CreateRepo to create the GitStack-hosted
// repo Namespace/Name, with no GitHub repository, for Caller.
type RepoCreateRequest struct {
	Caller    *users.User
	Namespace string
	Name      string
	// Visibility is "public" or "private"; empty is private.
	Visibility string
	// Seed gives main an empty first commit; the web create leaves the repo
	// empty, as gs repo create does by default.
	Seed bool
	// FirstReview is the number the repo's first review gets (R5000), 0
	// for R1: a repo created at a renamed repo's old name starts above
	// that repo's numbers, so an old Reviewed-on link never lands on an
	// unrelated review.
	FirstReview int
}

// handleNamespaceRepoCreate is the create card's GitStack-only create
// (POST /{ns}/-/create): the card's name and visibility, created through
// Options.CreateRepo, which applies the API's owner rule and plan limit.
// An org namespace also needs a manager, as the GitHub create does. A create sends the browser to the
// new repo's page, which shows how to push to it; a refusal re-renders the
// card with the reason.
func (s *Server) handleNamespaceRepoCreate(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	if err := registry.ValidateNamespace(ns); err != nil {
		http.NotFound(w, r)
		return
	}
	viewer, _, authed := s.currentUser(r)
	if !authed {
		http.Redirect(w, r, "/login?next="+url.QueryEscape("/"+ns), http.StatusFound)
		return
	}
	// An org namespace takes web creates from its managers only, as the
	// card and the GitHub create do; others get the org settings page's
	// 404. The API's own rule (any member) is unchanged.
	if s.opts.OrgNamespaces != nil {
		if _, isOrg := s.opts.OrgNamespaces.ByHandle(r.Context(), ns); isOrg && !canManageOrg(viewer, ns) {
			http.NotFound(w, r)
			return
		}
	}
	form := views.ReposPageGitHubCreate{PlainFirst: viewer.GitHubUnconnected()}
	if err := r.ParseForm(); err != nil {
		form.Error = "Invalid create form."
		s.writeGitHubCreateError(w, r, ns, form)
		return
	}
	form.Name = strings.TrimSpace(r.FormValue("name"))
	form.GitHubOwner = strings.TrimSpace(r.FormValue("github_owner"))
	form.Visibility = strings.TrimSpace(r.FormValue("visibility"))
	if form.Visibility == "" {
		form.Visibility = string(registry.VisibilityPrivate)
	}
	if !registry.ValidVisibility(registry.Visibility(form.Visibility)) {
		form.Error = "Choose private or public visibility."
		s.writeGitHubCreateError(w, r, ns, form)
		return
	}
	if !registry.ValidName(form.Name) {
		form.Error = "Repository name can use letters, numbers, underscores, and hyphens."
		s.writeGitHubCreateError(w, r, ns, form)
		return
	}
	if s.opts.CreateRepo == nil {
		form.Error = "Repository creation is not configured on this server."
		s.writeGitHubCreateError(w, r, ns, form)
		return
	}
	rec, err := s.opts.CreateRepo(r.Context(), RepoCreateRequest{
		Caller: viewer, Namespace: ns, Name: form.Name, Visibility: form.Visibility,
	})
	if err != nil {
		var refusal *GitHubRepoError
		if errors.As(err, &refusal) {
			form.Error = repoCreateFormError(refusal)
		} else {
			form.Error = "GitStack repository creation failed."
		}
		if refusal == nil || refusal.Status >= http.StatusInternalServerError {
			log.WarnContext(r.Context(), "ui repo create", "repo", ns+"/"+form.Name, "err", err)
		}
		s.writeGitHubCreateError(w, r, ns, form)
		return
	}
	target := "/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name)
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// repoCreateFormError is how a refused GitStack-only create reads in the
// create card.
func repoCreateFormError(e *GitHubRepoError) string {
	switch e.Code {
	case "already_exists":
		return "A GitStack repository with that name already exists."
	case "invalid_name", "invalid_repo_name":
		return "Repository name can use letters, numbers, underscores, and hyphens."
	case "invalid_visibility":
		return "Choose private or public visibility."
	case "forbidden", "unknown_namespace", "invalid_namespace":
		return "You can't create repositories here."
	case "create_import_overloaded":
		return "Too many repositories are being created right now. Try again in a moment."
	case "leftover_repo_dir":
		return "That name is held by a leftover repository. Ask the operator to remove it."
	}
	if e.Status >= http.StatusInternalServerError {
		return "GitStack repository creation failed."
	}
	return asSentence(e.Message)
}

// namespaceRepoCreateAction is the GitStack-only create's POST target.
func namespaceRepoCreateAction(ns string) string {
	return "/" + url.PathEscape(ns) + "/-/create"
}

// withPlainCreate fills in the create card's GitStack-only create for ns:
// its action when the server wires Options.CreateRepo, and whether the
// card offers it alone (no GitHub App; the demo keeps its GitHub card).
func (s *Server) withPlainCreate(ns string, form *views.ReposPageGitHubCreate, demo bool) {
	if s.opts.CreateRepo == nil || demo {
		return
	}
	form.PlainAction = namespaceRepoCreateAction(ns)
	form.GitHubOff = !s.githubAppOn()
}

// canCreateRepoCard reports whether a namespace manager gets the create
// card: the server can create a GitHub repository or a GitStack-only one.
func (s *Server) canCreateRepoCard() bool {
	return s.githubAppOn() || s.opts.CreateRepo != nil
}
