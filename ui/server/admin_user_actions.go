package server

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The user page's actions (docs/design/2026-11-01-sign-in.md, stack 15):
// sign out everywhere, make or remove a site admin, disable or enable the
// account. Each is a POST from the page (htmx, with the session's CSRF
// header the console's other forms send) to /admin/users/{handle}/<action>,
// by a site admin whose sign-in is recent (sessions.RecentAuth); a stale
// one goes through /login/reauth and comes back with the action's confirm
// open. The writes are the JSON API's own (httpapi AdminSetUserAccess and
// AdminSignOutUser), with their guards and audit rows. Minting a recovery
// link stays in the terminal (gitstack-server admin login-link), as the
// plan's threat model says.

// adminUserActions are the actions' URL names, in the order the page shows
// them.
var adminUserActions = []string{
	views.AdminActionSignOut, views.AdminActionMakeAdmin, views.AdminActionRemoveAdmin,
	views.AdminActionDisable, views.AdminActionEnable,
}

// adminUserActionError is the page's message for a refusal code, "" for
// none.
func adminUserActionError(code string) string {
	switch code {
	case "":
		return ""
	case adminstate.RefusedSelf:
		return "You can't disable your own account or remove your own admin access."
	case adminstate.RefusedLastAdmin:
		return "That would leave no admin who can sign in. Make another admin first."
	case adminstate.RefusedAdminFromConfig:
		return "GITSTACK_ADMIN_ACCOUNTS lists this account, so it would be an admin again at its next sign-in. Remove it there first."
	case "sign_out_incomplete":
		return "Some sessions or devices could not be signed out. Try again."
	case "unavailable":
		return "Account changes are unavailable on this server."
	default:
		return "Couldn't save that change. Try again."
	}
}

// handleAdminUserAction serves POST /admin/users/{handle}/{action}.
func (s *Server) handleAdminUserAction(w http.ResponseWriter, r *http.Request) {
	viewer, sess, ok := s.currentSession(r)
	if !ok || !viewer.IsAdmin {
		s.renderNotFound(w, r)
		return
	}
	handle, action := chi.URLParam(r, "handle"), chi.URLParam(r, "action")
	if !slices.Contains(adminUserActions, action) {
		s.renderNotFound(w, r)
		return
	}
	target, found := s.opts.Users.ByHandle(r.Context(), handle)
	if !found {
		s.renderNotFound(w, r)
		return
	}
	page := "/admin/users/" + url.PathEscape(target.Handle)
	if !sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		redirectTo(w, r, reauthURL(page+"?confirm="+action))
		return
	}

	// The page's forms are htmx only (the CSRF token rides in a header), so
	// the answer is always the page body to swap in.
	code := s.runAdminUserAction(r, viewer, target, action)
	data, status := s.adminUserDetailData(r, viewer, target.Handle)
	if status != http.StatusOK {
		s.renderNotFound(w, r)
		return
	}
	data.Actions.Error, data.Actions.Failed = adminUserActionError(code), action
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.AdminUserDetailBody(data).Render(r.Context(), w)
}

// runAdminUserAction makes the change and returns its refusal code, ""
// when it went through.
func (s *Server) runAdminUserAction(r *http.Request, viewer, target *users.User, action string) string {
	ctx := r.Context()
	if s.opts.AdminSetUserAccess == nil || s.opts.AdminSignOutUser == nil {
		return "unavailable"
	}
	var err error
	if action == views.AdminActionSignOut {
		keep := ""
		if viewer.ULID == target.ULID {
			// Signing yourself out everywhere keeps this browser.
			if c, cerr := r.Cookie(sessions.CookieName); cerr == nil {
				keep = c.Value
			}
		}
		err = s.opts.AdminSignOutUser(ctx, viewer.ULID, target.Handle, keep)
	} else {
		yes, no := true, false
		var c users.AccessChange
		switch action {
		case views.AdminActionMakeAdmin:
			c.Admin = &yes
		case views.AdminActionRemoveAdmin:
			c.Admin = &no
		case views.AdminActionDisable:
			c.Disabled = &yes
		case views.AdminActionEnable:
			c.Disabled = &no
		}
		_, err = s.opts.AdminSetUserAccess(ctx, viewer.ULID, target.Handle, c)
	}
	var refusal *adminstate.UserRefusal
	switch {
	case err == nil:
		return ""
	case errors.As(err, &refusal):
		return refusal.Code
	case errors.Is(err, adminstate.ErrSignOutIncomplete):
		log.ErrorContext(ctx, "admin user action: sign out", "action", action, "handle", target.Handle, "err", err)
		return "sign_out_incomplete"
	default:
		log.ErrorContext(ctx, "admin user action", "action", action, "handle", target.Handle, "err", err)
		return "failed"
	}
}
