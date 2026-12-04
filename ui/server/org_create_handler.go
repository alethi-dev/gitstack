package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// handleOrgCreate serves POST /-/orgs/create: create a GitStack org namespace
// linked to a GitHub org the signed-in viewer has the GitStack App installed
// on, without importing a repo first (the create-then-link entry point).
//
// The chosen org's login is resolved AUTHORITATIVELY from the viewer's own
// installations, never trusted from the form: the form carries only an
// installation id, and the handler maps it to the login GitHub reports for
// that installation. A viewer can therefore only ever create an org they
// actually hold, and cannot spoof a login onto an installation id.
func (s *Server) handleOrgCreate(w http.ResponseWriter, r *http.Request) {
	viewer, _, authed := s.currentUser(r)
	if !authed {
		http.Redirect(w, r, "/login?next="+url.QueryEscape("/"), http.StatusFound)
		return
	}
	if !s.githubAppOn() || s.opts.GitHubAppProvider == nil {
		s.writeOrgCreateCard(w, r, views.ReposPageOrgCreate{Error: "Organization creation is not configured on this server."})
		return
	}
	if err := r.ParseForm(); err != nil {
		s.writeOrgCreateCard(w, r, views.ReposPageOrgCreate{Error: "Invalid form submission."})
		return
	}
	installationID, perr := strconv.ParseInt(strings.TrimSpace(r.FormValue("installation_id")), 10, 64)
	if perr != nil || installationID <= 0 {
		c := s.viewerInstalledOrgs(r.Context(), viewer)
		s.writeOrgCreateCard(w, r, s.orgCreateForm(viewer, c, 0, "Choose a GitHub organization."))
		return
	}

	c := s.viewerInstalledOrgs(r.Context(), viewer)
	if c.needsAuth {
		s.writeOrgCreateCard(w, r, s.orgCreateForm(viewer, orgCandidates{needsAuth: true}, installationID,
			"Authorize GitHub so GitStack can list your organizations."))
		return
	}
	// Resolve the login from the viewer's OWN installations: presence here
	// names the org, re-proves the viewer holds the installation, and means
	// GitHub confirmed they are an admin of the org.
	var chosen views.ReposPageOrgOption
	for _, o := range c.orgs {
		if o.InstallationID == installationID {
			chosen = o
			break
		}
	}
	login := chosen.Login
	if login == "" {
		s.writeOrgCreateCard(w, r, s.orgCreateForm(viewer, c, installationID,
			"You can create a GitStack organization only for a GitHub organization you are an admin of, with the GitStack App installed."))
		return
	}

	// The viewer is an admin of the org on GitHub, so an org from before
	// GitStack recorded ids is linked to this GitHub account here when
	// chosen is the installation the org was created with.
	if err := namespace.LinkOrgGitHubID(r.Context(), s.opts.OrgNamespaces, login, chosen.GitHubID, installationID, viewer.IsAdmin); err != nil {
		log.WarnContext(r.Context(), "ui org create: link org github id", "org", login, "err", err)
	}
	org, cerr := namespace.CreateOrg(r.Context(), s.opts.OrgNamespaces, s.opts.OrgMembers, s.opts.Users, s.opts.Repos, viewer, login, chosen.AvatarURL, chosen.GitHubID, installationID)
	if cerr != nil {
		s.writeOrgCreateCard(w, r, s.orgCreateForm(viewer, c, installationID, orgCreateErrMessage(cerr)))
		return
	}

	target := "/" + url.PathEscape(org.Handle)
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// handleOrgCreateForm serves GET /-/orgs/new: the loaded "Create organization"
// card body -- the picker populated with the viewer's installed GitHub orgs,
// or install/authorize guidance. The home page renders the card LAZY (a
// collapsed placeholder) and fetches this only when the viewer opens it, so the
// GitHub round-trip that listing their orgs requires never runs on a plain home
// render.
func (s *Server) handleOrgCreateForm(w http.ResponseWriter, r *http.Request) {
	viewer, _, authed := s.currentUser(r)
	if !authed {
		http.Redirect(w, r, "/login?next="+url.QueryEscape("/"), http.StatusFound)
		return
	}
	if !s.githubAppOn() || s.opts.GitHubAppProvider == nil {
		s.writeOrgCreateCard(w, r, views.ReposPageOrgCreate{Error: "Organization creation is not configured on this server."})
		return
	}
	s.writeOrgCreateCard(w, r, s.orgCreateForm(viewer, s.viewerInstalledOrgs(r.Context(), viewer), 0, ""))
}

func orgCreateFormAction() string {
	return "/-/orgs/new"
}

// orgCreateErrMessage maps a CreateOrg error to a friendly banner. Each
// EnsureOrg guard surfaces as a distinct, actionable message; anything else is
// an internal fault the viewer cannot fix.
func orgCreateErrMessage(err error) string {
	switch {
	case errors.Is(err, namespace.ErrNotInstalled):
		return "You do not have the GitStack App installed on that organization."
	case errors.Is(err, namespace.ErrHandleCollision):
		return "That name already belongs to a GitStack user."
	case errors.Is(err, namespace.ErrOrgGitHubMismatch), errors.Is(err, namespace.ErrOrgGitHubUnrecorded):
		return "The GitStack organization with that name belongs to a different GitHub account. Ask the server operator if the GitHub organization was renamed."
	case errors.Is(err, namespace.ErrNamespaceOccupied):
		return "This organization name matches a GitStack namespace that still holds repositories from a deleted account. Ask the server operator to delete or move them first."
	case errors.Is(err, registry.ErrReservedNamespace), errors.Is(err, registry.ErrInvalidNS):
		return "That organization name is not available on GitStack."
	default:
		return "Could not create the organization."
	}
}

// orgCreateForm assembles the card view-model for an error re-render, keeping
// the viewer's org list and selection so the picker stays usable. Orgs the
// viewer is only a plain member of are named in a notice, so an empty or
// short picker says why.
func (s *Server) orgCreateForm(viewer *users.User, c orgCandidates, selected int64, errMsg string) views.ReposPageOrgCreate {
	form := views.ReposPageOrgCreate{
		Action:   orgCreateAction(),
		Orgs:     c.orgs,
		Selected: selected,
		Error:    errMsg,
	}
	if len(c.memberOnly) > 0 {
		form.Notice = "You're a member of " + strings.Join(c.memberOnly, ", ") +
			" on GitHub, not an admin. An admin of the organization creates it on GitStack and adds you."
	}
	next := "/"
	if viewer != nil && viewer.Handle != "" {
		next = "/" + url.PathEscape(viewer.Handle)
	}
	if c.needsAuth {
		form.AuthURL = "/github/app/user/start?next=" + url.QueryEscape(next)
		form.Connect = viewer.GitHubUnconnected()
	}
	if len(c.orgs) == 0 {
		form.InstallURL = "/github/install/start?next=" + url.QueryEscape(next)
	}
	return form
}

func (s *Server) writeOrgCreateCard(w http.ResponseWriter, r *http.Request, form views.ReposPageOrgCreate) {
	if form.Action == "" {
		form.Action = orgCreateAction()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = views.OrgCreatePicker(form).Render(r.Context(), w)
}

func orgCreateAction() string {
	return "/-/orgs/create"
}

// orgCandidates is what the create-organization card offers: the orgs the
// viewer may create (orgs), the ones GitHub confirms only a plain membership
// of (memberOnly, by login), and whether GitHub needs the viewer to
// authorize first (needsAuth).
type orgCandidates struct {
	orgs       []views.ReposPageOrgOption
	memberOnly []string
	needsAuth  bool
}

// viewerInstalledOrgs lists the GitHub orgs the viewer can turn into a GitStack
// org: the accounts behind the GitHub App installations the viewer holds
// (viewer.GitHubInstallations), minus the viewer's own personal account and
// any org GitHub does not confirm the viewer is an admin of. Creating the
// org makes the viewer its owner here, so a plain member of the org on
// GitHub may not; those orgs come back in memberOnly instead.
//
// It maps the stored installation ids to their org accounts (login, avatar,
// GitHub id) through ListUserInstallations, the seam the import path uses,
// and keeps only installations the viewer holds, so the picker offers
// exactly the set the create gate accepts.
//
// needsAuth reports that the viewer's GitHub authorization is missing/expired,
// so the panel can prompt to authorize rather than showing an empty picker.
// Best-effort otherwise: a lookup failure yields no candidates (the panel then
// shows the install guidance).
func (s *Server) viewerInstalledOrgs(ctx context.Context, viewer *users.User) (c orgCandidates) {
	if viewer == nil || !s.githubAppOn() || s.opts.GitHubAppProvider == nil {
		return c
	}
	// No GitHub account at all: connect one first.
	if viewer.GitHubUnconnected() {
		return orgCandidates{needsAuth: true}
	}
	if len(viewer.GitHubInstallations) == 0 {
		return c
	}
	token := "local"
	if s.githubAppMode() != "local" {
		t, err := s.githubAppUserAccessToken(ctx, viewer)
		if err != nil {
			if errors.Is(err, githubapp.ErrUserAuthorizationRequired) || errors.Is(err, githubapp.ErrDisabled) {
				return orgCandidates{needsAuth: true}
			}
			log.WarnContext(ctx, "ui org create user token", "err", err)
			return c
		}
		token = t
	}
	installs, err := s.opts.GitHubAppProvider.ListUserInstallations(ctx, token)
	if err != nil {
		if errors.Is(err, githubapp.ErrUserAuthorizationRequired) {
			return orgCandidates{needsAuth: true}
		}
		log.WarnContext(ctx, "ui org create list installations", "err", err)
		return c
	}
	viewerLogin := viewer.GitHubLogin
	held := make(map[int64]bool, len(viewer.GitHubInstallations))
	for _, id := range viewer.GitHubInstallations {
		held[id] = true
	}
	seen := make(map[int64]bool)
	for _, inst := range installs {
		if inst.ID == 0 || !held[inst.ID] || seen[inst.ID] {
			continue
		}
		// The viewer's personal account is not an org: skip it so the picker
		// only offers real organizations (the same user-vs-org distinction the
		// GitHub import draws between the caller's login and an org).
		if strings.EqualFold(inst.Account, viewerLogin) {
			continue
		}
		// Creating the org makes the viewer its owner, so GitHub must confirm
		// they are an admin of it: an outside collaborator on one of the
		// org's repos sees its installation too, and a plain member could
		// otherwise take the org over here.
		seen[inst.ID] = true
		m, err := s.opts.GitHubAppProvider.ConfirmOrgMembership(ctx, token, inst.Account)
		if err != nil {
			if errors.Is(err, githubapp.ErrUserAuthorizationRequired) {
				return orgCandidates{needsAuth: true}
			}
			if !errors.Is(err, githubapp.ErrNotOrgMember) {
				log.WarnContext(ctx, "ui org create membership check", "org", inst.Account, "err", err)
			}
			continue
		}
		if !m.Admin() {
			c.memberOnly = append(c.memberOnly, inst.Account)
			continue
		}
		c.orgs = append(c.orgs, views.ReposPageOrgOption{Login: inst.Account, InstallationID: inst.ID, AvatarURL: inst.AvatarURL, GitHubID: inst.AccountID})
	}
	sort.Slice(c.orgs, func(i, j int) bool { return c.orgs[i].Login < c.orgs[j].Login })
	sort.Strings(c.memberOnly)
	return c
}
