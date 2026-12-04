package namespace

import (
	"context"
	"errors"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Errors returned by the org member management operations. Both management
// surfaces (the org settings page and the gsadmin admin endpoints) route
// through these functions, so the guard rails hold no matter which door a
// change comes in through.
var (
	// ErrLastOwner blocks removing or demoting an org's final owner: an org
	// must never be left ownerless, because nobody could manage it afterwards.
	ErrLastOwner = errors.New("an org must keep at least one owner")
	// ErrOwnerRoleRequired gates owner-role changes: only owners (or site
	// admins acting as owner) grant, revoke, or remove the owner role. Org
	// admins manage members and admins but never owners.
	ErrOwnerRoleRequired = errors.New("only an org owner may manage owner roles")
	// ErrNotOrgManager rejects actors who hold neither the owner nor the
	// admin role. Handlers gate on this before calling, but the check repeats
	// here so a future caller cannot skip it.
	ErrNotOrgManager = errors.New("org owner or admin role required")
	// ErrInvalidOrgRole rejects roles outside owner/admin/member.
	ErrInvalidOrgRole = errors.New("invalid org role")
	// ErrAlreadyOrgMember rejects adding a user who already has a membership
	// row — Upsert would silently keep the existing role, which would read as
	// a successful add with the wrong result.
	ErrAlreadyOrgMember = errors.New("user is already an org member")
	// ErrConcurrentModification reports a write that lost a race: the guarded
	// statement changed nothing, yet the row exists as a non-owner — so it was
	// deleted and reinserted (e.g. a racing sync) between the write and the
	// re-read. The op neither succeeded nor hit a guard; the caller should
	// retry.
	ErrConcurrentModification = errors.New("org membership changed concurrently, retry")
)

// ValidOrgRole reports whether role is a known org member role.
func ValidOrgRole(role string) bool {
	switch role {
	case registry.OrgRoleOwner, registry.OrgRoleAdmin, registry.OrgRoleMember:
		return true
	}
	return false
}

// actorMayManage reports whether actorRole may perform management ops at all.
func actorMayManage(actorRole string) bool {
	return actorRole == registry.OrgRoleOwner || actorRole == registry.OrgRoleAdmin
}

// AddOrgMember adds userULID to orgHandle with the given role. actorRole is
// the caller's effective role in the org — site admins act as owner. Adding
// with the owner role requires an owner actor; the caller is responsible for
// verifying the user exists before resolving their ULID. An explicit add
// lifts an earlier RemoveOrgMember, so sync may maintain the row again.
func AddOrgMember(ctx context.Context, oms registry.OrgMemberStore, actorRole, orgHandle, userULID, role string) error {
	if !actorMayManage(actorRole) {
		return ErrNotOrgManager
	}
	if !ValidOrgRole(role) {
		return ErrInvalidOrgRole
	}
	if role == registry.OrgRoleOwner && actorRole != registry.OrgRoleOwner {
		return ErrOwnerRoleRequired
	}
	// Insert reports whether a row was created, so a membership that appears
	// concurrently (e.g. a racing installation sync) is refused rather than
	// silently keeping its existing role.
	inserted, err := oms.Insert(ctx, registry.OrgMember{
		OrgHandle: orgHandle, UserULID: userULID, Role: role,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	if !inserted {
		return ErrAlreadyOrgMember
	}
	return nil
}

// SetOrgMemberRole changes an existing member's role. Changing a role to or
// from owner requires an owner actor, and demoting the final owner is
// blocked (ErrLastOwner). Setting the current role again is a no-op success.
// Returns registry.ErrOrgMemberNotFound when no membership row exists.
func SetOrgMemberRole(ctx context.Context, oms registry.OrgMemberStore, actorRole, orgHandle, userULID, role string) error {
	if !actorMayManage(actorRole) {
		return ErrNotOrgManager
	}
	if !ValidOrgRole(role) {
		return ErrInvalidOrgRole
	}
	actorIsOwner := actorRole == registry.OrgRoleOwner
	// The pre-read checks are fast-path/UX only: they produce the right error
	// for the common case but can be invalidated by a concurrent write. The
	// authoritative authorization lives in the guarded statement below.
	current, ok := oms.Get(ctx, orgHandle, userULID)
	if !ok {
		return registry.ErrOrgMemberNotFound
	}
	if current.Role == role {
		return nil
	}
	if (current.Role == registry.OrgRoleOwner || role == registry.OrgRoleOwner) && !actorIsOwner {
		return ErrOwnerRoleRequired
	}
	// The write is guarded in-statement: an owner row only changes for an
	// owner actor and while another owner remains, so a concurrent promotion
	// of the target cannot let an admin demote an owner, and two concurrent
	// demotions cannot leave the org ownerless. Zero rows changed after the
	// Get above means a guard fired (or the row vanished mid-flight; re-read
	// to tell the cases apart).
	changed, err := oms.SetRoleGuarded(ctx, orgHandle, userULID, role, actorIsOwner)
	if err != nil {
		return err
	}
	if !changed {
		return zeroRowsErr(ctx, oms, orgHandle, userULID, actorIsOwner)
	}
	return nil
}

// zeroRowsErr disambiguates a guarded write that changed nothing. Row absent:
// the member vanished. Row present as owner: a guard blocked the write —
// last-owner for an owner actor, actor-not-owner otherwise. Row present as
// non-owner: the write could not have been guard-blocked, so the row was
// deleted and reinserted mid-flight — a retryable race, not a guard error.
func zeroRowsErr(ctx context.Context, oms registry.OrgMemberStore, orgHandle, userULID string, actorIsOwner bool) error {
	current, ok := oms.Get(ctx, orgHandle, userULID)
	if !ok {
		return registry.ErrOrgMemberNotFound
	}
	if current.Role == registry.OrgRoleOwner {
		if actorIsOwner {
			return ErrLastOwner
		}
		return ErrOwnerRoleRequired
	}
	return ErrConcurrentModification
}

// RemoveOrgMember removes a membership row. Removing an owner requires an
// owner actor, and removing the final owner is blocked (ErrLastOwner).
// Returns registry.ErrOrgMemberNotFound when no membership row exists.
//
// The removal sticks: the store records it, and automatic installation sync
// never re-adds the user, even though they can still see the org's GitHub
// App installation. Only an explicit AddOrgMember lets them back in.
func RemoveOrgMember(ctx context.Context, oms registry.OrgMemberStore, actorRole, orgHandle, userULID string) error {
	if !actorMayManage(actorRole) {
		return ErrNotOrgManager
	}
	actorIsOwner := actorRole == registry.OrgRoleOwner
	// Fast-path/UX pre-read, same as SetOrgMemberRole: the guarded statement
	// below is the authoritative check.
	current, ok := oms.Get(ctx, orgHandle, userULID)
	if !ok {
		return registry.ErrOrgMemberNotFound
	}
	if current.Role == registry.OrgRoleOwner && !actorIsOwner {
		return ErrOwnerRoleRequired
	}
	// Guarded like SetOrgMemberRole: an owner row is only deleted by an owner
	// actor and while another owner remains, even under concurrent role
	// changes or removals.
	removed, err := oms.RemoveGuarded(ctx, orgHandle, userULID, actorIsOwner)
	if err != nil {
		return err
	}
	if !removed {
		return zeroRowsErr(ctx, oms, orgHandle, userULID, actorIsOwner)
	}
	return nil
}

// LeaveOrg removes userULID's own membership. Any member may leave; the
// org's final owner may not (ErrLastOwner). Like RemoveOrgMember, the
// removal sticks against automatic sync, and the person's org repos are
// handed to the org's longest-standing owner.
func LeaveOrg(ctx context.Context, oms registry.OrgMemberStore, orgHandle, userULID string) error {
	current, ok := oms.Get(ctx, orgHandle, userULID)
	if !ok {
		return registry.ErrOrgMemberNotFound
	}
	// The person acts with their own role: an owner's row deletes only
	// while another owner remains, and anyone else's row always deletes.
	actorIsOwner := current.Role == registry.OrgRoleOwner
	removed, err := oms.RemoveGuarded(ctx, orgHandle, userULID, actorIsOwner)
	if err != nil {
		return err
	}
	if removed {
		return nil
	}
	after, ok := oms.Get(ctx, orgHandle, userULID)
	switch {
	case !ok:
		return registry.ErrOrgMemberNotFound
	case actorIsOwner && after.Role == registry.OrgRoleOwner:
		return ErrLastOwner
	default:
		// Promoted to owner between the read and the write: the statement
		// refused a non-owner actor. Leaving again reads the new role.
		return ErrConcurrentModification
	}
}

// RemoveGitHubOrgMember is GitHub's removal of userULID from orgHandle, for
// a person GitHub definitely says left the GitHub org or is no longer an
// admin of it. Callers must not call it on an error or any other unclear
// answer. It removes only a row the GitHub sync added and no owner or admin
// has changed since, and never an owner: a member GitStack's own people
// added, re-added or promoted stays. It is idempotent (false: nothing of
// GitHub's to remove) and records no removal, so the person joins again
// through sync once GitHub confirms them an admin again.
func RemoveGitHubOrgMember(ctx context.Context, oms registry.OrgMemberStore, orgHandle, userULID string) (bool, error) {
	if orgHandle == "" || userULID == "" {
		return false, nil
	}
	return oms.RemoveGitHubSourced(ctx, orgHandle, userULID)
}
