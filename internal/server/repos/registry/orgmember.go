package registry

import (
	"context"
	"errors"
)

// Org member roles. Membership is owned by GitStack: rows are seeded and
// synced from GitHub installations, but roles only change through explicit
// management (SetRoleGuarded), never through sync, and sync never re-adds a
// member an owner or admin removed. GitHub removes only the rows its sync
// added (RemoveGitHubSourced).
const (
	OrgRoleOwner  = "owner"
	OrgRoleAdmin  = "admin"
	OrgRoleMember = "member"
)

// OrgRoleOwnsRepos reports whether role makes its holder an owner of the
// org's repos: the owner and admin roles do, member does not. authz's
// admin on an org repo and the landing policy's repo owners
// (review/policy.IsRepoOwner) both read it.
func OrgRoleOwnsRepos(role string) bool {
	return role == OrgRoleOwner || role == OrgRoleAdmin
}

// Org member sources: who put a membership row there. GitHub may remove
// only its own rows (RemoveGitHubSourced): the ones the GitHub sync added
// and no owner or admin has changed since.
const (
	OrgMemberSourceGitHub = "github"
	OrgMemberSourceManual = "manual"
)

// ErrOrgMemberNotFound is returned by the org-member management ops (in
// identity/namespace) when no membership row matches — a role change is a
// privilege operation and must not silently no-op.
var ErrOrgMemberNotFound = errors.New("org member not found")

// OrgMember is one user's membership in an org namespace.
type OrgMember struct {
	OrgHandle string
	UserULID  string
	Role      string
	CreatedAt string
	// Source is OrgMemberSourceGitHub for a row the GitHub sync added and
	// OrgMemberSourceManual for any other. The sync's Upsert writes github;
	// SeedOwner, Insert and SetRoleGuarded write manual.
	Source string
}

// OrgMemberStore is the read+write surface for org membership.
type OrgMemberStore interface {
	// Upsert is the automatic sync's write: it inserts m if absent and
	// leaves an existing row (including its role) untouched, so additive
	// sync can never demote a member. It inserts nothing for a user whose
	// removal by an owner or admin is on record (see RemoveGuarded). The row
	// it inserts has source github, whatever m.Source says.
	Upsert(ctx context.Context, m OrgMember) error
	// SeedOwner records userULID as the org's owner, promoting an existing
	// membership row if one beat it in. Only the org-creation/heal path may
	// call it.
	SeedOwner(ctx context.Context, orgHandle, userULID, createdAt string) error
	// Insert adds m and reports whether a row was created; false means the
	// membership already existed (its role untouched), so explicit adds can
	// refuse instead of silently keeping the old role. It is the explicit
	// add, so a created row also clears any removal on record.
	Insert(ctx context.Context, m OrgMember) (bool, error)
	// SetRoleGuarded and RemoveGuarded are the management-path writes: the
	// guards are folded into the SQL statement so guard and write are atomic
	// under concurrency. Touching a row whose current role is owner requires
	// both actorIsOwner and another owner remaining, no matter what any
	// advisory pre-read observed. false means nothing changed - either no
	// such member, or the guard blocked the write.
	//
	// RemoveGuarded also records the removal, so automatic sync never
	// re-adds the user until an explicit Insert. Remove is the unguarded
	// cleanup delete (a deleted user) and records nothing. Both hand the
	// org repos the person is the recorded owner of (Repo.OwnerULID) to the
	// org's longest-standing owner in the same transaction.
	SetRoleGuarded(ctx context.Context, orgHandle, userULID, role string, actorIsOwner bool) (bool, error)
	RemoveGuarded(ctx context.Context, orgHandle, userULID string, actorIsOwner bool) (bool, error)
	Remove(ctx context.Context, orgHandle, userULID string) error
	// RemoveGitHubSourced is GitHub's removal, for a person GitHub says left
	// the org or is no longer an admin of it. It deletes the row only while
	// its source is github and its role is not owner, and reports whether it
	// did; anything else is left alone. It records no removal, so a later
	// sync adds the person back once GitHub confirms them an admin again,
	// and hands their org repos on as RemoveGuarded does.
	RemoveGitHubSourced(ctx context.Context, orgHandle, userULID string) (bool, error)
	// GitHubSourced lists the rows RemoveGitHubSourced may remove, userULID's
	// alone or, for "", everyone's, ordered by user then org. A failed read
	// is an error, never an empty list.
	GitHubSourced(ctx context.Context, userULID string) ([]OrgMember, error)
	Get(ctx context.Context, orgHandle, userULID string) (*OrgMember, bool)
	// RemovalOnRecord reports whether an owner or admin removed userULID
	// from the org (RemoveGuarded) and no explicit add has cleared it since,
	// so automatic sync will not add them back.
	RemovalOnRecord(ctx context.Context, orgHandle, userULID string) (bool, error)
	ListByOrg(ctx context.Context, orgHandle string) []OrgMember
	// ListByOrgChecked is ListByOrg with a failed read reported as an
	// error, never as an empty list, for a caller that must fail closed
	// when it cannot see every member (the approval policy's count of a
	// repo's owners).
	ListByOrgChecked(ctx context.Context, orgHandle string) ([]OrgMember, error)
	OrgHandlesFor(ctx context.Context, userULID string) []string
	// MembershipsFor returns userULID's org roles keyed by org handle. It is
	// the auth-load read that populates users.User.OrgMemberships, so it must
	// stay one indexed query (idx_org_members_user) per call.
	MembershipsFor(ctx context.Context, userULID string) map[string]string
	// CountByOrg reports orgHandle's member count. Like CountOwners, it
	// surfaces store errors rather than collapsing a read failure into 0:
	// callers that treat the count as billing-authoritative (seat sync)
	// must be able to tell "genuinely empty org" apart from "the read
	// failed".
	CountByOrg(ctx context.Context, orgHandle string) (int, error)
	// CountOwners reports how many owner-role members the org has. Unlike the
	// other reads it surfaces store errors: the owner-heal path decides a
	// privilege write from this count and must be able to tell "zero owners"
	// apart from "the read failed".
	CountOwners(ctx context.Context, orgHandle string) (int, error)
}
