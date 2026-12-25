package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// githubImportCacheTTL is how long the import page reuses GitHub's answers
// (installations, memberships, repository lists) across its steps. Short,
// and the page's Refresh skips it: the answers only decide what to offer,
// and every import re-checks them against GitHub.
const githubImportCacheTTL = 2 * time.Minute

// githubImportCache holds GitHub's recent answers for the import page, so
// moving between its steps does not repeat every GitHub call. The zero value
// is ready to use.
type githubImportCache struct {
	mu    sync.Mutex
	users map[string]githubImportUserEntry
	repos map[githubImportReposKey]githubImportReposEntry
}

// githubImportReposKey is one user's view of one installation's
// repositories.
type githubImportReposKey struct {
	user         string
	installation int64
}

// githubImportUserEntry is what GitHub said about one user: the
// installations their own token lists, the orgs it reports them a member of,
// and each org's membership answer (keyed by lowercased login).
type githubImportUserEntry struct {
	at      time.Time
	insts   []githubapp.UserInstallation
	orgs    []githubapp.UserOrg
	members map[string]githubImportMembership
}

// githubImportMembership is GitHub's answer for one org: the membership
// when err is nil.
type githubImportMembership struct {
	m   githubapp.OrgMembership
	err error
}

type githubImportReposEntry struct {
	at    time.Time
	repos []githubapp.InstallationRepo
	err   error
}

func (c *githubImportCache) user(ulid string, now time.Time) (githubImportUserEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.users[ulid]
	if !ok || now.Sub(e.at) > githubImportCacheTTL {
		return githubImportUserEntry{}, false
	}
	return e, true
}

func (c *githubImportCache) putUser(ulid string, e githubImportUserEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.users == nil {
		c.users = map[string]githubImportUserEntry{}
	}
	c.users[ulid] = e
}

func (c *githubImportCache) installationRepos(key githubImportReposKey, now time.Time) (githubImportReposEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.repos[key]
	if !ok || now.Sub(e.at) > githubImportCacheTTL {
		return githubImportReposEntry{}, false
	}
	return e, true
}

func (c *githubImportCache) putInstallationRepos(key githubImportReposKey, e githubImportReposEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.repos == nil {
		c.repos = map[githubImportReposKey]githubImportReposEntry{}
	}
	c.repos[key] = e
}

// GitHubImportListing returns every GitHub account req.Caller can see
// through the GitStack app, with the state that decides whether its
// repositories can be imported, and for the ready ones the repositories plus
// what the import page's preflight needs: reported size, whether each is
// already imported, whether its name is free in the destination namespace,
// and the destination's plan limits and usage.
//
// The states mirror the gates ImportGitHubRepo applies, so the page offers
// what an import would accept: a personal repository imports into the
// caller's namespace; an org's imports into the org's namespace and need
// GitHub to confirm the caller is a member (asked once per org, never per
// repository), plus, for an org already on GitStack, a GitStack membership
// or a free seat to join with; an org not on GitStack yet needs a login that
// can become a namespace. Every import still re-checks all of it.
//
// A user whose GitHub sign-in can't be used gets Reconnect and no accounts.
func (s *Server) GitHubImportListing(ctx context.Context, req uiserver.GitHubImportListingRequest) (uiserver.GitHubImportListing, error) {
	if s.ghAppProvider == nil {
		return uiserver.GitHubImportListing{}, githubapp.ErrDisabled
	}
	if req.Caller == nil {
		return uiserver.GitHubImportListing{}, users.ErrNotFound
	}
	caller, ok := s.users.ByULID(ctx, req.Caller.ULID)
	if !ok {
		return uiserver.GitHubImportListing{}, users.ErrNotFound
	}
	gh, err := s.githubImportUserView(ctx, caller, req.Refresh)
	switch {
	case githubNeedsReconnect(err):
		return uiserver.GitHubImportListing{Reconnect: true}, nil
	case err != nil:
		return uiserver.GitHubImportListing{}, err
	}
	all := s.repos.List(ctx)
	linked := githubLinkedRepos(all)
	b := githubImportBuilder{s: s, ctx: ctx, caller: caller, gh: gh, all: all, linked: linked, plans: map[string]uiserver.GitHubImportPlan{}}
	seen := map[string]bool{}
	var accounts []uiserver.GitHubImportAccount
	for _, in := range gh.insts {
		if in.ID == 0 {
			continue
		}
		repos, lerr := s.githubImportInstallationRepos(ctx, caller, in.ID, req.Refresh)
		if lerr != nil {
			if githubNeedsReconnect(lerr) {
				return uiserver.GitHubImportListing{Reconnect: true}, nil
			}
			log.WarnContext(ctx, "github import: list installation repositories", "installation", in.ID, "err", lerr)
			key := strings.ToLower(in.Account)
			if !seen[key] {
				seen[key] = true
				accounts = append(accounts, uiserver.GitHubImportAccount{
					Login: in.Account, Org: in.AccountType == githubapp.AccountTypeOrganization,
					State: uiserver.ImportAccountUnavailable, InstallationID: in.ID, AvatarURL: in.AvatarURL,
					AllRepos: in.RepositorySelection == githubapp.RepositorySelectionAll, ConfigureURL: githubInstallationSettingsURL(in),
				})
			}
			continue
		}
		// One account per repository owner. On GitHub an installation's
		// repositories all belong to its account; local mode's single
		// installation reaches every owner under its root, and grouping by
		// owner keeps the sandbox showing one account per owner too.
		byOwner := map[string][]githubapp.InstallationRepo{}
		var owners []string
		if len(repos) == 0 {
			owners = append(owners, in.Account)
		}
		for _, r := range repos {
			key := strings.ToLower(r.Owner)
			if _, ok := byOwner[key]; !ok {
				owners = append(owners, r.Owner)
			}
			byOwner[key] = append(byOwner[key], r)
		}
		for _, owner := range owners {
			key := strings.ToLower(owner)
			if seen[key] {
				continue
			}
			seen[key] = true
			acct, rerr := b.account(ctx, in, owner, byOwner[key])
			if rerr != nil {
				if githubNeedsReconnect(rerr) {
					return uiserver.GitHubImportListing{Reconnect: true}, nil
				}
				return uiserver.GitHubImportListing{}, rerr
			}
			accounts = append(accounts, acct)
		}
	}
	// Orgs GitHub says the user belongs to that no installation covers: the
	// app is not installed there yet.
	for _, org := range gh.orgs {
		key := strings.ToLower(org.Login)
		if seen[key] {
			continue
		}
		seen[key] = true
		accounts = append(accounts, uiserver.GitHubImportAccount{
			Login: org.Login, AvatarURL: org.AvatarURL, GitHubID: org.ID, Org: true, State: uiserver.ImportAccountAppNotInstalled,
			ActionURL: githubImportInstallURL(),
		})
	}
	sortGitHubImportAccounts(accounts)
	return uiserver.GitHubImportListing{Accounts: accounts}, nil
}

// githubNeedsReconnect reports whether err means the user's GitHub
// sign-in can't be used: missing, expired or revoked, or a stored token
// that no longer decrypts.
func githubNeedsReconnect(err error) bool {
	return errors.Is(err, githubapp.ErrUserAuthorizationRequired) || errors.Is(err, errGitHubTokenUnreadable)
}

// githubImportUserView is GitHub's answer about caller (installations, org
// hints, memberships so far), from the cache unless refresh. A fresh read
// also replaces the caller's stored installations with GitHub's current
// list, the same as the install and authorization callbacks do, so an
// import can resolve through an installation the user made on GitHub
// directly.
func (s *Server) githubImportUserView(ctx context.Context, caller *users.User, refresh bool) (githubImportUserEntry, error) {
	now := time.Now()
	if !refresh {
		if e, ok := s.ghImportCache.user(caller.ULID, now); ok {
			return e, nil
		}
	}
	token, err := s.githubUserToken(ctx, caller)
	if err != nil {
		return githubImportUserEntry{}, err
	}
	insts, err := s.ghAppProvider.ListUserInstallations(ctx, token)
	if err != nil {
		return githubImportUserEntry{}, err
	}
	s.setUserInstallations(ctx, caller.ULID, insts)
	orgs, err := s.ghAppProvider.ListUserOrgs(ctx, token)
	if err != nil {
		if githubNeedsReconnect(err) {
			return githubImportUserEntry{}, err
		}
		// Only a hint for orgs without the app; GitHub may not show it to
		// this app at all.
		log.InfoContext(ctx, "github import: list user orgs", "user", caller.ULID, "err", err)
		orgs = nil
	}
	e := githubImportUserEntry{at: now, insts: insts, orgs: orgs, members: map[string]githubImportMembership{}}
	s.ghImportCache.putUser(caller.ULID, e)
	return e, nil
}

// githubImportInstallationRepos lists the repositories of an installation
// that caller can see, read with caller's own token, from the cache unless
// refresh. The cache is per user: two users of one installation can see
// different repositories in it.
func (s *Server) githubImportInstallationRepos(ctx context.Context, caller *users.User, installationID int64, refresh bool) ([]githubapp.InstallationRepo, error) {
	now := time.Now()
	key := githubImportReposKey{user: caller.ULID, installation: installationID}
	if !refresh {
		if e, ok := s.ghImportCache.installationRepos(key, now); ok {
			return e.repos, e.err
		}
	}
	token, err := s.githubUserToken(ctx, caller)
	if err != nil {
		return nil, err
	}
	repos, err := s.ghAppProvider.ListInstallationRepos(ctx, token, installationID)
	if ctx.Err() == nil && !githubNeedsReconnect(err) {
		s.ghImportCache.putInstallationRepos(key, githubImportReposEntry{at: now, repos: repos, err: err})
	}
	return repos, err
}

// githubImportOrgMembership asks GitHub once per org whether caller is an
// active member, and in what role, remembering the answer in the cached
// user view.
func (s *Server) githubImportOrgMembership(ctx context.Context, caller *users.User, gh githubImportUserEntry, org string) (githubapp.OrgMembership, error) {
	key := strings.ToLower(org)
	s.ghImportCache.mu.Lock()
	ans, ok := gh.members[key]
	s.ghImportCache.mu.Unlock()
	if ok {
		return ans.m, ans.err
	}
	token, err := s.githubUserToken(ctx, caller)
	if err != nil {
		return githubapp.OrgMembership{}, err
	}
	m, err := s.ghAppProvider.ConfirmOrgMembership(ctx, token, org)
	if githubNeedsReconnect(err) || ctx.Err() != nil {
		return m, err
	}
	s.ghImportCache.mu.Lock()
	gh.members[key] = githubImportMembership{m: m, err: err}
	s.ghImportCache.mu.Unlock()
	return m, err
}

// githubImportBuilder assembles one listing's accounts.
type githubImportBuilder struct {
	s      *Server
	ctx    context.Context
	caller *users.User
	gh     githubImportUserEntry
	all    []registry.Repo
	linked map[string]string
	plans  map[string]uiserver.GitHubImportPlan
	// trials caches, per namespace, whether its trial of private repos
	// ended, so a private row can say so (trialEndedLooking).
	trials map[string]bool
}

// trialEnded reports whether ns's trial of private repos ended, read once
// per namespace per listing without starting a clock.
func (b *githubImportBuilder) trialEnded(ns string) bool {
	if ended, ok := b.trials[ns]; ok {
		return ended
	}
	if b.trials == nil {
		b.trials = map[string]bool{}
	}
	ended := b.s.trialEndedLooking(b.ctx, ns, b.caller).Trial()
	b.trials[ns] = ended
	return ended
}

// account is the listing row for owner's repositories under installation in.
func (b *githubImportBuilder) account(ctx context.Context, in githubapp.UserInstallation, owner string, repos []githubapp.InstallationRepo) (uiserver.GitHubImportAccount, error) {
	acct := uiserver.GitHubImportAccount{
		Login: owner, InstallationID: in.ID,
		AllRepos:     in.RepositorySelection == githubapp.RepositorySelectionAll,
		ConfigureURL: githubInstallationSettingsURL(in),
	}
	acct.AvatarURL, acct.GitHubID = ownerProfile(in, owner, repos)
	switch {
	case githubOwnerMatchesCaller(owner, acct.GitHubID, b.caller):
		acct.State = uiserver.ImportAccountReady
		acct.Namespace = b.caller.Handle
	case strings.EqualFold(owner, in.Account) && in.AccountType != "" && in.AccountType != githubapp.AccountTypeOrganization:
		// Another person's account: GitHub lists its installation because
		// the caller collaborates on one of its repositories. An import
		// from it would be refused (it is not the caller's, and not an org).
		acct.State = uiserver.ImportAccountOtherUser
		return acct, nil
	default:
		acct.Org = true
		if err := b.orgState(ctx, &acct); err != nil {
			return acct, err
		}
	}
	if acct.State != uiserver.ImportAccountReady && acct.State != uiserver.ImportAccountNoSeat {
		return acct, nil
	}
	acct.Plan = b.plan(ctx, acct.Namespace, acct.NewOrg)
	if acct.State != uiserver.ImportAccountReady {
		return acct, nil
	}
	acct.Repos = b.repos(acct.Namespace, acct.Plan, repos)
	return acct, nil
}

// ownerProfile is owner's GitHub avatar and id: the installation
// account's, or, when the repositories belong to another owner (local
// mode's single installation), the ones GitHub gave with them.
func ownerProfile(in githubapp.UserInstallation, owner string, repos []githubapp.InstallationRepo) (string, int64) {
	if strings.EqualFold(owner, in.Account) && in.AvatarURL != "" {
		return in.AvatarURL, in.AccountID
	}
	for _, r := range repos {
		if r.OwnerAvatarURL != "" || r.OwnerID != 0 {
			return r.OwnerAvatarURL, r.OwnerID
		}
	}
	return "", 0
}

// orgProfileFiller is the org store's one-time fill of a GitHub avatar and
// id (registry.OrgNamespacePostgresStore.FillGitHubProfile).
type orgProfileFiller interface {
	FillGitHubProfile(ctx context.Context, handle, avatarURL string, githubID int64) (bool, error)
}

// The fill is found by a type assertion, so a signature change in the store
// must fail the build rather than skip the fill.
var _ orgProfileFiller = (*registry.OrgNamespacePostgresStore)(nil)

// orgState decides an org account's state the way importOrgNamespace gates
// an org import: GitHub must confirm the membership; an org on GitStack
// needs the caller as a member, or an admin of the GitHub org with a free
// seat to join with (and no removal on record); a new org needs the caller to be an admin of it on GitHub and
// a login that can become a namespace.
func (b *githubImportBuilder) orgState(ctx context.Context, acct *uiserver.GitHubImportAccount) error {
	s := b.s
	if s.orgNamespaces == nil || s.orgMembers == nil {
		acct.State = uiserver.ImportAccountUnavailable
		return nil
	}
	var membership githubapp.OrgMembership
	if !b.caller.IsAdmin {
		var err error
		membership, err = s.githubImportOrgMembership(b.ctx, b.caller, b.gh, acct.Login)
		var sso *githubapp.OrgSSORequiredError
		switch {
		case err == nil:
		case githubNeedsReconnect(err):
			return err
		case errors.Is(err, githubapp.ErrNotOrgMember):
			acct.State = uiserver.ImportAccountOutsideCollaborator
			return nil
		case errors.As(err, &sso):
			acct.State = uiserver.ImportAccountSSORequired
			acct.ActionURL = sso.URL
			if acct.ActionURL == "" {
				acct.ActionURL = "https://github.com/orgs/" + url.PathEscape(acct.Login) + "/sso"
			}
			return nil
		default:
			if b.ctx.Err() != nil {
				return b.ctx.Err()
			}
			log.WarnContext(b.ctx, "github import: org membership check", "org", acct.Login, "err", err)
			acct.State = uiserver.ImportAccountUnverified
			return nil
		}
	}
	handle := strings.ToLower(acct.Login)
	if org, ok := s.orgNamespaces.ByHandle(ctx, handle); ok {
		acct.Namespace = org.Handle
		// An org created before GitStack recorded GitHub's avatar and id
		// gets them now, once: only empty values are filled. The id ties
		// the org to the GitHub account holding its login now, so only an
		// admin of that account fills it, through the installation the org
		// was created with (namespace.MayLinkOrgGitHubID).
		mayLink := b.caller.IsAdmin || membership.Admin()
		fillID := acct.GitHubID
		if !mayLink || !namespace.MayLinkOrgGitHubID(org, acct.InstallationID, b.caller.IsAdmin) {
			fillID = 0
		}
		if (org.AvatarURL == "" && acct.AvatarURL != "") || (org.GitHubID == 0 && fillID != 0) {
			if f, ok := s.orgNamespaces.(orgProfileFiller); ok {
				filled, err := f.FillGitHubProfile(ctx, org.Handle, acct.AvatarURL, fillID)
				if err != nil {
					log.WarnContext(b.ctx, "github import: fill org avatar", "org", org.Handle, "err", err)
				}
				if filled && org.GitHubID == 0 {
					org.GitHubID = fillID
				}
			}
		}
		// The org is matched by GitHub id, as an import matches it.
		if acct.GitHubID != 0 || org.GitHubID != 0 {
			switch err := namespace.MatchOrgGitHubID(org, acct.GitHubID); {
			case errors.Is(err, namespace.ErrOrgGitHubMismatch):
				acct.State = uiserver.ImportAccountNameUnavailable
				acct.Detail = "other_github"
				return nil
			case errors.Is(err, namespace.ErrOrgGitHubUnrecorded):
				acct.State = uiserver.ImportAccountNameUnavailable
				acct.Detail = "unlinked"
				return nil
			}
		}
		if m, member := s.orgMembers.Get(ctx, org.Handle, b.caller.ULID); member {
			acct.Role = m.Role
			acct.State = uiserver.ImportAccountReady
			return nil
		}
		if b.caller.IsAdmin {
			acct.State = uiserver.ImportAccountReady
			return nil
		}
		removed, err := s.orgMembers.RemovalOnRecord(ctx, org.Handle, b.caller.ULID)
		if err != nil {
			return fmt.Errorf("org member removal for %s: %w", org.Handle, err)
		}
		switch {
		case removed, !membership.Admin():
			// Only an admin of the GitHub org joins on import; an org
			// owner adds a plain member (importOrgNamespace).
			acct.State = uiserver.ImportAccountNotMemberHere
		case s.seatQuotaExceeded(b.ctx, org.Handle):
			acct.State = uiserver.ImportAccountNoSeat
		default:
			// An admin of the GitHub org joins on import (SyncOrgMember).
			acct.State = uiserver.ImportAccountReady
		}
		return nil
	}
	acct.Namespace = handle
	if !b.caller.IsAdmin && !membership.Admin() {
		acct.State = uiserver.ImportAccountNeedsOrgAdmin
		return nil
	}
	switch reason, err := s.githubImportOrgNameUnavailable(b.ctx, handle); {
	case err != nil:
		return err
	case reason != "":
		acct.State = uiserver.ImportAccountNameUnavailable
		acct.Detail = reason
	default:
		acct.State = uiserver.ImportAccountReady
		acct.NewOrg = true
	}
	return nil
}

// githubImportOrgNameUnavailable reports why handle can't become a new org
// namespace, the same refusals namespace.EnsureOrg makes: "reserved" (a
// route name or otherwise invalid), "taken" (a user's handle), "occupied"
// (a deleted account's repositories still hold it). "" means available.
func (s *Server) githubImportOrgNameUnavailable(ctx context.Context, handle string) (string, error) {
	if err := registry.ValidateNewHandle(handle); err != nil {
		return "reserved", nil
	}
	if _, taken := s.users.ByHandle(ctx, handle); taken {
		return "taken", nil
	}
	leftover, err := s.repos.ListByNamespace(ctx, handle)
	if err != nil {
		return "", fmt.Errorf("scan namespace %q: %w", handle, err)
	}
	if len(leftover) > 0 {
		return "occupied", nil
	}
	return "", nil
}

// plan is ns's plan limits and usage, read once per namespace per listing.
// The limits are the ones ImportGitHubRepo enforces: the repo count cap,
// the storage pool (waived for a site admin, as importOverNamespacePool
// does) and the effective per-repository cap.
func (b *githubImportBuilder) plan(ctx context.Context, ns string, newOrg bool) uiserver.GitHubImportPlan {
	if p, ok := b.plans[ns]; ok {
		return p
	}
	s := b.s
	repoCap := s.effectiveImportCap(b.ctx, ns, b.caller.IsAdmin)
	p := uiserver.GitHubImportPlan{
		Tier:          string(s.namespaceTier(b.ctx, ns)),
		Enforced:      s.planEnforced(),
		Repos:         countNamespaceRepos(b.all, ns),
		RepoCapBytes:  repoCap.bytes,
		RepoCapIsPlan: repoCap.plan,
	}
	if p.Tier == "" {
		p.Tier = string(plans.TierFree)
	}
	if !newOrg {
		if used, err := s.storageCounter().NamespaceBytes(b.ctx, ns); err == nil {
			p.UsedBytes = used
		}
		if s.orgMembers != nil {
			if n, err := s.orgMembers.CountByOrg(ctx, ns); err == nil {
				p.Members = n
			}
		}
	}
	if p.Enforced {
		ent := s.entitlementsForNamespace(b.ctx, ns)
		p.MaxRepos = unlimitedAsZero(int64(ent.MaxRepos))
		p.MaxMembers = unlimitedAsZero(int64(ent.MaxMembers))
		if !b.caller.IsAdmin {
			p.PoolBytes = int64(unlimitedAsZero(ent.MaxStorageBytes))
		}
	}
	b.plans[ns] = p
	return p
}

func unlimitedAsZero(n int64) int {
	if n <= 0 {
		return 0
	}
	return int(n)
}

// repos turns an account's repositories into import rows for ns, each
// blocked when ImportGitHubRepo would refuse it on its own: already
// imported, one GitHub says the caller is not an admin of (a site admin
// excepted, as the import excepts them), a name GitStack can't use or that
// ns already holds, a reported size over the effective per-repository cap,
// or a private repo in a namespace whose trial of private repos ended. The
// list itself is GitHub's answer to the caller's own token, so it holds
// only repositories they can see. Plan count and pool fit depend on the
// selection, so the page works those out.
func (b *githubImportBuilder) repos(ns string, plan uiserver.GitHubImportPlan, in []githubapp.InstallationRepo) []uiserver.GitHubImportRepo {
	out := make([]uiserver.GitHubImportRepo, 0, len(in))
	for _, r := range in {
		row := uiserver.GitHubImportRepo{
			Owner: r.Owner, Name: r.Name, RepoID: r.RepoID,
			Private:  r.Visibility != registry.VisibilityPublic,
			Archived: r.Archived, Fork: r.Fork, DefaultBranch: r.DefaultBranch,
			SizeBytes: r.SizeKB * 1024, PushedAt: r.PushedAt,
		}
		switch {
		case b.linkedAs(r) != "":
			row.Blocked = uiserver.ImportRepoImported
			row.ImportedAs = b.linkedAs(r)
		case !r.Permissions.Admin && !b.caller.IsAdmin:
			row.Blocked = uiserver.ImportRepoNotAdmin
		case !registry.ValidName(r.Name):
			row.Blocked = uiserver.ImportRepoNameInvalid
		case b.nameTaken(ns, r.Name):
			row.Blocked = uiserver.ImportRepoNameTaken
		case repoOverReportedSize(r.SizeKB, plan.RepoCapBytes):
			row.Blocked = uiserver.ImportRepoTooLarge
		case row.Private && b.trialEnded(ns):
			row.Blocked = uiserver.ImportRepoTrialEnded
		}
		out = append(out, row)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].PushedAt.Equal(out[j].PushedAt) {
			return out[i].PushedAt.After(out[j].PushedAt)
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (b *githubImportBuilder) nameTaken(ns, name string) bool {
	for i := range b.all {
		if b.all[i].Namespace == ns && strings.EqualFold(b.all[i].Name, name) {
			return true
		}
	}
	return false
}

// linkedAs is the GitStack ns/name already linked to r, or "".
func (b *githubImportBuilder) linkedAs(r githubapp.InstallationRepo) string {
	if r.RepoID != 0 {
		if q, ok := b.linked[fmt.Sprintf("id:%d", r.RepoID)]; ok {
			return q
		}
	}
	return b.linked["name:"+strings.ToLower(r.Owner+"/"+r.Name)]
}

// githubLinkedRepos indexes the GitStack repos linked to a GitHub repo, by
// GitHub repo id and by owner/name, to their ns/name.
func githubLinkedRepos(all []registry.Repo) map[string]string {
	out := map[string]string{}
	for i := range all {
		link := all[i].GitHubLink
		if link.Owner == "" || link.Repo == "" {
			continue
		}
		q := all[i].Namespace + "/" + all[i].Name
		if link.RepoID != 0 {
			out[fmt.Sprintf("id:%d", link.RepoID)] = q
		}
		out["name:"+strings.ToLower(link.Owner+"/"+link.Repo)] = q
	}
	return out
}

// sortGitHubImportAccounts puts the caller's own account first, then the
// ready orgs, then the rest, each by login.
func sortGitHubImportAccounts(accounts []uiserver.GitHubImportAccount) {
	rank := func(a uiserver.GitHubImportAccount) int {
		switch {
		case !a.Org && a.State == uiserver.ImportAccountReady:
			return 0
		case a.State == uiserver.ImportAccountReady:
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(accounts, func(i, j int) bool {
		if ri, rj := rank(accounts[i]), rank(accounts[j]); ri != rj {
			return ri < rj
		}
		return strings.ToLower(accounts[i].Login) < strings.ToLower(accounts[j].Login)
	})
}

// githubInstallationSettingsURL is the installation's settings page on
// GitHub, where its owner picks the repositories it can reach.
func githubInstallationSettingsURL(in githubapp.UserInstallation) string {
	if in.AccountType == githubapp.AccountTypeOrganization {
		return fmt.Sprintf("https://github.com/organizations/%s/settings/installations/%d", url.PathEscape(in.Account), in.ID)
	}
	return fmt.Sprintf("https://github.com/settings/installations/%d", in.ID)
}

// githubImportInstallURL starts an app install that returns to the import
// page.
func githubImportInstallURL() string {
	return "/github/install/start?next=" + url.QueryEscape("/-/import/github")
}
