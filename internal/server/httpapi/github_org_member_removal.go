package httpapi

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// GitHub takes away the org memberships it gave. The GitHub sync adds an
// admin of a GitHub org to the org here (syncConfirmedOrgMemberships,
// importOrgNamespace), and a member here writes to every org repo, so that
// membership must end when the person leaves the GitHub org or stops being
// an admin of it. Only rows the sync added and no owner or admin has
// touched since are removed (namespace.RemoveGitHubOrgMember); a member
// GitStack's own people added or kept stays whatever GitHub says.
//
// Three things notice: the organization webhook (applyGitHubOrgMemberEvent),
// a re-check at sign-in, install and import, and this sweep as the backstop
// for a missed delivery or a role change GitHub sends no event for. The
// re-checks and the sweep judge by one answer, the GitHub org's own roster
// read through the installation the org was made with (githubOrgRoster),
// never by a user's token: only a definite, id-verified answer removes
// anyone, and anything else keeps the member.

// githubOrgMemberSweepInterval is how often the sweep reads the roster of
// every org with a member GitHub added: five paginated member-list reads
// (admins and public members twice each) per org, on that org
// installation's own budget.
const githubOrgMemberSweepInterval = time.Hour

// githubOrgMemberSweepFirst is the wait before a process's first sweep:
// deploys come more often than the interval, and the server should be
// settled before it spends GitHub calls.
const githubOrgMemberSweepFirst = 10 * time.Minute

// githubOrgSyncActor is the audit actor of a removal GitHub caused; the
// admin audit log reads it as "The GitHub org sync".
const githubOrgSyncActor = "github-org-sync"

// Why GitHub removed someone, as the audit row and the log name it.
const (
	githubRemovalNotMember = "not_member"
	githubRemovalNotAdmin  = "not_admin"
)

// githubOrgRoster reads org's GitHub roster through the installation org
// was made with, and reports whether it is one removals may trust. It is
// not (ok false, logged) when org has no GitHub id or installation on
// record; when the app no longer has the installation, it is suspended, or
// it is on another GitHub account than org's; when the roster cannot be
// read in full; or when it lists no admin, which every GitHub org has. The
// installation names the org's current login, so a renamed org is followed
// (and the new login recorded) and a login another org took over is never
// asked about.
func (s *Server) githubOrgRoster(ctx context.Context, org *registry.OrgNamespace) (githubapp.OrgRoster, bool) {
	provider := s.ghAppProvider
	if provider == nil {
		return githubapp.OrgRoster{}, false
	}
	unknown := func(why string, args ...any) (githubapp.OrgRoster, bool) {
		log.WarnContext(ctx, "github org roster: "+why+", keeping every member",
			append([]any{"org", org.Handle, "installation", org.InstallationID}, args...)...)
		return githubapp.OrgRoster{}, false
	}
	if org.GitHubID == 0 || org.InstallationID == 0 {
		return unknown("no GitHub id or installation on record")
	}
	inst, err := provider.OrgInstallation(ctx, org.InstallationID)
	switch {
	case err != nil:
		return unknown("installation lookup failed", "err", err)
	case inst.Suspended:
		return unknown("installation is suspended")
	case inst.AccountID != org.GitHubID:
		return unknown("installation is on another GitHub account", "account", inst.AccountID, "github_id", org.GitHubID)
	}
	if inst.Login != "" && inst.Login != org.GitHubOwner {
		if err := s.orgNamespaces.SetGitHubOwner(ctx, org.Handle, inst.Login, org.GitHubID); err != nil {
			log.ErrorContext(ctx, "github org roster: record renamed login", "org", org.Handle, "login", inst.Login, "err", err)
		}
	}
	roster, err := provider.OrgRoster(ctx, org.InstallationID, inst.Login)
	if err != nil {
		return unknown("roster read failed", "login", inst.Login, "err", err)
	}
	if len(roster.Admins) == 0 {
		return unknown("roster lists no admin", "login", inst.Login)
	}
	return roster, true
}

// githubRosterRemovalReason judges the person holding GitHub account
// githubUserID against r, a roster githubOrgRoster trusts, and returns why
// to remove their GitHub-added membership, or "" to keep it. An admin
// stays. Someone on the member list but not the admin list is not an
// admin. Someone on neither is not a member, but only when the roster
// shows it can see concealed members: GitHub hides private memberships from
// a reader that cannot see them, and membership is private by default, so
// absence from a list of public members alone proves nothing. A GitStack
// user with no GitHub account on record is kept.
func githubRosterRemovalReason(r githubapp.OrgRoster, githubUserID int64) string {
	switch {
	case githubUserID == 0 || r.Admins[githubUserID]:
		return ""
	case r.Members[githubUserID]:
		return githubRemovalNotAdmin
	case rosterSeesConcealed(r):
		return githubRemovalNotMember
	}
	return ""
}

// rosterSeesConcealed reports whether r's member list holds someone its
// public list lacks: proof the reader sees concealed members.
func rosterSeesConcealed(r githubapp.OrgRoster) bool {
	for id := range r.Members {
		if !r.Public[id] {
			return true
		}
	}
	return false
}

// removeGitHubOrgMember removes userULID's GitHub-added membership of
// orgHandle for reason, found by via (sweep, sign_in, import, webhook). A
// removal is logged and audited; nothing to remove does neither, so a
// repeat is silent. A failed write is returned for the caller to retry or
// log.
func (s *Server) removeGitHubOrgMember(ctx context.Context, orgHandle, userULID, reason, via string) error {
	removed, err := namespace.RemoveGitHubOrgMember(ctx, s.orgMembers, orgHandle, userULID)
	if err != nil || !removed {
		return err
	}
	handle := userULID
	if u, ok := s.users.ByULID(ctx, userULID); ok {
		handle = u.Handle
	}
	log.InfoContext(ctx, "github org membership: removed a member GitHub no longer confirms as an org admin",
		"org", orgHandle, "user", userULID, "handle", handle, "reason", reason, "via", via)
	s.RecordAuditAs(ctx, githubOrgSyncActor, "org.member.github_remove", "org", orgHandle, map[string]any{
		"handle": handle, "reason": reason, "via": via,
	})
	return nil
}

// recheckGitHubOrgMembers judges each of rows (userULID's GitHub-added
// memberships) against its org's roster and removes the ones the roster
// definitely no longer confirms. An org whose roster is unknown keeps the
// row. Every failed write is logged, and the first is returned.
func (s *Server) recheckGitHubOrgMembers(ctx context.Context, userULID string, rows []registry.OrgMember, via string) error {
	if s.ghAppProvider == nil || len(rows) == 0 {
		return nil
	}
	u, ok := s.users.ByULID(ctx, userULID)
	if !ok {
		return nil
	}
	var first error
	for _, row := range rows {
		if ctx.Err() != nil {
			return first
		}
		org, ok := s.orgNamespaces.ByHandle(ctx, row.OrgHandle)
		if !ok {
			continue
		}
		roster, ok := s.githubOrgRoster(ctx, org)
		if !ok {
			continue
		}
		reason := githubRosterRemovalReason(roster, u.GitHubID)
		if reason == "" {
			continue
		}
		if err := s.removeGitHubOrgMember(ctx, org.Handle, userULID, reason, via); err != nil {
			log.ErrorContext(ctx, "github org membership re-check: remove", "org", org.Handle, "user", userULID, "err", err)
			if first == nil {
				first = err
			}
		}
	}
	return first
}

// recheckUserGitHubOrgMembers is recheckGitHubOrgMembers over every
// GitHub-added membership userULID has, for sign-in and install discovery,
// but for the orgs made with skipInstallations: the ones the same call
// just confirmed them an admin of, which a roster GitHub has not caught up
// on yet must not take away again.
func (s *Server) recheckUserGitHubOrgMembers(ctx context.Context, userULID, via string, skipInstallations []int64) {
	if s.orgMembers == nil || s.orgNamespaces == nil || userULID == "" {
		return
	}
	rows, err := s.orgMembers.GitHubSourced(ctx, userULID)
	if err != nil {
		log.WarnContext(ctx, "github org membership re-check: list memberships", "user", userULID, "err", err)
		return
	}
	var check []registry.OrgMember
	for _, row := range rows {
		if org, ok := s.orgNamespaces.ByHandle(ctx, row.OrgHandle); ok && slices.Contains(skipInstallations, org.InstallationID) {
			continue
		}
		check = append(check, row)
	}
	_ = s.recheckGitHubOrgMembers(ctx, userULID, check, via)
}

// StartGitHubOrgMemberSweep runs the GitHub org membership sweep until ctx
// is done. No-op without the org stores. Called once by the serve graft
// node.
func (s *Server) StartGitHubOrgMemberSweep(ctx context.Context) {
	if s.orgMembers == nil || s.orgNamespaces == nil || s.users == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name:     "github-org-member-sweep",
		Scope:    jobs.Cluster,
		Interval: githubOrgMemberSweepInterval,
		First:    githubOrgMemberSweepFirst,
		Run:      s.githubOrgMemberSweepOnce,
	})
}

// githubOrgMemberSweepOnce re-checks every GitHub-added membership against
// its org's roster, read once per org through the org's installation
// (githubOrgRoster). It never uses or refreshes a user's GitHub token. An
// org whose roster is unknown keeps all its members.
func (s *Server) githubOrgMemberSweepOnce(ctx context.Context) {
	if s.ghAppProvider == nil {
		return
	}
	rows, err := s.orgMembers.GitHubSourced(ctx, "")
	if err != nil {
		log.WarnContext(ctx, "github org member sweep: list memberships", "err", err)
		return
	}
	var orgs []string
	byOrg := map[string][]registry.OrgMember{}
	for _, row := range rows {
		if _, seen := byOrg[row.OrgHandle]; !seen {
			orgs = append(orgs, row.OrgHandle)
		}
		byOrg[row.OrgHandle] = append(byOrg[row.OrgHandle], row)
	}
	for _, handle := range orgs {
		if ctx.Err() != nil {
			return
		}
		org, ok := s.orgNamespaces.ByHandle(ctx, handle)
		if !ok {
			continue
		}
		roster, ok := s.githubOrgRoster(ctx, org)
		if !ok {
			continue
		}
		for _, row := range byOrg[handle] {
			u, ok := s.users.ByULID(ctx, row.UserULID)
			if !ok {
				continue
			}
			reason := githubRosterRemovalReason(roster, u.GitHubID)
			if reason == "" {
				continue
			}
			if err := s.removeGitHubOrgMember(ctx, org.Handle, row.UserULID, reason, "sweep"); err != nil {
				log.ErrorContext(ctx, "github org member sweep: remove", "org", org.Handle, "user", row.UserULID, "err", err)
			}
		}
	}
}

// applyGitHubOrgMemberEvent is the organization webhook's hook. GitHub
// signed the delivery, so its answer needs no re-check: member_removed
// means the person left the org, and removes the membership GitHub added
// for the GitStack user holding that GitHub account in the GitStack org
// made for that GitHub org. member_added removes nothing, whatever the
// role: a GitHub-added row means the person was an admin, so a plain-member
// join can only reach it through a late or replayed delivery. Demotions are
// left to the sweep, sign-in and import. member_added as an admin adds no
// one here either: joining stays with the paths that ask GitHub with the
// person's own token. A failed read or write is returned so the delivery is
// retried.
func (s *Server) applyGitHubOrgMemberEvent(ctx context.Context, ev githubinbound.OrgMemberEvent) error {
	if s.orgMembers == nil || s.orgNamespaces == nil || s.users == nil {
		return nil
	}
	if ev.Action != "member_removed" {
		return nil
	}
	u, ok, err := s.users.ByGitHubID(ctx, ev.UserID)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	for _, org := range s.orgNamespaces.All(ctx) {
		if !githubOrgMatchesEvent(org, ev) {
			continue
		}
		if err := s.removeGitHubOrgMember(ctx, org.Handle, u.ULID, githubRemovalNotMember, "webhook"); err != nil {
			return err
		}
	}
	return nil
}

// githubOrgMatchesEvent reports whether org is the GitStack org made for the
// GitHub org ev is about: by GitHub's id when org has one on record, and
// otherwise (an org from before ids were recorded) by its login through the
// installation it was made with.
func githubOrgMatchesEvent(org registry.OrgNamespace, ev githubinbound.OrgMemberEvent) bool {
	if org.GitHubID != 0 {
		return ev.OrgID != 0 && org.GitHubID == ev.OrgID
	}
	return ev.OrgLogin != "" && strings.EqualFold(org.GitHubOwner, ev.OrgLogin) &&
		org.InstallationID != 0 && org.InstallationID == ev.InstallationID
}
