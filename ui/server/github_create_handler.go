package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// GitHubCreateRequest asks Options.CreateGitHubRepo to create the GitHub
// repository GitHubOwner/Name and the GitStack repo Namespace/Name mirroring
// it, for Caller.
type GitHubCreateRequest struct {
	Caller    *users.User
	Namespace string
	Name      string
	// GitHubOwner is the GitHub account to create under. Empty defaults to
	// an org namespace's GitHub account, else the caller's GitHub login. In
	// an org namespace it must be the org's GitHub account.
	GitHubOwner string
	// Visibility is "public" or "private"; empty is private.
	Visibility string
	// FirstReview starts the repo's review numbers there (R5000); 0 starts
	// at R1.
	FirstReview int
}

// GitHubMirrorRequest asks Options.MirrorRepoToGitHub to create a GitHub
// repository for Repo, an existing GitStack repo with no GitHub link, link
// it as Repo's mirror and push every branch to it, for Caller.
type GitHubMirrorRequest struct {
	Caller *users.User
	Repo   *registry.Repo
	// GitHubOwner is the GitHub account to create under. Empty defaults to
	// an org namespace's GitHub account, else the namespace when the app is
	// installed on a GitHub account of that name, else the caller's GitHub
	// login.
	GitHubOwner string
	// Name is the GitHub repository's name; empty is Repo's name.
	Name string
	// Visibility is "public" or "private"; empty is private.
	Visibility string
}

// GitHubMirrorResult is a mirror that MirrorRepoToGitHub set up.
type GitHubMirrorResult struct {
	// Link is the repo's new GitHub link.
	Link registry.GitHubLink
	// URL is the GitHub repository's page.
	URL string
	// PendingInstall: the app cannot reach the new repository yet, so
	// nothing was pushed; mirroring starts once it is given the repository
	// on GitHub. InstallURL is where to do that.
	PendingInstall bool
	InstallURL     string
	// Pushing are the branches being pushed in the background; Managed the
	// GitHub-managed ones, which are never pushed.
	Pushing []string
	Managed []string
	// Warnings are problems that did not stop the mirror, such as GitHub
	// rules that will refuse GitStack's pushes.
	Warnings []string
}

func (s *Server) handleNamespaceGitHubCreate(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	if err := registry.ValidateNamespace(ns); err != nil {
		http.NotFound(w, r)
		return
	}
	viewer, _, authed := s.currentUser(r)
	if !authed {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.Path), http.StatusFound)
		return
	}
	// The create target may be a user namespace (owner only) or an existing org
	// namespace (owner/admin, site admins act as owner). Non-managers get the
	// same 404 the org settings page gives. The repo is owned by the creating
	// viewer's ULID either way.
	orgCreate, orgGitHubOwner := false, ""
	if userOwner, isUser := s.opts.Users.ByHandle(r.Context(), ns); isUser {
		if !canManageNamespace(viewer, userOwner) {
			http.Error(w, "namespace owner required", http.StatusForbidden)
			return
		}
	} else if org, isOrg := s.opts.OrgNamespaces.ByHandle(r.Context(), ns); isOrg {
		if !canManageOrg(viewer, ns) {
			http.NotFound(w, r)
			return
		}
		orgCreate, orgGitHubOwner = true, org.GitHubOwner
	} else {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.writeGitHubCreateError(w, r, ns, views.ReposPageGitHubCreate{
			Action: namespaceGitHubCreateAction(ns),
			Error:  "Invalid create form.",
		})
		return
	}

	form := views.ReposPageGitHubCreate{
		Action:      namespaceGitHubCreateAction(ns),
		Name:        strings.TrimSpace(r.FormValue("name")),
		GitHubOwner: strings.TrimSpace(r.FormValue("github_owner")),
		Visibility:  strings.TrimSpace(r.FormValue("visibility")),
	}
	waitingAuth := r.FormValue("github_user_auth_wait") == "1"
	waitingInstall := r.FormValue("github_install_wait") == "1"
	// Repos created into an org namespace target the org's GitHub account;
	// the create refuses any other owner there, so a manager cannot link a
	// repo under an arbitrary GitHub account into the org's namespace.
	if form.GitHubOwner == "" {
		if orgCreate {
			form.GitHubOwner = orgGitHubOwner
		} else {
			form.GitHubOwner = viewer.GitHubLogin
		}
	}
	if form.Visibility == "" {
		form.Visibility = string(registry.VisibilityPrivate)
	}
	visibility := registry.Visibility(form.Visibility)
	if !registry.ValidVisibility(visibility) {
		form.Error = "Choose private or public visibility."
		s.writeGitHubCreateError(w, r, ns, form)
		return
	}
	if !registry.ValidName(form.Name) {
		form.Error = "Repository name can use letters, numbers, underscores, and hyphens."
		s.writeGitHubCreateError(w, r, ns, form)
		return
	}
	if !s.githubAppOn() || s.opts.GitHubAppProvider == nil || s.opts.CreateGitHubRepo == nil {
		form.Error = "GitHub repo creation is not configured on this server."
		s.writeGitHubCreateError(w, r, ns, form)
		return
	}
	if form.GitHubOwner == "" && viewer.GitHubUnconnected() && !waitingAuth {
		// No GitHub account to create under: connect one first. The
		// connect callback records the account GitHub names (GET /user,
		// then users.Store.SetGitHubAccount, with its mismatch and taken
		// refusals), so the popup's completion resubmits the form and the
		// owner defaults to that login. The local stand-in names no
		// account: there the resubmit asks for the owner instead of
		// connecting again.
		setGitHubUserAuthWaiting(ns, &form, false)
		form.Notice = "Connect GitHub so GitStack can create the repository under your GitHub account."
		s.writeGitHubCreateError(w, r, ns, form)
		return
	}
	if form.GitHubOwner == "" {
		form.Error = "Enter a GitHub account or organization."
		s.writeGitHubCreateError(w, r, ns, form)
		return
	}
	if !githubapp.ValidOwner(form.GitHubOwner) {
		form.Error = "GitHub account names use letters, numbers, and single hyphens."
		s.writeGitHubCreateError(w, r, ns, form)
		return
	}
	if existing, exists := s.opts.Repos.Get(r.Context(), ns, form.Name); exists {
		if s.tryCompletePendingGitHubCreate(r.Context(), viewer, existing, &form, waitingInstall) {
			s.writeGitHubCreateSuccess(w, r, ns, form)
			return
		}
		s.writeGitHubCreateError(w, r, ns, form)
		return
	}

	// The create itself, every guard included, is the JSON API's.
	rec, pendingInstall, err := s.opts.CreateGitHubRepo(r.Context(), GitHubCreateRequest{
		Caller: viewer, Namespace: ns, Name: form.Name,
		GitHubOwner: form.GitHubOwner, Visibility: form.Visibility,
	})
	if err != nil {
		var refusal *GitHubRepoError
		switch {
		case !errors.As(err, &refusal):
			log.WarnContext(r.Context(), "ui github create", "repo", ns+"/"+form.Name, "err", err)
			form.Error = "GitStack repository creation failed."
		case refusal.Code == "github_app_user_auth_required":
			setGitHubUserAuthWaiting(ns, &form, waitingAuth)
		default:
			form.Error = githubCreateFormError(refusal)
		}
		s.writeGitHubCreateError(w, r, ns, form)
		return
	}
	if pendingInstall {
		setGitHubCreateInstallWaiting(ns, &form, waitingInstall)
		form.Notice = "Created " + rec.QualifiedName() + ". Select the new GitHub repository in the app settings to activate mirroring."
		s.writeGitHubCreateSuccess(w, r, ns, form)
		return
	}
	form.Created = true
	form.Notice = "Created " + rec.QualifiedName() + " and connected GitHub mirroring."
	s.writeGitHubCreateSuccess(w, r, ns, form)
}

// githubCreateFormError is how a refused create reads in the create card,
// on the same terms as githubImportFormError.
func githubCreateFormError(e *GitHubRepoError) string {
	switch e.Code {
	case "github_app_disabled":
		return "GitHub repo creation is not configured on this server."
	case "github_repo_exists":
		return "That GitHub repository already exists. Import it instead."
	case "github_repo_create":
		return "GitHub repository creation failed: " + e.Message
	case "github_app_user_token":
		return "GitHub authorization could not be loaded."
	case "gitstack_repo_create":
		return "GitStack repository creation failed."
	case "invalid_repo_name":
		return "Repository name can use letters, numbers, underscores, and hyphens."
	case "already_exists":
		return "A GitStack repository with that name already exists."
	}
	if e.Status >= http.StatusInternalServerError && e.Err != nil {
		return "GitStack repository creation failed."
	}
	return asSentence(e.Message)
}

func (s *Server) tryCompletePendingGitHubCreate(ctx context.Context, viewer *users.User, rec *registry.Repo, form *views.ReposPageGitHubCreate, waitingInstall bool) bool {
	link := rec.GitHubLink
	if link.Owner == "" || link.Repo == "" || link.InstallationID != 0 || !strings.EqualFold(link.Owner, form.GitHubOwner) || !strings.EqualFold(link.Repo, form.Name) {
		form.Error = "A GitStack repository with that name already exists."
		return false
	}
	info, err := s.opts.GitHubAppProvider.FindRepo(ctx, viewer.GitHubInstallations, link.Owner, link.Repo)
	if err != nil {
		if errors.Is(err, githubapp.ErrInstallationRequired) {
			setGitHubCreateInstallWaiting(rec.Namespace, form, waitingInstall)
			form.Notice = "Select this repository in the GitHub App settings, then GitStack will finish mirroring."
		} else {
			log.WarnContext(ctx, "ui github create pending repo lookup", "repo", rec.QualifiedName(), "err", err)
			form.Error = "GitHub App installation lookup failed."
		}
		return false
	}
	if !link.PendingMatches(info.RepoID) {
		form.Error = "The GitHub repository " + link.Owner + "/" + link.Repo + " is no longer the one GitStack created."
		return false
	}
	link.Owner = info.Owner
	link.Repo = info.Name
	link.RepoID = info.RepoID
	link.InstallationID = info.InstallationID
	link.MirrorEnabled = true
	link.LastMirrorError = ""
	if err := s.opts.Repos.SetGitHubLink(ctx, rec.Namespace, rec.Name, link); errors.Is(err, registry.ErrGitHubRepoLinked) {
		form.Error = "That GitHub repository is already linked to another GitStack repository."
		return false
	} else if err != nil {
		form.Error = "GitStack repository metadata could not be updated."
		return false
	}
	form.Created = true
	form.Notice = "GitHub mirroring is connected for " + rec.QualifiedName() + "."
	return true
}

// unreadableGitHubToken is a stored GitHub user token that no longer
// decrypts (GITSTACK_SECRET_KEY was rotated): the user has to authorize
// again, as when there is no token.
func unreadableGitHubToken(err error) error {
	return fmt.Errorf("%w: decrypt stored github token (was GITSTACK_SECRET_KEY changed?): %w", githubapp.ErrUserAuthorizationRequired, err)
}

func (s *Server) githubAppUserAccessToken(ctx context.Context, user *users.User) (string, error) {
	if user == nil || user.GitHubAppAccessToken == "" {
		return "", githubapp.ErrUserAuthorizationRequired
	}
	access, err := githubapp.OpenSecret(s.opts.GitHubSecretKey, user.GitHubAppAccessToken)
	if err != nil {
		return "", unreadableGitHubToken(err)
	}
	exp, _ := time.Parse(time.RFC3339, user.GitHubAppAccessTokenExpiresAt)
	if exp.IsZero() || time.Now().Before(exp.Add(-5*time.Minute)) {
		return access, nil
	}
	if user.GitHubAppRefreshToken == "" {
		return "", githubapp.ErrUserAuthorizationRequired
	}
	refreshExp, _ := time.Parse(time.RFC3339, user.GitHubAppRefreshTokenExpiresAt)
	if !refreshExp.IsZero() && time.Now().After(refreshExp.Add(-5*time.Minute)) {
		return "", githubapp.ErrUserAuthorizationRequired
	}
	refresh, err := githubapp.OpenSecret(s.opts.GitHubSecretKey, user.GitHubAppRefreshToken)
	if err != nil {
		return "", unreadableGitHubToken(err)
	}
	token, err := s.opts.GitHubAppProvider.RefreshUserToken(ctx, refresh)
	if err != nil {
		return "", err
	}
	if err := s.storeGitHubAppUserToken(ctx, user.ULID, token); err != nil {
		return "", err
	}
	return token.AccessToken, nil
}

func (s *Server) storeGitHubAppUserToken(ctx context.Context, userULID string, token githubapp.UserToken) error {
	if token.AccessToken == "" {
		return githubapp.ErrUserAuthorizationRequired
	}
	access, err := githubapp.SealSecret(s.opts.GitHubSecretKey, token.AccessToken)
	if err != nil {
		return err
	}
	stored := users.GitHubAppTokens{
		AccessToken:          access,
		AccessTokenExpiresAt: formatGitHubAppTime(token.AccessTokenExpiresAt),
	}
	if token.RefreshToken != "" {
		refresh, err := githubapp.SealSecret(s.opts.GitHubSecretKey, token.RefreshToken)
		if err != nil {
			return err
		}
		stored.RefreshToken = refresh
		stored.RefreshTokenExpiresAt = formatGitHubAppTime(token.RefreshTokenExpiresAt)
	}
	return s.opts.Users.SetGitHubAppTokens(ctx, userULID, stored)
}

func formatGitHubAppTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func setGitHubUserAuthWaiting(ns string, form *views.ReposPageGitHubCreate, waitingForAuth bool) {
	form.Notice = "Authorize the GitHub App so GitStack can create the GitHub repository."
	form.AuthURL = githubAppUserAuthNotifyURL(ns)
	form.WaitingAuth = true
	form.OpenAuth = !waitingForAuth
}

func setGitHubCreateInstallWaiting(ns string, form *views.ReposPageGitHubCreate, waitingForInstall bool) {
	form.InstallURL = githubInstallNotifyURL(ns)
	form.WaitingInstall = true
	form.OpenInstall = !waitingForInstall
	if form.Notice == "" {
		form.Notice = "Select this repository in the GitHub App settings to activate mirroring."
	}
}

func (s *Server) writeGitHubCreateError(w http.ResponseWriter, r *http.Request, ns string, form views.ReposPageGitHubCreate) {
	if form.Action == "" {
		form.Action = namespaceGitHubCreateAction(ns)
	}
	if form.GitHubOwner == "" {
		if viewer, _, ok := s.currentUser(r); ok {
			form.GitHubOwner = viewer.GitHubLogin
			form.OwnerOptional = form.GitHubOwner == "" && viewer.GitHubUnconnected()
		}
	}
	if form.Visibility == "" {
		form.Visibility = string(registry.VisibilityPrivate)
	}
	form.Popover = s.githubCardsAsPopovers(r)
	s.withPlainCreate(ns, &form, false)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = views.GitHubCreateCard(form, false).Render(r.Context(), w)
}

func (s *Server) writeGitHubCreateSuccess(w http.ResponseWriter, r *http.Request, ns string, form views.ReposPageGitHubCreate) {
	if form.Action == "" {
		form.Action = namespaceGitHubCreateAction(ns)
	}
	if form.Visibility == "" {
		form.Visibility = string(registry.VisibilityPrivate)
	}
	s.withPlainCreate(ns, &form, false)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	viewer, _, authed := s.currentUser(r)
	if authed && s.githubCardsAsPopovers(r) {
		form.Popover = true
		_ = views.GitHubCreateDashboardSuccess(form, s.githubCardsTable(r, viewer)).Render(r.Context(), w)
		return
	}
	if !authed {
		viewer = nil
	}
	items := s.repoPageItems(r.Context(), readableNamespaceRepos(s.sortedHydratedRepos(r.Context()), ns, viewer))
	sectionTitle, emptyMessage := namespaceRepoListCopy(true)
	_ = views.GitHubCreateSuccess(form, sectionTitle, emptyMessage, items).Render(r.Context(), w)
}

func namespaceGitHubCreateAction(ns string) string {
	return "/" + url.PathEscape(ns) + "/create/github"
}

func githubAppUserAuthNotifyURL(ns string) string {
	return "/github/app/user/start?notify_opener=1&next=" + url.QueryEscape("/"+url.PathEscape(ns))
}

// GitHubMirrorRemoval is what removing a repo's GitHub mirror would meet
// (Options.GitHubMirrorRemoval): what blocks it, and the required checks
// only GitHub reports, which fail closed once it is gone.
type GitHubMirrorRemoval struct {
	// ManagedBranches are the base branch policy's [mirror] github_managed
	// entries: GitHub owns those branches, which would freeze unlinked.
	ManagedBranches []string
	// PullRequestReviews are the open reviews made from GitHub pull
	// requests, by id: they merge on GitHub, and unlinked they could
	// neither merge nor move.
	PullRequestReviews []string
	// GitHubOnlyChecks are the policy's required checks no other CI
	// integration of the repo reports.
	GitHubOnlyChecks []string
	// Rewritten: the repo's history was rewritten and GitHub refuses it so
	// far, which holds every land. Removing the mirror is the way out, so
	// nothing blocks it.
	Rewritten bool
}

// Blocked reports whether something refuses the removal.
func (r GitHubMirrorRemoval) Blocked() bool {
	return !r.Rewritten && (len(r.ManagedBranches) > 0 || len(r.PullRequestReviews) > 0)
}
