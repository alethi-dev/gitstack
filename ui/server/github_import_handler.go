package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// GitHubImportRequest asks Options.ImportGitHubRepo to import the GitHub
// repository Owner/Repo for Caller.
type GitHubImportRequest struct {
	Caller *users.User
	Owner  string
	Repo   string
	// OrgNamespace, when set, imports into that existing org namespace and
	// accepts only a repository GitHub reports as owned by the org's GitHub
	// account. Empty imports into the caller's own namespace, or into a
	// GitHub org's namespace when the repository belongs to an org GitHub
	// confirms the caller is a member of.
	OrgNamespace string
	// DeferBackfill leaves the issue and pull request sync that follows an
	// import to the caller: a batch import spaces them out instead of
	// starting one per repository at once.
	DeferBackfill bool
}

// GitHubRepoError is a GitHub import or create that Options.ImportGitHubRepo
// or Options.CreateGitHubRepo refused or failed. The JSON API writes it as
// its error envelope; the SSR forms turn Code into the card's message or
// waiting state.
type GitHubRepoError struct {
	// Status, Code, Message and Details are the JSON error envelope's
	// (docs/api/error-codes.md). Message is user-facing.
	Status  int
	Code    string
	Message string
	Details map[string]any
	// RetryAfter is the Retry-After seconds for a refusal that clears on its
	// own (low disk, an overloaded admission pool); empty for the rest.
	RetryAfter string
	// Err is the cause of an internal failure: logged, never shown.
	Err error
}

func (e *GitHubRepoError) Error() string {
	if e.Err != nil {
		return e.Code + ": " + e.Err.Error()
	}
	return e.Code + ": " + e.Message
}

func (e *GitHubRepoError) Unwrap() error { return e.Err }

func (s *Server) handleNamespaceGitHubImport(w http.ResponseWriter, r *http.Request) {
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
	// The import target may be a user namespace (owner only) or an existing org
	// namespace (owner/admin, site admins act as owner). Non-managers get the
	// same 404 the org settings page gives, never a management surface. Every
	// imported repo lands under the importing viewer's ULID; a user-namespace
	// import already requires viewer==owner, so that ULID is always the
	// viewer's.
	orgNS := ""
	if userOwner, isUser := s.opts.Users.ByHandle(r.Context(), ns); isUser {
		if !canManageNamespace(viewer, userOwner) {
			http.Error(w, "namespace owner required", http.StatusForbidden)
			return
		}
	} else if _, isOrg := s.opts.OrgNamespaces.ByHandle(r.Context(), ns); isOrg {
		if !canManageOrg(viewer, ns) {
			http.NotFound(w, r)
			return
		}
		orgNS = ns
	} else {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.writeGitHubImportError(w, r, ns, views.ReposPageGitHubImport{
			Action: namespaceGitHubImportAction(ns),
			Error:  "Invalid import form.",
		})
		return
	}

	form := views.ReposPageGitHubImport{
		Action: namespaceGitHubImportAction(ns),
		Repo:   strings.TrimSpace(r.FormValue("github_repo")),
	}
	waitingForInstall := r.FormValue("github_auth_wait") == "1"
	ghOwner, ghRepo, err := parseGitHubRepoInput(form.Repo)
	if err != nil {
		form.Error = "Enter a GitHub repository as owner/repo."
		s.writeGitHubImportError(w, r, ns, form)
		return
	}
	if !s.githubAppOn() || s.opts.GitHubAppProvider == nil || s.opts.ImportGitHubRepo == nil {
		form.Error = "GitHub import is not configured on this server."
		s.writeGitHubImportError(w, r, ns, form)
		return
	}
	if viewer.GitHubUnconnected() && !viewer.IsAdmin && !waitingForInstall {
		// No GitHub here at all: GitStack can't check they are an admin of
		// the repository until they connect GitHub (the API refuses the
		// same). The popup's completion resubmits the form, as an
		// install's does.
		setGitHubConnectWaiting(ns, &form, false)
		s.writeGitHubImportError(w, r, ns, form)
		return
	}
	if err := s.githubImportInstallationPreflight(r.Context(), viewer); err != nil {
		switch {
		case errors.Is(err, githubapp.ErrInstallationRequired):
			setGitHubInstallWaiting(ns, &form, waitingForInstall)
		case errors.Is(err, githubapp.ErrDisabled):
			form.Error = "GitHub import is not configured on this server."
		default:
			log.WarnContext(r.Context(), "ui github import installation preflight", "err", err)
			form.Error = "GitHub App installation lookup failed."
		}
		s.writeGitHubImportError(w, r, ns, form)
		return
	}
	// The import itself, every guard included, is the JSON API's. A user-page
	// import of an org repo lands in the org's namespace (rec.Namespace), while
	// ns stays the page the form was posted from, so the htmx response keeps
	// rendering that page's sections and its form keeps posting here.
	rec, err := s.opts.ImportGitHubRepo(r.Context(), GitHubImportRequest{
		Caller: viewer, Owner: ghOwner, Repo: ghRepo, OrgNamespace: orgNS,
	})
	if err != nil {
		var refusal *GitHubRepoError
		switch {
		case !errors.As(err, &refusal):
			log.WarnContext(r.Context(), "ui github import", "repo", form.Repo, "err", err)
			form.Error = "GitHub import failed."
		case refusal.Code == "github_app_install_required":
			setGitHubInstallWaiting(ns, &form, waitingForInstall)
		case refusal.Code == "github_app_user_auth_required" && viewer.GitHubUnconnected():
			setGitHubConnectWaiting(ns, &form, waitingForInstall)
		case refusal.Code == "github_app_user_auth_required":
			setGitHubAuthWaiting(ns, &form, waitingForInstall)
		case refusal.Code == "github_repo_not_found":
			// One answer for a missing repository, a hidden one and one the
			// app is not installed on; the link covers the last.
			form.Error = githubImportFormError(refusal)
			form.InstallURL = githubInstallBackURL(ns)
		default:
			form.Error = githubImportFormError(refusal)
		}
		s.writeGitHubImportError(w, r, ns, form)
		return
	}
	target := "/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name)
	if r.Header.Get("HX-Request") == "true" {
		done := views.ReposPageGitHubImport{
			Action:     namespaceGitHubImportAction(ns),
			InstallURL: githubInstallBackURL(ns),
			Imported:   true,
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if s.githubCardsAsPopovers(r) {
			// The dashboard table spans every namespace the viewer works in,
			// so an org import from the viewer's own home shows up too.
			done.Popover = true
			_ = views.GitHubImportDashboardSuccess(done, s.githubCardsTable(r, viewer)).Render(r.Context(), w)
			return
		}
		items := s.repoPageItems(r.Context(), readableNamespaceRepos(s.sortedHydratedRepos(r.Context()), ns, viewer))
		sectionTitle, emptyMessage := namespaceRepoListCopy(true)
		_ = views.GitHubImportSuccess(done, sectionTitle, emptyMessage, items).Render(r.Context(), w)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// githubImportFormError is how a refused import reads in the import card.
// Refusals whose envelope message is written for a terminal get the card's
// own copy; the rest (the size, storage and membership refusals, which carry
// the numbers and the remedy) show the envelope message as a sentence.
func githubImportFormError(e *GitHubRepoError) string {
	switch e.Code {
	case "github_app_disabled":
		return "GitHub import is not configured on this server."
	case "invalid_github_repo":
		return "Enter a GitHub repository as owner/repo."
	case "github_repo_lookup":
		return "GitHub repository lookup failed."
	case "invalid_repo_name":
		return "That GitHub repository name is not supported by GitStack."
	case "already_exists":
		return "A GitStack repository with that name already exists."
	case "org_namespace_occupied":
		// Operator-actionable refusal (#133): the org login matches a deleted
		// account's namespace that still holds repos.
		return "This organization name matches a GitStack namespace that still holds repositories from a deleted account. Ask the server operator to delete or move them first."
	case "org_handle_collision", "ensure_org", "org_member_sync":
		return "Could not set up the organization namespace."
	case "default_branch":
		return "Imported repository default branch could not be set."
	case "hook_install":
		return "Imported repository hooks could not be installed."
	case "github_import":
		return "GitHub import failed while cloning the repository."
	}
	if e.Status >= http.StatusInternalServerError && e.Err != nil {
		return "GitHub import failed."
	}
	return asSentence(e.Message)
}

// asSentence capitalizes an API envelope message and ends it with a period,
// so it reads like the rest of a card's copy.
func asSentence(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return msg
	}
	if !strings.HasSuffix(msg, ".") {
		msg += "."
	}
	return capitalize(msg)
}

func (s *Server) githubImportInstallationPreflight(ctx context.Context, viewer *users.User) error {
	if s.githubAppMode() != "github" || viewer == nil || len(viewer.GitHubInstallations) == 0 {
		return nil
	}
	hasVerifiedInstall := false
	hasRemovedInstall := false
	for _, installationID := range viewer.GitHubInstallations {
		if installationID == 0 {
			continue
		}
		err := s.opts.GitHubAppProvider.VerifyInstallation(ctx, installationID)
		switch {
		case err == nil:
			hasVerifiedInstall = true
		case errors.Is(err, githubapp.ErrInstallationRequired):
			hasRemovedInstall = true
		default:
			return err
		}
	}
	if !hasVerifiedInstall && hasRemovedInstall {
		return githubapp.ErrInstallationRequired
	}
	return nil
}

// setGitHubAuthWaiting sends the viewer through GitHub authorization in the
// same tab the install flow uses, so GitStack can check their org membership
// with their own token. for_install=1 makes the completion page report an
// install, which is what this card retries on.
func setGitHubAuthWaiting(ns string, form *views.ReposPageGitHubImport, waitingForInstall bool) {
	form.Notice = "In the GitHub tab, authorize GitStack so it can confirm your organization membership. GitStack will retry here when GitHub redirects back."
	form.NoticeLink = "Reconnect GitHub"
	form.InstallURL = "/github/app/user/start?notify_opener=1&for_install=1&next=" + url.QueryEscape("/"+url.PathEscape(ns))
	form.WaitingInstall = true
	form.OpenInstall = !waitingForInstall
}

// setGitHubConnectWaiting is setGitHubAuthWaiting for a viewer with no
// GitHub here at all: they connect it, there is nothing to authorize again.
func setGitHubConnectWaiting(ns string, form *views.ReposPageGitHubImport, waitingForInstall bool) {
	setGitHubAuthWaiting(ns, form, waitingForInstall)
	form.Notice = "In the GitHub tab, connect your GitHub account. GitStack will retry the import here when GitHub redirects back."
	form.NoticeLink = "Connect GitHub"
}

func setGitHubInstallWaiting(ns string, form *views.ReposPageGitHubImport, waitingForInstall bool) {
	form.Notice = "In the GitHub tab, select this repository and click Save. GitStack will retry here when GitHub redirects back."
	form.InstallURL = githubInstallNotifyURL(ns)
	form.WaitingInstall = true
	form.OpenInstall = !waitingForInstall
}

func (s *Server) writeGitHubImportError(w http.ResponseWriter, r *http.Request, ns string, form views.ReposPageGitHubImport) {
	if form.Action == "" {
		form.Action = namespaceGitHubImportAction(ns)
	}
	form.Popover = s.githubCardsAsPopovers(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = views.GitHubImportCard(form, false).Render(r.Context(), w)
}

func parseGitHubRepoInput(raw string) (owner, repo string, err error) {
	raw = strings.TrimSpace(raw)
	parts := strings.Split(raw, "/")
	if len(parts) != 2 {
		return "", "", fmt.Errorf("expected owner/repo")
	}
	owner = strings.TrimSpace(parts[0])
	repo = strings.TrimSpace(parts[1])
	if owner == "" || repo == "" {
		return "", "", fmt.Errorf("expected owner/repo")
	}
	if err := githubapp.ValidateRepoRef(owner, repo); err != nil {
		return "", "", err
	}
	return owner, repo, nil
}

func canManageNamespace(viewer, owner *users.User) bool {
	if viewer == nil || owner == nil {
		return false
	}
	return viewer.ULID == owner.ULID
}

// canManageOrg reports whether viewer may manage the org namespace orgHandle:
// an org owner or admin, or a site admin (who acts as owner). It mirrors the
// role resolution in orgSettingsAccess so the import/create surfaces and the
// org settings page agree on who is a manager.
func canManageOrg(viewer *users.User, orgHandle string) bool {
	if viewer == nil {
		return false
	}
	if viewer.IsAdmin {
		return true
	}
	role := viewer.OrgMemberships[orgHandle]
	return role == registry.OrgRoleOwner || role == registry.OrgRoleAdmin
}

func namespaceGitHubImportAction(ns string) string {
	return "/" + url.PathEscape(ns) + "/import/github"
}

func githubInstallBackURL(ns string) string {
	return "/github/install/start?next=" + url.QueryEscape("/"+url.PathEscape(ns))
}

func githubInstallNotifyURL(ns string) string {
	return "/github/install/start?notify_opener=1&next=" + url.QueryEscape("/"+url.PathEscape(ns))
}
