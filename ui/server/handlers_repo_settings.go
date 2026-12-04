package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/proposal"
	"github.com/alethi-dev/gitstack/ui/views"
)

// repoSettingsPerms is what the viewer may do on the repo settings page:
// manage access (the Access section and its POSTs) and delete the repo (the
// Danger zone). The page renders for anyone holding either, with only the
// sections they hold.
type repoSettingsPerms struct {
	ManageAccess bool
	Delete       bool
}

// repoPerms decides both. Today both are authz.CanAdmin -- the JSON API's
// DELETE /api/v1/repos/{ns}/{name} requires PermAdmin, and so does every
// collaborator mutation -- but they are separate answers so the page and the
// repo home follow whichever rule each action has, rather than assuming
// they match.
func repoPerms(u *users.User, rec *registry.Repo) repoSettingsPerms {
	return repoSettingsPerms{ManageAccess: authz.CanAdmin(u, rec), Delete: authz.CanAdmin(u, rec)}
}

// repoSettingsAccess resolves /{ns}/{name}/settings requests: the caller must
// be signed in and hold at least one of the page's permissions (see
// repoPerms: site admin, namespace owner, owner-collaborator, or org
// owner/admin). Everyone else gets a 404 so the page's existence is not
// revealed, the same posture as org settings.
//
// The record comes back with its grants (repo_grants), which every decision
// on this page reads. Writes the response and returns ok=false on any
// failure.
func (s *Server) repoSettingsAccess(w http.ResponseWriter, r *http.Request) (rec *registry.Repo, viewer *users.User, perms repoSettingsPerms, csrf string, ok bool) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	viewer, csrf, authed := s.currentUser(r)
	if !authed {
		target := "/login?next=" + url.QueryEscape("/"+ns+"/"+name+"/settings")
		// An expired-session htmx POST must not swap the login page into the
		// form it targets; HX-Redirect makes the browser navigate instead
		// (same split as redirectRepoSettings).
		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Redirect", target)
			w.WriteHeader(http.StatusNoContent)
		} else {
			http.Redirect(w, r, target, http.StatusFound)
		}
		return nil, nil, perms, "", false
	}
	rec, found := s.opts.Repos.Get(r.Context(), ns, name)
	if !found {
		s.renderNotFound(w, r)
		return nil, nil, perms, "", false
	}
	perms = repoPerms(viewer, rec)
	if !perms.ManageAccess && !perms.Delete {
		s.renderNotFound(w, r)
		return nil, nil, perms, "", false
	}
	return rec, viewer, perms, csrf, true
}

// repoAccessManager is repoSettingsAccess for the collaborator POSTs, which
// also need the manage-access permission. A viewer who may only delete gets
// the same 404 as anyone else.
func (s *Server) repoAccessManager(w http.ResponseWriter, r *http.Request) (rec *registry.Repo, viewer *users.User, ok bool) {
	rec, viewer, perms, _, ok := s.repoSettingsAccess(w, r)
	if !ok {
		return nil, nil, false
	}
	if !perms.ManageAccess {
		s.renderNotFound(w, r)
		return nil, nil, false
	}
	return rec, viewer, true
}

// enqueueProposalMirror tells the GitHub mirror about a proposal's branch
// move. The proposal moved refs/heads/<res.Branch> with no client push and
// no hook, so nothing else will (issue #243). A creation ("" old tip)
// carries the zero-SHA pre-image, matching what a hook-observed branch
// creation would. This enqueue runs outside the repolock that ordered the
// ref move, so two racing proposals could enqueue out of order and coalesce
// to the older tip; accepted, since mirror-status reports it and the next
// proposal, land, or resync heals it.
func (s *Server) enqueueProposalMirror(ctx context.Context, rec *registry.Repo, res proposal.Result) {
	if s.opts.Mirror == nil {
		return
	}
	old := res.OldBranchTip
	if old == "" {
		old = githubapp.ZeroSHA
	}
	repoCopy := *rec
	s.opts.Mirror.EnqueueRepo(ctx, repoCopy, []githubapp.RefUpdate{{
		Old: old,
		New: res.NewBranchTip,
		Ref: "refs/heads/" + res.Branch,
	}})
}

// reviewIDRe validates the Landing policy section's ?proposed= query param
// before echoing it into its success banner.
var reviewIDRe = regexp.MustCompile(`^R[0-9]+$`)

// handleRepoSettings renders GET /{ns}/{name}/settings: the Access section
// (the effective collaborator list, role management, and the add-by-handle
// form) for viewers who may manage access, and the Danger zone for viewers
// who may delete the repo, beside their status rail.
func (s *Server) handleRepoSettings(w http.ResponseWriter, r *http.Request) {
	rec, viewer, perms, csrf, ok := s.repoSettingsAccess(w, r)
	if !ok {
		return
	}
	data := s.repoSettingsData(r.Context(), rec, viewer, perms, r.URL.Query())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.RepoSettings(data, csrf).Render(r.Context(), w)
}

// repoSettingsData assembles the page from the repo's record. q carries a
// POST's outcome: ?granted=<handle> or ?removed=<handle> after an access
// change, or ?err=<code> (with ?collaborator=<handle> when the refusal
// belongs to one row).
func (s *Server) repoSettingsData(ctx context.Context, effective *registry.Repo, viewer *users.User, perms repoSettingsPerms, q url.Values) views.RepoSettingsData {
	ns, name := effective.Namespace, effective.Name
	if !perms.ManageAccess {
		// Delete only: the page is the Danger zone and nothing else, so
		// nothing about access is read, let alone shown.
		data := views.RepoSettingsData{
			Namespace:      ns,
			Name:           name,
			Visibility:     string(effective.Visibility),
			Archived:       effective.Archived(),
			TakeOver:       s.repoSettingsTakeOver(ctx, effective, viewer),
			IconURL:        views.RepoIconURL(ns, name, effective.IconVersion),
			CanDelete:      perms.Delete,
			OrgSettingsURL: s.repoOrgSettingsURL(ctx, viewer, ns),
		}
		data.Rail = []views.SettingsRailItem{dangerRailItem(data.Archived)}
		return data
	}
	rows := make([]views.RepoSettingsCollaborator, 0,
		len(effective.OwnerCollabs)+len(effective.WriteCollabs)+len(effective.ReadCollabs))
	appendGroup := func(ulids []string, role registry.Role) {
		for _, u := range ulids {
			handle, avatar := s.userFor(ctx, u)
			rows = append(rows, views.RepoSettingsCollaborator{Handle: handle, AvatarURL: avatar, Role: string(role)})
		}
	}
	appendGroup(effective.OwnerCollabs, registry.RoleOwner)
	appendGroup(effective.WriteCollabs, registry.RoleWrite)
	appendGroup(effective.ReadCollabs, registry.RoleRead)
	sortCollaborators(rows)

	data := views.RepoSettingsData{
		CanManageAccess: true,
		CanDelete:       perms.Delete,
		Namespace:       ns,
		Name:            name,
		OwnerHandle:     s.handleFor(ctx, effective.OwnerULID),
		Visibility:      string(effective.Visibility),
		Archived:        effective.Archived(),
		DefaultBranch:   effective.BaseBranch(),
		IconURL:         views.RepoIconURL(ns, name, effective.IconVersion),
		Profile:         repoSettingsProfile(effective, q),
		Collaborators:   rows,
		OrgSettingsURL:  s.repoOrgSettingsURL(ctx, viewer, ns),
	}
	repoErr := gsrepo.Validate(ns, name)
	if repoErr == nil {
		if _, err := s.history().ResolveCommit(ctx, effective.RepoID(), "refs/heads/"+effective.BaseBranch()); errors.Is(err, gitserver.ErrUnknownRev) {
			data.EmptyRepo = true
		}
	}

	// An outcome routed to the Landing policy section is not the Access
	// section's to show.
	errCode := q.Get("err")
	if q.Get("section") == policySection || q.Get("section") == blockedSection || q.Get("section") == githubSection || q.Get("section") == vouchSection || q.Get("section") == profileSection {
		errCode = ""
	}
	switch {
	case errCode == "":
	case errCode == "plan_limit":
		// The one plan_limit redirect into this page is the private-collaborator
		// gate in handleRepoCollabAdd, so the reason is known exactly. Built
		// through the SAME builder as the API's 402 upgrade_url detail
		// (httpapi's writePlanRequired) rather than restated here: this line
		// used to be a hand-written "/buy" kept aligned by comment, which is
		// how the two drifted apart in the first place (#224).
		data.PlanLimit = true
		data.ErrorUpgradeURL = plans.UpgradeURL(ns, plans.FeaturePrivateCollaborators)
	case q.Get("collaborator") != "" && markCollaborator(data.Collaborators, q.Get("collaborator"), repoSettingsErrMessage(errCode)):
	default:
		data.AddError = repoSettingsErrMessage(errCode)
	}
	if q.Get("section") != policySection && q.Get("section") != blockedSection && q.Get("section") != githubSection && q.Get("section") != vouchSection && q.Get("section") != profileSection {
		data.Notice = accessNotice(data.Collaborators, q.Get("granted"), q.Get("removed"))
	}
	data.Rail = []views.SettingsRailItem{repoProfileRailItem(data.Profile), accessRailItem(data)}
	if s.fillRepoBlocked(ctx, &data, effective, q); data.Blocks != nil {
		data.Rail = append(data.Rail, blockedRailItem(data.Blocks))
	}
	if s.fillRepoVouch(ctx, &data, effective, q); data.Vouch != nil {
		data.Rail = append(data.Rail, vouchRailItem(data.Vouch))
	}
	var policy *reviewpolicy.File
	if repoErr == nil && !data.EmptyRepo {
		if f, err := s.policyFileAt(ctx, effective, "refs/heads/"+effective.BaseBranch()); err != nil {
			log.WarnContext(ctx, "repo settings landing policy", "repo", effective.QualifiedName(), "err", err)
		} else {
			policy = &f
			data.Policy = repoSettingsPolicy(ns, name, effective.BaseBranch(), f)
			s.fillRepoPolicyForm(ctx, data.Policy, effective, q)
			data.Rail = append(data.Rail, policyRailItem(data.Policy))
		}
	}
	if data.GitHub = s.repoSettingsGitHub(ctx, effective, policy); data.GitHub != nil {
		if q.Get("section") == githubSection && q.Get("mirrored") != "" {
			data.GitHub.Notice = "Mirroring to " + data.GitHub.Repo + ". Branches are pushing to GitHub."
		}
		if perms.ManageAccess {
			data.GitHub.Removal = s.repoSettingsGitHubRemoval(ctx, effective, q)
		}
		data.Rail = append(data.Rail, githubRailItem(data.GitHub))
	} else if data.GitHubMirror = s.repoSettingsGitHubMirror(ctx, effective, viewer, q); data.GitHubMirror != nil {
		if q.Get("section") == githubSection && q.Get("removed") != "" {
			data.GitHubMirror.Notice = "Removed the GitHub mirror. Nothing on GitHub changed."
		}
		data.Rail = append(data.Rail, githubMirrorRailItem(data.GitHubMirror))
	}
	if data.CI = s.repoSettingsCI(ctx, effective, policy); data.CI != nil {
		data.Rail = append(data.Rail, ciRailItem(data.CI))
	}
	if perms.ManageAccess {
		if data.Issues = s.repoSettingsIssues(ctx, effective); data.Issues != nil {
			data.Rail = append(data.Rail, issuesRailItem(data.Issues))
		}
	}
	if perms.Delete {
		data.TakeOver = s.repoSettingsTakeOver(ctx, effective, viewer)
		data.Rail = append(data.Rail, dangerRailItem(data.Archived))
	}
	return data
}

// handleFor is a user's handle, or the ULID itself when the user is gone.
func (s *Server) handleFor(ctx context.Context, ulid string) string {
	handle, _ := s.userFor(ctx, ulid)
	return handle
}

// userFor is handleFor plus the user's GitHub avatar ("" when there is none
// or the user is gone).
func (s *Server) userFor(ctx context.Context, ulid string) (handle, avatarURL string) {
	if u, found := s.opts.Users.ByULID(ctx, ulid); found {
		return u.Handle, u.GitHubAvatarURL
	}
	return ulid, ""
}

// markCollaborator puts msg on handle's row, reporting whether the list has
// one (a refusal about someone no longer listed falls back to the form).
func markCollaborator(rows []views.RepoSettingsCollaborator, handle, msg string) bool {
	for i := range rows {
		if strings.EqualFold(rows[i].Handle, handle) {
			rows[i].Error = msg
			return true
		}
	}
	return false
}

// repoOrgSettingsURL is the owning org's settings page when the viewer can
// open it (org owners and admins, and site admins; the same roles
// orgSettingsAccess admits), "" otherwise.
func (s *Server) repoOrgSettingsURL(ctx context.Context, viewer *users.User, ns string) string {
	if viewer == nil || s.opts.OrgNamespaces == nil {
		return ""
	}
	if _, isOrg := s.opts.OrgNamespaces.ByHandle(ctx, ns); !isOrg {
		return ""
	}
	switch {
	case viewer.IsAdmin, viewer.OrgMemberships[ns] == registry.OrgRoleOwner, viewer.OrgMemberships[ns] == registry.OrgRoleAdmin:
		return orgSettingsPath(ns)
	}
	return ""
}

func repoReviewURL(ns, name, id string) string {
	return "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/reviews/" + url.PathEscape(id)
}

// handleRepoCollabAdd serves POST /{ns}/{name}/settings/collaborators:
// grant a user access by GitStack handle. Refusals mirror the JSON API
// handler: unknown handle, invalid role, the repo's owner, and the
// private-collaborator plan gate.
func (s *Server) handleRepoCollabAdd(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.redirectRepoSettings(w, r, rec, "bad_form")
		return
	}
	handle := strings.ToLower(strings.TrimSpace(r.FormValue("handle")))
	role := registry.Role(strings.TrimSpace(r.FormValue("role")))
	target, found := s.opts.Users.ByHandle(r.Context(), handle)
	if !found {
		s.redirectRepoSettings(w, r, rec, "user_not_found")
		return
	}
	if !registry.ValidRole(role) {
		s.redirectRepoSettings(w, r, rec, "bad_role")
		return
	}
	if target.ULID == rec.OwnerULID {
		s.redirectRepoSettings(w, r, rec, "repo_owner")
		return
	}
	if rec.GrantRole(target.ULID) == role {
		s.redirectRepoSettings(w, r, rec, "no_change")
		return
	}
	// Same SKU gate as the JSON API.
	if s.opts.CollabQuotaExceeded != nil && s.opts.CollabQuotaExceeded(r.Context(), rec, target.ULID) {
		s.redirectRepoSettings(w, r, rec, "plan_limit")
		return
	}
	s.setGrant(w, r, rec, viewer, target, role, "")
}

// handleRepoCollabSetRole serves POST /{ns}/{name}/settings/collaborators/{handle}/role.
// A role change targets an EXISTING collaborator: a handle without access
// bounces rather than being silently granted some.
func (s *Server) handleRepoCollabSetRole(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.redirectRepoSettings(w, r, rec, "bad_form")
		return
	}
	handle := chi.URLParam(r, "handle")
	target, found := s.opts.Users.ByHandle(r.Context(), handle)
	if !found || rec.GrantRole(target.ULID) == "" {
		s.redirectRepoSettingsRow(w, r, rec, handle, "collab_not_found")
		return
	}
	role := registry.Role(strings.TrimSpace(r.FormValue("role")))
	if !registry.ValidRole(role) {
		s.redirectRepoSettingsRow(w, r, rec, handle, "bad_role")
		return
	}
	if rec.GrantRole(target.ULID) == role {
		s.redirectRepoSettingsRow(w, r, rec, target.Handle, "no_change")
		return
	}
	s.setGrant(w, r, rec, viewer, target, role, target.Handle)
}

// setGrant writes target's role, audits it, and redirects onto the notice.
// row names the collaborator a refusal renders on ("" for the add form).
func (s *Server) setGrant(w http.ResponseWriter, r *http.Request, rec *registry.Repo, viewer, target *users.User, role registry.Role, row string) {
	if err := s.opts.Repos.SetGrant(r.Context(), rec.Namespace, rec.Name, target.ULID, role, viewer.ULID); err != nil {
		log.ErrorContext(r.Context(), "ui repo settings set grant", "repo", rec.QualifiedName(), "err", err)
		s.redirectRepoSettingsRow(w, r, rec, row, "internal")
		return
	}
	s.auditRepoSettings(r, viewer, "repo.grant", rec, map[string]any{"user": target.Handle, "role": string(role)})
	s.redirectRepoSettingsQuery(w, r, rec, "granted="+url.QueryEscape(target.Handle))
}

// handleRepoCollabRemove serves POST /{ns}/{name}/settings/collaborators/{handle}/remove.
func (s *Server) handleRepoCollabRemove(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	handle := chi.URLParam(r, "handle")
	target, found := s.opts.Users.ByHandle(r.Context(), handle)
	if !found || rec.GrantRole(target.ULID) == "" {
		s.redirectRepoSettingsRow(w, r, rec, handle, "collab_not_found")
		return
	}
	if _, err := s.opts.Repos.RemoveGrant(r.Context(), rec.Namespace, rec.Name, target.ULID); err != nil {
		log.ErrorContext(r.Context(), "ui repo settings remove grant", "repo", rec.QualifiedName(), "err", err)
		s.redirectRepoSettingsRow(w, r, rec, target.Handle, "internal")
		return
	}
	s.auditRepoSettings(r, viewer, "repo.revoke", rec, map[string]any{"user": target.Handle})
	s.redirectRepoSettingsQuery(w, r, rec, "removed="+url.QueryEscape(target.Handle))
}

// accessNotice is the Access section's confirmation after a change: who
// now holds which role, or who lost access. Handles come from the query,
// so a granted one is only echoed when the list holds it.
func accessNotice(rows []views.RepoSettingsCollaborator, granted, removed string) string {
	for _, c := range rows {
		if granted != "" && strings.EqualFold(c.Handle, granted) {
			return "@" + c.Handle + " now has " + c.Role + " access."
		}
	}
	if handleRe.MatchString(removed) {
		return "@" + removed + " no longer has access."
	}
	return ""
}

// handleRe is the shape of a GitStack handle, for echoing ?removed= safely.
var handleRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

// auditRepoSettings records a successful SSR settings change (a grant, or
// a landing policy proposal) in the admin audit log, same shape as
// auditOrgMembers. Nil-safe: tests and deployments without the audit hook
// skip it.
func (s *Server) auditRepoSettings(r *http.Request, viewer *users.User, action string, rec *registry.Repo, args map[string]any) {
	if s.opts.Audit == nil || viewer == nil {
		return
	}
	s.opts.Audit(r.Context(), viewer.ULID, action, "repo", rec.QualifiedName(), args)
}

// redirectRepoSettings sends the caller back to the repo settings page,
// carrying an error code in the query string when the operation failed.
// htmx posts get an HX-Redirect; plain posts get a 303 (same split as
// redirectOrgSettings).
func (s *Server) redirectRepoSettings(w http.ResponseWriter, r *http.Request, rec *registry.Repo, errCode string) {
	query := ""
	if errCode != "" {
		query = "err=" + url.QueryEscape(errCode)
	}
	s.redirectRepoSettingsQuery(w, r, rec, query)
}

// redirectRepoSettingsRow is redirectRepoSettings for a refusal about one
// collaborator's row; an empty handle is a plain redirectRepoSettings.
func (s *Server) redirectRepoSettingsRow(w http.ResponseWriter, r *http.Request, rec *registry.Repo, handle, errCode string) {
	if handle == "" || errCode == "" {
		s.redirectRepoSettings(w, r, rec, errCode)
		return
	}
	q := url.Values{"err": {errCode}, "collaborator": {handle}}
	s.redirectRepoSettingsQuery(w, r, rec, q.Encode())
}

// redirectRepoSettingsQuery is redirectRepoSettings with a raw query suffix
// (e.g. "proposed=R4").
func (s *Server) redirectRepoSettingsQuery(w http.ResponseWriter, r *http.Request, rec *registry.Repo, query string) {
	s.redirectRepoSettingsTarget(w, r, rec, query, "")
}

// redirectRepoSettingsTarget is redirectRepoSettingsQuery landing on a
// section's #anchor ("" for the top of the page).
func (s *Server) redirectRepoSettingsTarget(w http.ResponseWriter, r *http.Request, rec *registry.Repo, query, anchor string) {
	target := repoSettingsPath(rec.Namespace, rec.Name)
	if query != "" {
		target += "?" + query
	}
	if anchor != "" {
		target += "#" + anchor
	}
	redirectTo(w, r, target)
}

// repoSettingsErrMessage renders the ?err=<code> query param as a banner.
func repoSettingsErrMessage(code string) string {
	switch code {
	case "":
		return ""
	case "user_not_found":
		return "No GitStack user with that handle."
	case "collab_not_found":
		return "That user is not a collaborator on this repository."
	case "bad_role":
		return "Role must be owner, write, or read."
	case "bad_form":
		return "Invalid form submission."
	case "plan_limit":
		return "This private repo is at your plan's member limit (Free 3, Pro 10). Move to Pro for 10, or email dev@alethi.dev about the Enterprise plan for a larger team."
	case "no_change":
		return "That user already has this access."
	case "repo_owner":
		return "That user owns this repository and already has every role."
	case "empty_repo":
		return "Push a first commit before changing the landing policy."
	default:
		return "Something went wrong. Try again."
	}
}

// collabRoleRank orders collaborator rows owner < write < read.
func collabRoleRank(role string) int {
	switch registry.Role(role) {
	case registry.RoleOwner:
		return 0
	case registry.RoleWrite:
		return 1
	default:
		return 2
	}
}

// repoSettingsPolicy is the Landing policy section for the policy files on
// branch.
func repoSettingsPolicy(ns, name, branch string, f reviewpolicy.File) *views.RepoSettingsPolicy {
	p := &views.RepoSettingsPolicy{
		Branch:                    branch,
		MinLGTMs:                  f.Approvals.MinLGTMs,
		RequireRequestedReviewers: f.Approvals.RequireRequestedReviewers,
		OwnersBypass:              f.Approvals.OwnersBypass,
		PathRules:                 len(f.ApprovalRules),
		ChecksEnabled:             f.Checks.Enabled,
		Checks:                    f.Checks.Required,
		ChecksFile:                f.ChecksSource,
		ChecksTomlIgnored:         f.ChecksTomlIgnored,
		RequireFixes:              f.RequireFixes,
	}
	if f.PolicyExists {
		p.PolicyFileURL = repoBlobURL(ns, name, branch, reviewpolicy.PolicyPath)
	}
	if f.ChecksSource != "" {
		p.ChecksFileURL = repoBlobURL(ns, name, branch, f.ChecksSource)
	}
	if f.Script != nil {
		p.ScriptFileURL = repoBlobURL(ns, name, branch, policyscript.Path)
	}
	if f.Invalid != nil {
		p.InvalidFile, p.Invalid = policyInvalid(f.Invalid)
	}
	return p
}

// policyInvalid splits an invalid policy's error into the file at fault
// and why: ".gitstack/policy.star", "line 3:9: got newline, want ')'".
func policyInvalid(err error) (file, why string) {
	msg := err.Error()
	for _, path := range []string{policyscript.Path, checkpolicy.ConfigPath, reviewpolicy.PolicyPath} {
		rest, ok := strings.CutPrefix(msg, path+":")
		if !ok {
			continue
		}
		rest = strings.TrimSpace(rest)
		if rest != "" && rest[0] >= '0' && rest[0] <= '9' {
			rest = "line " + rest
		}
		return path, rest
	}
	return reviewpolicy.PolicyPath, msg
}

// repoSettingsTakeOver is the name rec took over from a renamed repo, while
// its pushes are checked for unrelated history; nil when it took none, or
// the read fails. Where the renamed repo is now is named only to a viewer
// who can read it.
func (s *Server) repoSettingsTakeOver(ctx context.Context, rec *registry.Repo, viewer *users.User) *views.RepoSettingsTakeOver {
	if !rec.TookOverName {
		return nil
	}
	names, err := s.opts.Repos.TakenOver(ctx, rec.ID)
	if err != nil || len(names) == 0 {
		return nil
	}
	n := names[0]
	t := &views.RepoSettingsTakeOver{Name: n.Namespace + "/" + n.Name}
	if moved, ok := s.opts.Repos.ByID(ctx, n.RepoID); ok && authz.CanRead(viewer, moved) {
		t.Now = moved.QualifiedName()
	}
	return t
}
