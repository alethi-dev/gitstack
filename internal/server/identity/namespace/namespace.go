// Package namespace resolves a URL namespace segment to its owner, which may
// be a user or a GitHub org namespace.
package namespace

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Kind values for Owner.Kind.
const (
	KindUser = "user"
	KindOrg  = "org"
)

// Owner is a representation-neutral namespace owner.
type Owner struct {
	Handle         string
	Kind           string // "user" | "org"
	DisplayName    string
	AvatarURL      string
	UserULID       string // set when Kind == "user"
	InstallationID int64  // set when Kind == "org"
}

// UserLookup is the slice of users.Store this package needs. ByULID exists
// for the owner-heal path, which must verify the recorded creator still
// exists before re-seeding them as owner.
type UserLookup interface {
	ByHandle(ctx context.Context, handle string) (*users.User, bool)
	ByULID(ctx context.Context, ulid string) (*users.User, bool)
}

// OrgLookup is the slice of registry.OrgNamespaceStore this package needs.
type OrgLookup interface {
	ByHandle(ctx context.Context, handle string) (*registry.OrgNamespace, bool)
}

// Resolve tries the users store first, then org namespaces.
func Resolve(ctx context.Context, us UserLookup, ons OrgLookup, ns string) (Owner, bool) {
	if u, ok := us.ByHandle(ctx, ns); ok {
		display := u.DisplayName
		if display == "" {
			display = u.Handle
		}
		return Owner{
			Handle: u.Handle, Kind: KindUser, DisplayName: display,
			AvatarURL: u.GitHubAvatarURL, UserULID: u.ULID,
		}, true
	}
	if n, ok := ons.ByHandle(ctx, ns); ok {
		display := n.DisplayName
		if display == "" {
			display = n.Handle
		}
		return Owner{
			Handle: n.Handle, Kind: KindOrg, DisplayName: display,
			AvatarURL: n.AvatarURL, InstallationID: n.InstallationID,
		}, true
	}
	return Owner{}, false
}

// ErrHandleCollision is returned by EnsureOrg when the org login is already a
// user handle. Callers use it to distinguish the caller-visible naming
// conflict from internal store failures.
var ErrHandleCollision = errors.New("handle already belongs to a user")

// ErrNamespaceOccupied is returned by EnsureOrg when the org login matches a
// namespace that still holds repos but belongs to no user and no org — the
// residue of a deleted account (#133). Claiming it would hand every synced
// org member namespace-keyed access to the leftover repos, so EnsureOrg
// fails closed and the operator must delete or move the repos first.
var ErrNamespaceOccupied = errors.New("namespace still holds repos from a deleted account")

// ErrOrgGitHubMismatch is returned by EnsureOrg when an org namespace with
// the login's handle exists but was made for a different GitHub account:
// GitHub logins are reused after a rename or a deletion, so whoever holds
// the login now is not the org GitStack knows. Joining it, or importing
// into it, is refused.
var ErrOrgGitHubMismatch = errors.New("the org namespace belongs to a different github account")

// ErrOrgGitHubUnrecorded is returned by EnsureOrg for an org namespace made
// before GitStack recorded GitHub ids: nothing ties it to a GitHub account
// but its login, so it is not joined by login alone. An admin of the org on
// GitHub links it first (LinkOrgGitHubID).
var ErrOrgGitHubUnrecorded = errors.New("the org namespace has no github id on record")

// MatchOrgGitHubID reports whether org was made for the GitHub account
// githubID: nil when the ids agree, ErrOrgGitHubUnrecorded when org has none
// on record, ErrOrgGitHubMismatch otherwise (including an unknown githubID
// against a recorded one). Two zeros agree: only local mode's stand-in has
// no ids at all.
func MatchOrgGitHubID(org *registry.OrgNamespace, githubID int64) error {
	switch org.GitHubID {
	case githubID:
		return nil
	case 0:
		return ErrOrgGitHubUnrecorded
	default:
		return ErrOrgGitHubMismatch
	}
}

// githubProfileFiller is the org store's one-time fill of a GitHub avatar
// and id (registry.OrgNamespaceSQLiteStore.FillGitHubProfile).
type githubProfileFiller interface {
	FillGitHubProfile(ctx context.Context, handle, avatarURL string, githubID int64) (bool, error)
}

// MayLinkOrgGitHubID reports whether a caller reaching org through the
// GitHub App installation installationID may record the org's first GitHub
// id: a site admin always, anyone else only through the installation the org
// was created with. An installation belongs to one GitHub account and
// survives a rename, so it is what the old org recorded about its account;
// being admin of whoever holds the login now proves nothing on its own.
func MayLinkOrgGitHubID(org *registry.OrgNamespace, installationID int64, siteAdmin bool) bool {
	return siteAdmin || (org.InstallationID != 0 && org.InstallationID == installationID)
}

// LinkOrgGitHubID records githubID on the org namespace handle when it has
// none on record yet, and never changes one that is set. Call it only for a
// caller GitHub confirms is an admin of the org (or a site admin): it is
// what ties a pre-id org to the GitHub account that holds its login now.
// The first link must also come through the installation the org was
// created with, installationID being the one the caller reached it through,
// or from a site admin (MayLinkOrgGitHubID); otherwise nothing is written.
func LinkOrgGitHubID(ctx context.Context, ons registry.OrgNamespaceStore, handle string, githubID, installationID int64, siteAdmin bool) error {
	if githubID == 0 {
		return nil
	}
	org, ok := ons.ByHandle(ctx, strings.ToLower(handle))
	if !ok || org.GitHubID != 0 || !MayLinkOrgGitHubID(org, installationID, siteAdmin) {
		return nil
	}
	f, ok := ons.(githubProfileFiller)
	if !ok {
		return fmt.Errorf("org store %T cannot record a GitHub id", ons)
	}
	_, err := f.FillGitHubProfile(ctx, org.Handle, "", githubID)
	return err
}

// RepoLister is the slice of registry.Store EnsureOrg needs to detect
// leftover repos under a candidate org handle. The error-returning shape is
// the point: registry.Store.List swallows read errors into an empty slice,
// which would make the occupied-namespace guard fail OPEN on a transient
// registry failure — the org would claim the namespace and every synced
// member would gain namespace-keyed access to the leftover repos. EnsureOrg
// propagates the error so callers surface it as a server fault instead.
type RepoLister interface {
	ListByNamespace(ctx context.Context, ns string) ([]registry.Repo, error)
}

// EnsureOrg returns the org namespace for a GitHub org login, creating the
// org_namespaces row on first use and seeding the creating user as the org's
// owner member. It validates the login as a namespace handle and fails with
// ErrHandleCollision if the handle already belongs to a user (the two handle
// spaces must not collide; the org_namespaces row itself is idempotent).
// An existing org is returned only when it was made for the same GitHub
// account (MatchOrgGitHubID): githubID is the org's GitHub id, and the
// login alone never matches.
//
// The user-handle collision check and the Add are not one transaction; the
// handles table makes Add refuse a handle a user took in between, which
// EnsureOrg reports as ErrHandleCollision too. Add and the owner seed are not transactional either; the existing-org path
// re-seeds the recorded creator so an org whose seed write failed (or lost the
// insert race to a concurrent member sync) heals on its next touch.
func EnsureOrg(ctx context.Context, ons registry.OrgNamespaceStore, oms registry.OrgMemberStore, us UserLookup, rps RepoLister, login, avatarURL string, githubID, installationID int64, createdBy string) (*registry.OrgNamespace, error) {
	handle := strings.ToLower(login)
	if err := registry.ValidateNamespace(handle); err != nil {
		return nil, err
	}
	if existing, ok := ons.ByHandle(ctx, handle); ok {
		if err := MatchOrgGitHubID(existing, githubID); err != nil {
			return nil, fmt.Errorf("org %q: %w", handle, err)
		}
		healOwnerlessOrg(ctx, oms, us, existing)
		return existing, nil
	}
	// A new org takes the handle: the names the server keeps are refused.
	if err := registry.ValidateNewHandle(handle); err != nil {
		return nil, err
	}
	if _, ok := us.ByHandle(ctx, handle); ok {
		return nil, fmt.Errorf("handle %q: %w", handle, ErrHandleCollision)
	}
	// A handle that resolves to neither a user nor an org but still has repos
	// in the registry is a deleted account's residue. Refuse to claim it:
	// authz keys org grants purely on the namespace string, so creating the
	// org here would grant its members read+write — and the seeded owner
	// admin — over the dead account's leftover repos (#133). A failed read
	// fails the claim too (fail closed): "could not check" must never pass
	// for "no repos".
	leftover, err := rps.ListByNamespace(ctx, handle)
	if err != nil {
		return nil, fmt.Errorf("scan namespace %q for leftover repos: %w", handle, err)
	}
	if len(leftover) > 0 {
		return nil, fmt.Errorf("handle %q: %w", handle, ErrNamespaceOccupied)
	}
	n := registry.OrgNamespace{
		Handle: handle, GitHubOwner: login, GitHubID: githubID,
		InstallationID: installationID, DisplayName: login, AvatarURL: avatarURL,
		CreatedByULID: createdBy, CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if err := ons.Add(ctx, n); err != nil {
		// Two members importing from a brand-new org concurrently can both pass
		// the ByHandle miss above and race to Add; the loser gets a primary-key
		// constraint error even though the org now exists. Re-check: if the row
		// is there, treat this exactly like the existing-org path instead of
		// surfacing the lost race as an internal error.
		if existing, ok := ons.ByHandle(ctx, handle); ok {
			if err := MatchOrgGitHubID(existing, githubID); err != nil {
				return nil, fmt.Errorf("org %q: %w", handle, err)
			}
			healOwnerlessOrg(ctx, oms, us, existing)
			return existing, nil
		}
		// A user took the handle after the check above: the handles table
		// refused the org, as it does however the two writes interleave.
		if errors.Is(err, registry.ErrHandleTaken) {
			return nil, fmt.Errorf("handle %q: %w", handle, ErrHandleCollision)
		}
		return nil, err
	}
	if err := oms.SeedOwner(ctx, handle, createdBy, n.CreatedAt); err != nil {
		return nil, fmt.Errorf("seed org owner: %w", err)
	}
	return &n, nil
}

// healOwnerlessOrg re-seeds the recorded creator as owner, but ONLY when the
// org currently has no owner at all — the state a failed seed write or a lost
// insert race leaves behind. An org whose owners deliberately demoted or
// removed the creator still has an owner, so healing never undoes guarded
// role management. Best-effort: resolving the org must not fail because the
// owner row could not be written right now.
//
// The zero-owner check uses CountOwners, which surfaces read errors, and fails
// closed: seeding an owner is a privilege escalation, so on any uncertainty
// (read failed) we skip the heal rather than risk re-promoting a deliberately
// demoted creator off a bad read.
//
// The heal also verifies the recorded creator still exists in the users store:
// deleting a user removes their membership rows (including a last-owner row,
// deliberately — see the admin user-delete handler), and re-seeding a deleted
// ULID would recreate exactly the orphaned, unmanageable row that cleanup
// removed. An org whose creator is gone stays ownerless until an owner is
// assigned through management.
func healOwnerlessOrg(ctx context.Context, oms registry.OrgMemberStore, us UserLookup, org *registry.OrgNamespace) {
	if org.CreatedByULID == "" {
		return
	}
	owners, err := oms.CountOwners(ctx, org.Handle)
	if err != nil {
		log.Error("ensure org: heal owner count", "org", org.Handle, "err", err)
		return
	}
	if owners > 0 {
		return
	}
	if _, ok := us.ByULID(ctx, org.CreatedByULID); !ok {
		return
	}
	if err := oms.SeedOwner(ctx, org.Handle, org.CreatedByULID, org.CreatedAt); err != nil {
		log.Error("ensure org: heal owner seed", "org", org.Handle, "err", err)
	}
}

// SyncOrgMemberships upserts a member-role row for every org namespace whose
// GitHub App installation appears in installationIDs. Pass only installations
// whose org GitHub confirmed the user is an admin of
// (githubapp.ConfirmedOrgAdminInstallations): a member here writes to every
// org repo, which a plain member of the GitHub org may not do there, and
// merely seeing an org's installation does not make someone a member, since
// GitHub also shows it to outside collaborators on the org's repos. Additive
// only: an existing membership keeps its role (Upsert is insert-or-ignore)
// and sync never removes anyone. A row it inserts is GitHub's (source
// github), which RemoveGitHubOrgMember takes away again when GitHub says the
// person left the org or stopped being an admin of it. Nor does sync
// overrule GitStack's own removals: a user an owner or admin removed is
// skipped until they are explicitly added back.
//
// atSeatLimit reports whether an org is at its plan's member cap. Sync never
// takes an org past it: a new member for an org at the cap is skipped and
// logged, and joins once an owner frees a seat or upgrades and the next sync
// runs. A nil atSeatLimit means no cap (plans not enforced). The check and
// the insert are not atomic, so concurrent syncs into the last free seat can
// overshoot it by the number racing, the same as the explicit add path.
//
// Call it from the paths that refresh a user's GitHubInstallations list
// (login discovery, install callback, import), not per-request.
func SyncOrgMemberships(ctx context.Context, ons registry.OrgNamespaceStore, oms registry.OrgMemberStore, userULID string, installationIDs []int64, atSeatLimit func(orgHandle string) bool) error {
	if userULID == "" {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	idx := indexByInstallation(ons.All(ctx))
	seen := make(map[int64]bool, len(installationIDs))
	var firstErr error
	for _, id := range installationIDs {
		if id == 0 || seen[id] {
			continue
		}
		seen[id] = true
		for _, org := range idx[id] {
			if err := syncOrgMember(ctx, oms, org.Handle, userULID, now, atSeatLimit); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// SyncOrgMember is SyncOrgMemberships for one org the caller already knows
// the user is an admin of on GitHub: the same additive, removal-respecting,
// cap-respecting insert.
func SyncOrgMember(ctx context.Context, oms registry.OrgMemberStore, orgHandle, userULID string, atSeatLimit func(orgHandle string) bool) error {
	if userULID == "" || orgHandle == "" {
		return nil
	}
	return syncOrgMember(ctx, oms, orgHandle, userULID, time.Now().UTC().Format(time.RFC3339), atSeatLimit)
}

func syncOrgMember(ctx context.Context, oms registry.OrgMemberStore, orgHandle, userULID, now string, atSeatLimit func(orgHandle string) bool) error {
	if _, member := oms.Get(ctx, orgHandle, userULID); member {
		return nil
	}
	if atSeatLimit != nil && atSeatLimit(orgHandle) {
		log.Warn("org membership sync: org is at its member cap, not adding", "org", orgHandle, "user", userULID)
		return nil
	}
	return oms.Upsert(ctx, registry.OrgMember{
		OrgHandle: orgHandle, UserULID: userULID,
		Role: registry.OrgRoleMember, CreatedAt: now,
	})
}

// indexByInstallation groups org namespaces by their GitHub App installation
// ID so membership sync can match a user's installations without re-scanning
// the org list. Orgs with no installation on record are excluded.
func indexByInstallation(orgs []registry.OrgNamespace) map[int64][]registry.OrgNamespace {
	idx := make(map[int64][]registry.OrgNamespace, len(orgs))
	for _, org := range orgs {
		if org.InstallationID == 0 {
			continue
		}
		idx[org.InstallationID] = append(idx[org.InstallationID], org)
	}
	return idx
}
