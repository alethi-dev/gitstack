package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// handleGitHubMirrorCreate serves POST /repos/{ns}/{name}/mirror/github:
// create a GitHub repository for an existing repo with no GitHub link, link
// it as the repo's mirror, and push every branch to it. Backs
// `gs repo mirror-github` (and, through MirrorRepoToGitHub, the settings
// page's Mirror to GitHub form). PermAdmin: the repo's owners, org
// owners/admins and site admins.
func (s *Server) handleGitHubMirrorCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		GitHubOwner string `json:"github_owner,omitempty"`
		Name        string `json:"name,omitempty"`
		Visibility  string `json:"visibility,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	rec := ctxRepo(r)
	res, err := s.MirrorRepoToGitHub(r.Context(), uiserver.GitHubMirrorRequest{
		Caller: ctxUser(r), Repo: rec,
		GitHubOwner: req.GitHubOwner, Name: req.Name, Visibility: req.Visibility,
	})
	if err != nil {
		writeGitHubRepoError(r.Context(), w, err)
		return
	}
	s.auditIfAdmin(r, "repo.github_mirror.create", "repo", rec.QualifiedName(), map[string]any{
		"owner": res.Link.Owner, "repo": res.Link.Repo,
	})
	resp := map[string]any{
		"github_url":      res.URL,
		"github_mirror":   githubMirrorResponse(res.Link),
		"pending_install": res.PendingInstall,
		"pushing":         append([]string{}, res.Pushing...),
		"managed":         append([]string{}, res.Managed...),
	}
	if res.InstallURL != "" {
		resp["install_url"] = res.InstallURL
	}
	if !res.PendingInstall {
		// A new GitHub repository can still inherit an organization ruleset.
		res.Warnings = append(res.Warnings, s.githubProtectionWarnings(r, rec.Namespace, rec.Name, res.Link, rec.BaseBranch())...)
	}
	if len(res.Warnings) > 0 {
		resp["warnings"] = res.Warnings
	}
	writeJSON(w, http.StatusOK, resp)
}

// MirrorRepoToGitHub creates the GitHub repository req.GitHubOwner/req.Name
// for req.Repo, links it as the repo's mirror the way CreateGitHubRepo
// links a new repo, and starts pushing every branch to it with the resync
// `gs repo resync-github` runs. The repo must have no GitHub link, the app
// must be installed on the GitHub account, and GitHub must not have the
// repository yet: GitStack never links to, or pushes over, a repository
// that already exists. The link's other settings (managed branches, pulls)
// stay at a new mirror's defaults. On a repo whose link still waits for the
// app's access, it finishes that mirror instead (finishPendingMirror).
// Callers check PermAdmin on the repo. A refusal is a
// *uiserver.GitHubRepoError.
func (s *Server) MirrorRepoToGitHub(ctx context.Context, req uiserver.GitHubMirrorRequest) (uiserver.GitHubMirrorResult, error) {
	var none uiserver.GitHubMirrorResult
	if s.ghAppProvider == nil {
		return none, githubRepoRefusalDetails(http.StatusServiceUnavailable, "github_app_disabled", "GitHub App access is not configured.",
			map[string]any{"install_url": "/github/install/start"})
	}
	caller, rec := req.Caller, req.Repo
	if caller == nil || rec == nil {
		return none, githubRepoRefusal(http.StatusBadRequest, "bad_request", "caller and repo required")
	}
	ns := rec.Namespace
	if link := rec.GitHubLink; link.Owner != "" || link.Repo != "" {
		if link.Owner != "" && link.Repo != "" && link.InstallationID == 0 {
			return s.finishPendingMirror(ctx, caller, rec, req)
		}
		return none, githubRepoRefusalDetails(http.StatusConflict, "github_link_exists", fmt.Sprintf(
			"%s already mirrors to GitHub repository %s/%s.", rec.QualifiedName(), link.Owner, link.Repo),
			map[string]any{"owner": link.Owner, "repo": link.Repo})
	}
	// The same per-repo ceiling an import of this repository would get
	// (#197, #215): pushing it to GitHub reads the whole repository.
	limit := s.effectiveImportCap(ctx, ns, caller.IsAdmin)
	if size := s.storageCounter().RepoBytesAt(ctx, ns, rec.Name); limit.bytes > 0 && size > limit.bytes {
		return none, githubRepoRefusal(http.StatusRequestEntityTooLarge, "repo_too_large", limit.tooLarge(size).Error())
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = rec.Name
	}
	visibility := registry.VisibilityPrivate
	if v := strings.TrimSpace(req.Visibility); v != "" {
		visibility = registry.Visibility(v)
		if !registry.ValidVisibility(visibility) {
			return none, githubRepoRefusal(http.StatusBadRequest, "invalid_visibility", "visibility must be 'public' or 'private'")
		}
	}
	token, refusal := s.githubCreateToken(ctx, caller, ns)
	if refusal != nil {
		return none, refusal
	}
	// Default owner: the namespace, when the app is installed on a GitHub
	// account of that name the caller can see (an org's, or the caller's
	// own under the same name), else the caller's GitHub login.
	ghOwner, refusal := s.githubCreateOwner(ctx, ns, strings.TrimSpace(req.GitHubOwner), caller, func() string {
		if _, err := s.ghAppProvider.OwnerInstallation(ctx, token, ns); err == nil && githubapp.ValidOwner(ns) {
			return ns
		}
		return ""
	})
	if refusal != nil {
		return none, refusal
	}
	if !githubapp.ValidRepoName(name) {
		return none, githubRepoRefusal(http.StatusBadRequest, "invalid_github_repo", "name must be a GitHub repository name")
	}
	installURL := githubInstallRepoSettingsURL(rec.Namespace, rec.Name)
	// Before anything is created on GitHub: the app must already be on the
	// owner's account, through an installation the caller's own token can
	// see, so a repository created here is never left where GitStack
	// cannot push and no one can point a repo at someone else's
	// installation.
	inst, err := s.ghAppProvider.OwnerInstallation(ctx, token, ghOwner)
	switch {
	case errors.Is(err, githubapp.ErrInstallationRequired):
		return none, githubRepoRefusalDetails(http.StatusForbidden, "github_app_install_required", fmt.Sprintf(
			"The GitStack app is not installed on the %s GitHub account. Install it there, then retry.", ghOwner),
			map[string]any{"install_url": installURL})
	case errors.Is(err, githubapp.ErrUserAuthorizationRequired):
		return none, githubRepoRefusalDetails(http.StatusForbidden, "github_app_user_auth_required",
			caller.GitHubConnectVerb()+" GitHub to create repositories on it, then retry.",
			map[string]any{"auth_url": githubAppUserAuthBackURL(ns)})
	case errors.Is(err, githubapp.ErrDisabled):
		return none, githubRepoRefusalDetails(http.StatusServiceUnavailable, "github_app_disabled", "GitHub App access is not configured.",
			map[string]any{"install_url": "/github/install/start"})
	case err != nil:
		return none, githubRepoRefusal(http.StatusBadGateway, "github_installation_lookup", err.Error())
	}
	releaseSlot, refusal := s.admitCreateImport(ctx, ns, rec.Name, userPrincipal(caller.ULID))
	if refusal != nil {
		return none, refusal
	}
	defer releaseSlot()
	info, refusal := s.createGitHubRepo(ctx, token, caller, ns, githubapp.CreateRepoRequest{
		Owner: ghOwner, Name: name, Visibility: visibility, DefaultBranch: rec.BaseBranch(),
	}, fmt.Sprintf("GitHub already has a repository named %s/%s. GitStack only mirrors to a new one: pick another name.", ghOwner, name))
	if refusal != nil {
		return none, refusal
	}
	link, pending, err := s.createdRepoLink(ctx, info, []int64{inst.ID})
	if err != nil {
		return none, githubRepoFailure("github_repo_lookup", err)
	}
	// A second mirror request for the repo may have linked it while this
	// one created its GitHub repository. Refuse rather than replace that
	// link; this one's GitHub repository is left empty.
	if fresh, ok := s.repos.Get(ctx, ns, rec.Name); !ok {
		return none, githubRepoRefusal(http.StatusNotFound, "repo_not_found", rec.QualifiedName())
	} else if fresh.GitHubLink.Owner != "" || fresh.GitHubLink.Repo != "" {
		return none, githubRepoRefusal(http.StatusConflict, "github_link_exists", fmt.Sprintf(
			"%s was linked to GitHub repository %s/%s while this mirror was set up; %s/%s on GitHub was created and is empty.",
			rec.QualifiedName(), fresh.GitHubLink.Owner, fresh.GitHubLink.Repo, info.Owner, info.Name))
	}
	if err := s.repos.SetGitHubLink(ctx, ns, rec.Name, link); errors.Is(err, registry.ErrGitHubRepoLinked) {
		return none, githubRepoLinkedRefusal(link.Owner, link.Repo)
	} else if err != nil {
		return none, githubRepoFailure("set_github_link", err)
	}
	s.rememberGitHubInstallation(ctx, caller.ULID, link.InstallationID)
	res := uiserver.GitHubMirrorResult{
		Link: link, URL: "https://github.com/" + link.Owner + "/" + link.Repo,
		PendingInstall: pending,
	}
	if pending {
		// reconcileGitHubPendingLinks pushes once the app is given the
		// repository, and running this again finishes it
		// (finishPendingMirror).
		res.InstallURL = installURL
		return res, nil
	}
	return s.startFirstMirrorPush(ctx, ns, rec.Name, res), nil
}

// startFirstMirrorPush starts pushing every branch of ns/name to its newly
// linked mirror, with the same safe resync as gs repo resync-github. The
// GitHub repository is new and empty, so every branch but the
// GitHub-managed ones pushes. It fills res's Pushing and Managed, or warns
// when the push could not be planned.
func (s *Server) startFirstMirrorPush(ctx context.Context, ns, name string, res uiserver.GitHubMirrorResult) uiserver.GitHubMirrorResult {
	fresh, ok := s.repos.Get(ctx, ns, name)
	if !ok || s.mirror == nil {
		return res
	}
	plan, err := s.mirror.PlanResync(ctx, *fresh, nil)
	if err != nil {
		log.WarnContext(ctx, "github mirror create: first push not planned", "repo", fresh.QualifiedName(), "err", err)
		res.Warnings = append(res.Warnings, "GitStack could not start pushing branches to GitHub. Run gs repo resync-github to push them.")
		return res
	}
	res.Pushing, res.Managed = plan.Pushing, plan.Managed
	repo := *fresh
	go func() {
		if err := s.mirror.RunResync(context.Background(), repo, plan); err != nil {
			log.WarnContext(context.Background(), "github mirror create: first push failed", "repo", repo.QualifiedName(), "err", err)
		}
	}()
	return res
}

// finishPendingMirror finishes a mirror set up earlier whose GitHub
// repository the app could not reach then: rec is linked to it with no
// installation. It looks again through the caller's own installations on
// the link's GitHub account. When one reaches the repository now, the link
// is completed and the first push starts; otherwise the answer is still
// pending, with the install URL. The caller passed the same PermAdmin
// check as a new mirror, so any of the repo's owners or org owners/admins
// can finish it, not only whoever started it. Asking for another owner or
// name is refused: the repo is already linked to this one.
func (s *Server) finishPendingMirror(ctx context.Context, caller *users.User, rec *registry.Repo, req uiserver.GitHubMirrorRequest) (uiserver.GitHubMirrorResult, error) {
	var none uiserver.GitHubMirrorResult
	link := rec.GitHubLink
	if o, n := strings.TrimSpace(req.GitHubOwner), strings.TrimSpace(req.Name); (o != "" && !strings.EqualFold(o, link.Owner)) || (n != "" && !strings.EqualFold(n, link.Repo)) {
		return none, githubRepoRefusalDetails(http.StatusConflict, "github_link_exists", fmt.Sprintf(
			"%s is linked to GitHub repository %s/%s, which is waiting for the GitStack app's access. Finish that mirror first.", rec.QualifiedName(), link.Owner, link.Repo),
			map[string]any{"owner": link.Owner, "repo": link.Repo})
	}
	installURL := githubInstallRepoSettingsURL(rec.Namespace, rec.Name)
	pending := uiserver.GitHubMirrorResult{
		Link: link, URL: "https://github.com/" + link.Owner + "/" + link.Repo,
		PendingInstall: true, InstallURL: installURL,
	}
	token, refusal := s.githubCreateToken(ctx, caller, rec.Namespace)
	if refusal != nil {
		return none, refusal
	}
	inst, err := s.ghAppProvider.OwnerInstallation(ctx, token, link.Owner)
	switch {
	case errors.Is(err, githubapp.ErrInstallationRequired):
		return pending, nil
	case errors.Is(err, githubapp.ErrUserAuthorizationRequired):
		return none, githubRepoRefusalDetails(http.StatusForbidden, "github_app_user_auth_required",
			caller.GitHubConnectVerb()+" GitHub to finish the mirror, then retry.",
			map[string]any{"auth_url": githubAppUserAuthBackURL(rec.Namespace)})
	case err != nil:
		return none, githubRepoRefusal(http.StatusBadGateway, "github_installation_lookup", err.Error())
	}
	info, err := s.ghAppProvider.FindRepo(ctx, []int64{inst.ID}, link.Owner, link.Repo)
	switch {
	case errors.Is(err, githubapp.ErrInstallationRequired):
		return pending, nil
	case errors.Is(err, githubapp.ErrRepoNotFound):
		return none, githubRepoRefusal(http.StatusNotFound, "github_repo_not_found", fmt.Sprintf(
			"GitHub has no repository %s/%s any more.", link.Owner, link.Repo))
	case err != nil:
		return none, githubRepoRefusal(http.StatusBadGateway, "github_repo_lookup", err.Error())
	}
	if !link.PendingMatches(info.RepoID) {
		return none, githubRepoRefusal(http.StatusNotFound, "github_repo_not_found", fmt.Sprintf(
			"GitHub has no repository %s/%s any more.", link.Owner, link.Repo))
	}
	link.Owner, link.Repo, link.RepoID, link.InstallationID = info.Owner, info.Name, info.RepoID, info.InstallationID
	link.MirrorEnabled = true
	link.LastMirrorError = ""
	if err := s.repos.SetGitHubLink(ctx, rec.Namespace, rec.Name, link); errors.Is(err, registry.ErrGitHubRepoLinked) {
		return none, githubRepoLinkedRefusal(link.Owner, link.Repo)
	} else if err != nil {
		return none, githubRepoFailure("set_github_link", err)
	}
	s.rememberGitHubInstallation(ctx, caller.ULID, link.InstallationID)
	res := uiserver.GitHubMirrorResult{Link: link, URL: "https://github.com/" + link.Owner + "/" + link.Repo}
	return s.startFirstMirrorPush(ctx, rec.Namespace, rec.Name, res), nil
}

// githubInstallRepoSettingsURL starts the GitHub App install and comes back
// to the repo's settings.
func githubInstallRepoSettingsURL(ns, name string) string {
	return "/github/install/start?next=" + url.QueryEscape("/"+url.PathEscape(ns)+"/"+url.PathEscape(name)+"/settings")
}
