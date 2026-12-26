package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// A site admin's writes to another account's access, shared by the JSON
// API (PATCH /api/v1/admin/users/{handle}, POST .../logout) and the admin
// console's user page (docs/design/2026-11-01-sign-in.md, stack 15). Both
// doors get the same guards and the same audit rows.

// AdminSetUserAccess applies an admin's change to the access of the user
// with handle: their site admin flag, whether the account is disabled.
// actorULID is the admin making it. The guards refuse with an
// *adminstate.UserRefusal, changing nothing: an admin disabling or
// demoting themselves (RefusedSelf), demoting an account
// GITSTACK_ADMIN_ACCOUNTS lists (RefusedAdminFromConfig, since its next
// sign-in would promote it again), and a change that would leave no admin
// who can sign in (RefusedLastAdmin, checked in the transaction that
// writes). adminstate.ErrUserNotFound for an unknown handle.
//
// The change is audited as user.patch as soon as it sticks. Disabling
// then signs the user out of every session and gs device, as the plan's
// revocation table says; when that does not all stick the error wraps
// adminstate.ErrSignOutIncomplete (the disable itself stood, and the auth
// paths refuse a disabled account regardless).
func (s *Server) AdminSetUserAccess(ctx context.Context, actorULID, handle string, c users.AccessChange) (*users.User, error) {
	target, ok := s.users.ByHandle(ctx, handle)
	if !ok {
		return nil, adminstate.ErrUserNotFound
	}
	demoting := c.Admin != nil && !*c.Admin && target.IsAdmin
	disabling := c.Disabled != nil && *c.Disabled && !target.Disabled
	if actorULID == target.ULID && (demoting || disabling) {
		return nil, &adminstate.UserRefusal{Code: adminstate.RefusedSelf, Message: "cannot demote or disable your own account"}
	}
	if demoting && s.adminAccounts().Lists(target) {
		return nil, &adminstate.UserRefusal{Code: adminstate.RefusedAdminFromConfig,
			Message: "GITSTACK_ADMIN_ACCOUNTS lists this account, so its next sign-in would make it an admin again; remove it there first"}
	}
	updated, err := s.users.SetAccess(ctx, target.ULID, c)
	switch {
	case errors.Is(err, users.ErrLastAdmin):
		return nil, &adminstate.UserRefusal{Code: adminstate.RefusedLastAdmin, Message: "cannot remove the last remaining admin"}
	case errors.Is(err, users.ErrNotFound):
		return nil, adminstate.ErrUserNotFound
	case err != nil:
		return nil, err
	}
	changed := map[string]any{}
	if c.Admin != nil {
		changed["is_admin"] = *c.Admin
	}
	if c.Disabled != nil {
		changed["disabled"] = *c.Disabled
	}
	if len(changed) > 0 {
		s.RecordAuditAs(ctx, actorULID, "user.patch", "user", target.Handle, changed)
	}
	if c.Disabled != nil && *c.Disabled {
		if _, err := s.revokeUserCreds(ctx, target.ULID, ""); err != nil {
			return updated, fmt.Errorf("%w: %w", adminstate.ErrSignOutIncomplete, err)
		}
	}
	return updated, nil
}

// AdminSignOutUser signs the user with handle out of every browser session
// and gs device, without disabling them, and audits it as user.logout.
// keepSession, when not "", is a session of theirs left signed in: the
// acting admin's own browser when they sign themselves out everywhere
// else. adminstate.ErrUserNotFound for an unknown handle; an error wrapping
// adminstate.ErrSignOutIncomplete when some revocation did not stick (the
// audit row is written either way, marked incomplete).
func (s *Server) AdminSignOutUser(ctx context.Context, actorULID, handle, keepSession string) error {
	target, ok := s.users.ByHandle(ctx, handle)
	if !ok {
		return adminstate.ErrUserNotFound
	}
	scoped, err := s.revokeUserCreds(ctx, target.ULID, keepSession)
	var args map[string]any
	note := func(k string, v any) {
		if args == nil {
			args = map[string]any{}
		}
		args[k] = v
	}
	if keepSession != "" {
		note("kept_session", true)
	}
	if scoped > 0 {
		note("scoped_tokens_revoked", scoped)
	}
	if err != nil {
		note("incomplete", true)
	}
	s.RecordAuditAs(ctx, actorULID, "user.logout", "user", target.Handle, args)
	if err != nil {
		return fmt.Errorf("%w: %w", adminstate.ErrSignOutIncomplete, err)
	}
	return nil
}

// revokeUserCreds force-logs-out a user: it removes their sessions (all
// of them, or all but keepSession when that is not ""), every device
// token and every scoped token, so existing credentials stop working
// immediately, and returns how many scoped tokens went. A non-nil error
// means at least one credential may not be durably revoked (it could come
// back after a restart); in-memory state is still cleared where possible,
// but callers must fail the operation rather than report success.
func (s *Server) revokeUserCreds(ctx context.Context, userULID, keepSession string) (int64, error) {
	var errs []error
	var err error
	if keepSession != "" {
		err = s.sessions.DeleteByUserExcept(ctx, userULID, keepSession)
	} else {
		err = s.sessions.DeleteByUser(ctx, userULID)
	}
	if err != nil {
		errs = append(errs, err)
	}
	for _, d := range s.devices.ByUser(ctx, userULID) {
		if err := s.devices.Delete(ctx, d.ULID); err != nil && !errors.Is(err, devices.ErrNotFound) {
			log.ErrorContext(ctx, "admin revoke: delete device", "device", d.ULID, "err", err)
			errs = append(errs, fmt.Errorf("delete device %s: %w", d.ULID, err))
		}
	}
	scoped, err := s.revokeScopedTokens(ctx, userULID)
	if err != nil {
		errs = append(errs, err)
	}
	return scoped, errors.Join(errs...)
}

// revokeScopedTokens deletes every scoped token userULID made and returns
// how many went.
func (s *Server) revokeScopedTokens(ctx context.Context, userULID string) (int64, error) {
	if s.scopedTokens == nil {
		return 0, nil
	}
	n, err := s.scopedTokens.DeleteByUser(ctx, userULID)
	if err != nil {
		log.ErrorContext(ctx, "revoke scoped tokens", "user", userULID, "err", err)
		return 0, fmt.Errorf("delete scoped tokens: %w", err)
	}
	return n, nil
}

// adminWriteRecent holds a cookie-authed admin write to a recent sign-in
// (sessions.RecentAuth), as the admin console's forms are: a browser
// calling the JSON API must not skip the console's re-authentication. A
// bearer token (gsadmin) has no sign-in to be recent and passes. ok false
// has answered 403 reauth_required, whose redirect is the
// re-authentication page back to back.
func (s *Server) adminWriteRecent(w http.ResponseWriter, r *http.Request, back string) bool {
	if via, _ := r.Context().Value(ctxKeyAuthVia).(string); via != "cookie" {
		return true
	}
	_, sess, _, ok := s.cookieSession(r)
	if ok && sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		return true
	}
	writeErrDetails(w, http.StatusForbidden, codeReauthRequired, "Sign in again to change this account.",
		map[string]any{"redirect": reauthPageURL(back, "")})
	return false
}
