package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// userDeleteOrgs is what deleting a user means for the orgs they belong to.
// alone lists the orgs they are the only member of: those go with them.
// ownerless lists the orgs with other members whose only owner they are:
// those refuse the delete, since an org must keep an owner.
type userDeleteOrgs struct {
	alone     []string
	ownerless []string
}

// orgsForUserDelete sorts userULID's orgs for deletion. Reads go straight
// to the database so a failed read aborts the delete: the store helpers
// log and return empty, and an empty member list would read as "alone"
// and delete an org that still has people in it.
func (s *Server) orgsForUserDelete(ctx context.Context, userULID string) (userDeleteOrgs, error) {
	var out userDeleteOrgs
	q := db.New(s.sqlDB)
	mine, err := q.ListOrgMembershipsForUser(ctx, userULID)
	if err != nil {
		return out, fmt.Errorf("list org memberships: %w", err)
	}
	for _, m := range mine {
		members, err := q.ListOrgMembers(ctx, m.OrgHandle)
		if err != nil {
			return out, fmt.Errorf("list members of %s: %w", m.OrgHandle, err)
		}
		others, otherOwners := 0, 0
		for _, o := range members {
			if o.UserULID == userULID {
				continue
			}
			others++
			if o.Role == registry.OrgRoleOwner {
				otherOwners++
			}
		}
		switch {
		case others == 0:
			out.alone = append(out.alone, m.OrgHandle)
		case m.Role == registry.OrgRoleOwner && otherOwners == 0:
			out.ownerless = append(out.ownerless, m.OrgHandle)
		}
	}
	return out, nil
}

// reposForUserDelete is every repo a user delete removes: the personal
// namespace's and those of the orgs that go with the user. User-namespace
// rows always carry the namespace user as OwnerULID (the registry
// invariant), so matching on Namespace is matching on ownership. Repos the
// user merely imported into an org that stays are excluded on purpose: they
// are governed by org membership, not by the importer's account.
//
// The read error is surfaced, never swallowed (#133): this backs deletion
// safety gates, and an uncertain read treated as "no repos" would let the
// delete proceed and orphan the namespace. Callers must abort on error.
func (s *Server) reposForUserDelete(ctx context.Context, handle string, orgs userDeleteOrgs) ([]registry.Repo, error) {
	owned, err := s.repos.ListByNamespace(ctx, handle)
	if err != nil {
		return nil, err
	}
	for _, org := range orgs.alone {
		recs, err := s.repos.ListByNamespace(ctx, org)
		if err != nil {
			return nil, err
		}
		owned = append(owned, recs...)
	}
	return owned, nil
}

// userDeleteBlockers reads target's orgs and the repos a delete would remove,
// and refuses the delete (writing the response and returning false) when the
// user is the only owner of an org with other members, when the delete
// would remove repos and no cascade was asked for, or when a read fails
// (fail closed: an uncertain read must not pass for "no repos").
func (s *Server) userDeleteBlockers(ctx context.Context, w http.ResponseWriter, target *users.User, cascade bool) (userDeleteOrgs, []registry.Repo, bool) {
	orgs, err := s.orgsForUserDelete(ctx, target.ULID)
	if err != nil {
		writeInternalErr(ctx, w, "admin_user_delete", err)
		return orgs, nil, false
	}
	if len(orgs.ownerless) > 0 {
		writeSoleOrgOwner(w, orgs.ownerless)
		return orgs, nil, false
	}
	owned, err := s.reposForUserDelete(ctx, target.Handle, orgs)
	if err != nil {
		writeInternalErr(ctx, w, "admin_user_delete", err)
		return orgs, nil, false
	}
	if len(owned) > 0 && !cascade {
		writeErrDetails(w, http.StatusConflict, "owns_repos",
			"user still owns repos; delete or transfer them first, or pass ?repos=delete",
			map[string]any{"owned_repos": qualifiedNames(owned)})
		return orgs, owned, false
	}
	return orgs, owned, true
}

// writeSoleOrgOwner refuses a user delete that would leave orgs ownerless.
func writeSoleOrgOwner(w http.ResponseWriter, orgs []string) {
	writeErrDetails(w, http.StatusConflict, "sole_org_owner",
		"user is the only owner of orgs that have other members; make someone else an owner first",
		map[string]any{"orgs": orgs})
}

// qualifiedNames maps registry rows to their "ns/name" form for error
// details and audit args.
func qualifiedNames(recs []registry.Repo) []string {
	names := make([]string, len(recs))
	for i, rec := range recs {
		names[i] = rec.QualifiedName()
	}
	return names
}

// deleteAccountPlan best-effort removes the namespace's account_plans row on
// user deletion (no-op when the admin DB is not wired). account_plans has no
// FK to users, so this is the only thing standing between a freed handle's
// next claimant and the deleted account's paid tier.
func (s *Server) deleteAccountPlan(ctx context.Context, handle, caller string) {
	if s.sqlDB == nil {
		return
	}
	if err := db.New(s.sqlDB).DeleteAccountPlan(ctx, handle); err != nil {
		log.ErrorContext(ctx, caller+": delete account plan", "namespace", handle, "err", err)
	}
	// private_trials too: the next claimant starts a trial of their own
	// rather than inheriting one that already ended.
	if err := db.New(s.sqlDB).DeletePrivateTrial(ctx, handle); err != nil {
		log.ErrorContext(ctx, caller+": delete private trial", "namespace", handle, "err", err)
	}
	// sync_usage is namespace-keyed with no FK to users for the same reason
	// account_plans is, so it needs the same cleanup: without it the next
	// claimant of a freed handle would inherit the deleted account's spent
	// monthly sync quota and could start out already throttled.
	if err := s.syncMeter.Forget(ctx, handle); err != nil { // nil-safe
		log.ErrorContext(ctx, caller+": delete sync usage", "namespace", handle, "err", err)
	}
}

// wouldOrphanAdmins reports whether deleting target would leave no admin
// who can sign in: target is one (users.User.ActiveAdmin) and no other
// admin is, by the rule users.Store.SetAccess applies. A disabled admin
// does not count. The read runs before the delete, not in its transaction
// (the delete's steps span the registry, storage, billing and the users
// store), so two admins deleting each other at once could both pass;
// deletes come from gsadmin and the API only, never the console, and the
// self-protection guard keeps one admin from deleting themselves. A failed
// read is an error: an uncertain count must not let the delete through.
func (s *Server) wouldOrphanAdmins(ctx context.Context, target *users.User) (bool, error) {
	if !target.ActiveAdmin() || s.sqlDB == nil {
		return false, nil
	}
	others, err := db.New(s.sqlDB).CountActiveAdminsExcept(ctx, target.ULID)
	if err != nil {
		return false, fmt.Errorf("count admins: %w", err)
	}
	return others == 0, nil
}

// handleAdminUserPatch serves PATCH /api/v1/admin/users/{handle} -
// set/unset admin and disable/enable (AdminSetUserAccess, with its
// self-protection, configured-admin and last-admin guards), and the
// invite quota.
func (s *Server) handleAdminUserPatch(w http.ResponseWriter, r *http.Request) {
	if s.sqlDB == nil {
		writeErr(w, http.StatusServiceUnavailable, "admin_disabled", "admin state is not available")
		return
	}
	handle := chi.URLParam(r, "handle")
	target, ok := s.users.ByHandle(r.Context(), handle)
	if !ok {
		writeErr(w, http.StatusNotFound, "user_not_found", "no such user")
		return
	}
	var body struct {
		IsAdmin     *bool `json:"is_admin"`
		Disabled    *bool `json:"disabled"`
		InviteQuota *int  `json:"invite_quota"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad_json", "invalid request body")
		return
	}
	if body.IsAdmin == nil && body.Disabled == nil && body.InviteQuota == nil {
		writeErr(w, http.StatusBadRequest, "no_change", "specify is_admin, disabled, and/or invite_quota")
		return
	}
	if body.InviteQuota != nil && *body.InviteQuota < 0 {
		writeErr(w, http.StatusBadRequest, "invalid_invite_quota", "invite_quota must be >= 0")
		return
	}
	if !s.adminWriteRecent(w, r, "/admin/users/"+target.Handle) {
		return
	}

	changed := map[string]any{}
	if body.IsAdmin != nil || body.Disabled != nil {
		callerULID, _ := AuthorULID(r.Context())
		_, err := s.AdminSetUserAccess(r.Context(), callerULID, target.Handle, users.AccessChange{Admin: body.IsAdmin, Disabled: body.Disabled})
		var refusal *adminstate.UserRefusal
		switch {
		case errors.As(err, &refusal):
			writeErr(w, http.StatusConflict, refusal.Code, refusal.Message)
			return
		case errors.Is(err, adminstate.ErrUserNotFound):
			writeErr(w, http.StatusNotFound, "user_not_found", "no such user")
			return
		case err != nil:
			// A failed sign-out after a disable included: the disable
			// stuck and was audited, and the PATCH is idempotent to retry.
			writeInternalErr(r.Context(), w, "admin_user_patch", err)
			return
		}
		if body.IsAdmin != nil {
			changed["is_admin"] = *body.IsAdmin
		}
		if body.Disabled != nil {
			changed["disabled"] = *body.Disabled
		}
	}
	// invite_quota is deliberately NOT part of the full-row Update (see
	// queries/users.sql); it has its own guarded write so no other path
	// can clobber an admin-granted quota. It is audited on its own: the
	// access change above already wrote its row.
	if body.InviteQuota != nil {
		if _, err := db.New(s.sqlDB).UpdateUserInviteQuota(r.Context(), db.UpdateUserInviteQuotaParams{
			InviteQuota: int64(*body.InviteQuota), ULID: target.ULID,
		}); err != nil {
			writeInternalErr(r.Context(), w, "admin_user_patch", err)
			return
		}
		changed["invite_quota"] = *body.InviteQuota
		s.recordAudit(r.Context(), "user.patch", "user", handle, map[string]any{"invite_quota": *body.InviteQuota})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "handle": handle, "changed": changed})
}

// handleAdminUserLogout serves POST /api/v1/admin/users/{handle}/logout -
// revoke all of a user's sessions and device tokens without disabling them
// (AdminSignOutUser). A browser signing its own account out keeps itself.
func (s *Server) handleAdminUserLogout(w http.ResponseWriter, r *http.Request) {
	if s.sqlDB == nil {
		writeErr(w, http.StatusServiceUnavailable, "admin_disabled", "admin state is not available")
		return
	}
	handle := chi.URLParam(r, "handle")
	target, ok := s.users.ByHandle(r.Context(), handle)
	if !ok {
		writeErr(w, http.StatusNotFound, "user_not_found", "no such user")
		return
	}
	if !s.adminWriteRecent(w, r, "/admin/users/"+target.Handle) {
		return
	}
	callerULID, _ := AuthorULID(r.Context())
	keep := ""
	if via, _ := r.Context().Value(ctxKeyAuthVia).(string); via == "cookie" && callerULID == target.ULID {
		// Signing yourself out everywhere from a browser keeps that
		// browser, as the console's Sign out everywhere does.
		if sid, _, _, ok := s.cookieSession(r); ok {
			keep = sid
		}
	}
	if err := s.AdminSignOutUser(r.Context(), callerULID, target.Handle, keep); err != nil {
		writeInternalErr(r.Context(), w, "admin_user_logout", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "handle": handle})
}

// handleAdminUserDelete serves DELETE /api/v1/admin/users/{handle} —
// delete a user (audited), with the same self/last-admin protection.
//
// Repo disposition (#133): by default the delete is refused while the
// handle's namespace still holds repos, so a freed handle can never carry
// orphaned repos forward to a later claimant. Passing ?repos=delete opts
// into the cascade: every repo under the namespace is removed (registry
// row, hook state, and bare directory) before the user row goes.
//
// Orgs: the delete is refused while the user is the only owner of an org
// that has other members. An org the user is the only member of is
// deleted with them, and its repos count as theirs above.
func (s *Server) handleAdminUserDelete(w http.ResponseWriter, r *http.Request) {
	if s.sqlDB == nil {
		writeErr(w, http.StatusServiceUnavailable, "admin_disabled", "admin state is not available")
		return
	}
	cascade := false
	switch r.URL.Query().Get("repos") {
	case "":
	case "delete":
		cascade = true
	default:
		writeErr(w, http.StatusBadRequest, "invalid_repos_disposition",
			"repos must be 'delete' or omitted")
		return
	}
	handle := chi.URLParam(r, "handle")
	target, ok := s.users.ByHandle(r.Context(), handle)
	if !ok {
		writeErr(w, http.StatusNotFound, "user_not_found", "no such user")
		return
	}
	if !s.adminWriteRecent(w, r, "/admin/users/"+target.Handle) {
		return
	}
	callerULID, _ := AuthorULID(r.Context())
	if callerULID == target.ULID {
		writeErr(w, http.StatusConflict, "self_protected", "cannot delete your own account")
		return
	}
	if orphan, err := s.wouldOrphanAdmins(r.Context(), target); err != nil {
		writeInternalErr(r.Context(), w, "admin_user_delete", err)
		return
	} else if orphan {
		writeErr(w, http.StatusConflict, "last_admin", "cannot delete the last remaining admin")
		return
	}
	// An org must keep an owner: refuse while the user is the only owner of
	// an org that has other members. An org they are the only member of
	// goes with them, its repos joining the personal ones.
	// Refuse while the handle still owns repos (#133) unless the caller
	// explicitly opted into the cascade: deleting the user row would orphan
	// the repos under a freed handle that a later registrant — or a GitHub
	// org claiming the namespace — could shadow. Keyed on target.Handle, the
	// canonical lowercase form: ByHandle lowercases its lookup, so the raw
	// URL param may differ in case and would silently miss the namespace.
	if _, _, ok := s.userDeleteBlockers(r.Context(), w, target, cascade); !ok {
		return
	}
	// Revoke before deleting the user, and abort on failure: the user row
	// still exists, so the admin can simply retry the delete.
	if err := s.revokeUserCreds(r.Context(), target.ULID, ""); err != nil {
		writeInternalErr(r.Context(), w, "admin_user_delete", err)
		return
	}
	// Re-list AFTER revocation: the gate above ran while the target could
	// still create repos, so a repo racing the delete would escape both the
	// refusal and the cascade and end up orphaned — the exact #133 state.
	// With credentials gone the target cannot start new requests; only a
	// request already in flight can still slip through, an accepted residual
	// window of one request latency. If repos appeared and no cascade was
	// asked for, refuse now: the target is logged out but intact, and both
	// revocation and the delete are safe to retry. The orgs are re-read for
	// the same reason: someone may have joined or left one meanwhile. A
	// failed read fails closed here too: the target is logged out but
	// intact, and the delete is safe to retry once the read recovers.
	orgs, owned, ok := s.userDeleteBlockers(r.Context(), w, target, cascade)
	if !ok {
		return
	}
	// Close out the billing of the personal namespace and of every org going
	// with the user before anything irreversible: cancel their Stripe
	// subscriptions and forget the local billing records a later claimant of
	// the handle would otherwise inherit (retireAccountBilling). A failure
	// aborts with the target logged out but intact (repos and all), and the
	// delete is safe to retry. Deleting first would leave a subscription
	// billing a card that nothing here can reach.
	for _, ns := range append([]string{target.Handle}, orgs.alone...) {
		if err := s.retireAccountBilling(r.Context(), ns); err != nil {
			if !errors.Is(err, errSubscriptionCancel) {
				writeInternalErr(r.Context(), w, "admin_user_delete", err)
				return
			}
			log.ErrorContext(r.Context(), "admin user delete: cancel subscriptions", "namespace", ns, "err", err)
			writeErr(w, http.StatusBadGateway, "billing_cancel_failed",
				"could not cancel the account's Stripe subscription; the account was not deleted, retry")
			return
		}
	}
	// Cascade the repos BEFORE the user row so a mid-cascade failure can
	// never produce the bug this endpoint guards against (user gone, repos
	// left behind). A failure here aborts with the user intact, and
	// deleteRepoStorage removes disk state before the registry row, so a
	// partially-removed repo keeps its row — the gate above and the re-list
	// still see it — and the whole delete is safe to retry.
	var deletedRepos []string
	for _, rec := range owned {
		if err := s.deleteRepoStorage(r.Context(), rec.Namespace, rec.Name); err != nil {
			writeInternalErr(r.Context(), w, "admin_user_delete", err)
			return
		}
		deletedRepos = append(deletedRepos, rec.QualifiedName())
	}
	// The contact email and time zone go with the account, so they are
	// read first; the notice is queued only once the delete has happened.
	contact, zone := s.notices.Contact(r.Context(), target), s.notices.Zone(r.Context(), target)
	if err := s.users.Delete(r.Context(), target.ULID); err != nil {
		writeInternalErr(r.Context(), w, "admin_user_delete", err)
		return
	}
	s.notices.SecurityTo(r.Context(), contact, target, email.Security{Kind: email.AccountDeleted, Location: zone})
	// Remove the deleted user's org memberships: an orphaned row would show
	// up in member lists as a bare ULID, count as a seat, and be unmanageable
	// through the API (set-role/remove resolve users by handle first). The
	// checks above already refused a delete that would leave an org with
	// members but no owner, so the unguarded Remove only loses that race
	// against a co-owner leaving in the same moment. Orgs the user was the
	// only member of are deleted outright.
	alone := make(map[string]bool, len(orgs.alone))
	for _, org := range orgs.alone {
		alone[org] = true
	}
	var removedOrgs, deletedOrgs []string
	if s.orgMembers != nil {
		for _, org := range s.orgMembers.OrgHandlesFor(r.Context(), target.ULID) {
			if alone[org] {
				continue
			}
			if err := s.orgMembers.Remove(r.Context(), org, target.ULID); err != nil {
				log.ErrorContext(r.Context(), "admin user delete: remove org membership", "org", org, "user", target.ULID, "err", err)
			}
			removedOrgs = append(removedOrgs, org)
		}
	}
	for _, org := range orgs.alone {
		if s.orgNamespaces == nil {
			break
		}
		if err := s.orgNamespaces.Delete(r.Context(), org); err != nil {
			log.ErrorContext(r.Context(), "admin user delete: delete org", "org", org, "err", err)
			continue
		}
		deletedOrgs = append(deletedOrgs, org)
		s.deleteAccountPlan(r.Context(), org, "admin user delete")
	}
	// Drop the namespace's account_plans row: it is namespace-keyed with no
	// FK to users, so left behind it would hand the deleted account's tier
	// to whoever registers the freed handle next. Best-effort like the org
	// rows above: a surviving row is a benefit leak, not an access grant,
	// and must not fail a delete that already happened.
	s.deleteAccountPlan(r.Context(), target.Handle, "admin user delete")
	// Deleting an account deletes its lanes everywhere, and its blocks and
	// new-account counts with it.
	droppedLanes := s.dropUserLanes(r.Context(), target.ULID, "the contributor's account was deleted")
	auditArgs := map[string]any{}
	if len(droppedLanes) > 0 {
		auditArgs["lanes"] = droppedLanes
	}
	if len(deletedRepos) > 0 {
		auditArgs["repos"] = deletedRepos
	}
	if len(removedOrgs) > 0 {
		auditArgs["orgs"] = removedOrgs
	}
	if len(deletedOrgs) > 0 {
		auditArgs["deleted_orgs"] = deletedOrgs
	}
	if len(auditArgs) == 0 {
		auditArgs = nil
	}
	s.recordAudit(r.Context(), "user.delete", "user", handle, auditArgs)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "handle": handle})
}
