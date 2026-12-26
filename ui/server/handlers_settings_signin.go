package server

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Sign-in methods section of /settings (docs/design/2026-11-01-sign-in.md,
// "Linking and the last-method guard"): one row per identity, and the
// removal. A removal needs a recent sign-in (sessions.RecentAuth); a
// session without one goes through /login/reauth and comes back with the
// row's confirm open. The store refuses the last identity that works on
// this server (users.CanRemove), whatever the page showed. A removal
// signs out the viewer's other browsers, and their gs login devices too
// when the confirm's box is ticked; it is audited as auth.method_remove.

// signInSection is the section's key: its anchor and rail entry.
const signInSection = "sign-in"

// signInMethods is the server's methods, none when it was given none.
func (s *Server) signInMethods() methods.Set {
	if s.opts.SignInMethods == nil {
		return methods.Set{}
	}
	return s.opts.SignInMethods()
}

// signInRowID names an identity on the page: its key, in a form safe for
// an id attribute and a query value.
func signInRowID(id users.Identity) string {
	return base64.RawURLEncoding.EncodeToString([]byte(id.Method + "\x00" + id.Provider + "\x00" + id.Subject))
}

// signInLabels names the methods the server does not offer (yet), so an
// identity for one still reads as what it is.
var signInLabels = map[string]string{
	users.MethodGitHub:  "GitHub",
	users.MethodPasskey: "Passkey",
	users.MethodOIDC:    "Single sign-on",
}

// signInLinks is the endpoint that starts linking each method a viewer
// can add from the section, in the order the buttons show.
var signInLinks = []struct{ method, name, action string }{
	{users.MethodGitHub, "GitHub", "/auth/github/link"},
}

// settingsSignInData builds the section for user. confirm is the row ID
// whose confirm strip opens (?remove=), "" for none; csrf is the session's
// token, for the Add forms. A failed read is ok false: the page leaves the
// section off.
func (s *Server) settingsSignInData(ctx context.Context, user *users.User, now time.Time, confirm, csrf string) (views.SettingsSignInData, bool) {
	ids, err := s.opts.Users.Identities(ctx, user.ULID)
	if err != nil {
		log.ErrorContext(ctx, "ui settings sign-in methods", "err", err)
		return views.SettingsSignInData{}, false
	}
	set := s.signInMethods()
	pm, passkeys := set.Get(methods.Passkey)
	d := views.SettingsSignInData{CSRF: csrf, Passkeys: passkeys}
	for _, id := range ids {
		row := views.SettingsSignInRow{
			ID:     signInRowID(id),
			Method: id.Method, Provider: id.Provider, Subject: id.Subject,
			Label:     signInLabels[id.Method],
			Name:      id.Name,
			Works:     set.Works(id),
			Removable: users.CanRemove(ids, id.Method, id.Provider, id.Subject, set.Works),
		}
		if m, ok := set.Get(id.Method); ok {
			row.Label = m.Label()
		}
		if id.Method == users.MethodPasskey {
			row.Locked = methods.IsLocked(id)
			row.Renamable = passkeys
			if !row.Locked && (!passkeys || !pm.Works(id)) {
				// Made for another host (the public URL changed since), or
				// this server has no relying party at all.
				row.For = id.Provider
			}
		}
		if id.Method == users.MethodOIDC && !row.Works {
			// An issuer the server has left (a realm rename, a new
			// provider), or a server with no provider at all. The
			// configured provider's name is not this one's.
			row.Label, row.For = signInLabels[users.MethodOIDC], id.Provider
		}
		if id.Method == users.MethodGitHub {
			// The login GitHub last reported, when this is still the
			// connected account; the login at link time otherwise.
			if gh := users.GitHubIdentity(user.GitHubID, ""); user.GitHubLogin != "" && gh.Subject == id.Subject {
				row.Name = user.GitHubLogin
			}
			if row.Name != "" {
				row.Name = "@" + row.Name
			}
		}
		if t, ok := parseSettingsTime(id.CreatedAt); ok {
			row.Added = settingsDate(t, now)
		}
		if t, ok := parseSettingsTime(id.LastUsedAt); ok {
			row.Used, row.LastUsed = true, settingsAgo(t, now)
		}
		row.Confirm = confirm != "" && confirm == row.ID && row.Removable
		d.Rows = append(d.Rows, row)
	}
	// A user has one GitHub sign-in at most, so GitHub is offered only to
	// one without.
	for _, l := range signInLinks {
		if _, ok := set.Get(l.method); !ok || slices.ContainsFunc(ids, func(id users.Identity) bool { return id.Method == l.method }) {
			continue
		}
		d.Add = append(d.Add, views.SettingsSignInAdd{Method: l.method, Name: l.name, Label: "Add " + l.name, Action: l.action})
	}
	// The OIDC provider, to one with no identity at its issuer.
	if m, ok := set.Get(methods.OIDC); ok && !slices.ContainsFunc(ids, func(id users.Identity) bool { return id.Method == methods.OIDC && m.Works(id) }) {
		d.Add = append(d.Add, views.SettingsSignInAdd{Method: methods.OIDC, Name: m.Label(), Label: "Add " + m.Label(), Action: "/auth/oidc/link", Provider: m.Label()})
	}
	d.Rail = signInRailItem(d)
	var working []views.SettingsSignInRow
	for _, row := range d.Rows {
		if row.Works {
			working = append(working, row)
		}
	}
	d.Codes, d.ShowCodes = s.recoveryCodesRow(ctx, user, working, now)
	return d, true
}

// signInErrMessage is the section's callout for the refusal code (the
// page's ?sign_in_err=), "" for an unknown one. login is the viewer's
// connected GitHub login, provider the OIDC provider's name ("" for none).
func signInErrMessage(code, login, provider string) string {
	if provider == "" {
		provider = "Single sign-on"
	}
	switch code {
	// Linking the OIDC provider (internal/server/httpapi, oidc_signin.go).
	case "oidc_cancelled":
		return provider + " sign-in was cancelled."
	case "oidc_wrong_account":
		return "This browser signed in to another account while " + provider + " was open. Try again."
	case "identity_taken":
		return "That " + provider + " account is a sign-in method for another GitStack account."
	case "oidc_unavailable":
		return provider + " can't be reached right now. Try again in a minute."
	case "oidc_state_invalid":
		return "That sign-in expired. Try again."
	case "oidc_token_invalid":
		return provider + " sign-in failed. Try again."
	}
	switch code {
	case "last_sign_in_method":
		return "Add another sign-in method before removing this one."
	case "sign_out_failed":
		// The method is gone; only the revocation failed to stick.
		return "Removed. Your other browsers could not all be signed out."
	case "remove_failed":
		return "Couldn't remove that sign-in method. Try again."
	// Linking GitHub sign-in (internal/server/httpapi, github_link.go).
	case "github_account_mismatch":
		if login != "" {
			return "GitHub signed in as a different account from @" + login + ". Sign in to GitHub as @" + login + ", then add it again."
		}
		return "GitHub signed in as a different account from the one connected here."
	case "github_account_taken":
		return "That GitHub account is connected to another GitStack account."
	case "github_account_other":
		// Adding a signup's GitHub account to this one (/signup/link).
		if login != "" {
			return "This account already has a GitHub account, @" + login + "."
		}
		return "This account already has a GitHub account."
	case "cancelled":
		return "GitHub sign-in was cancelled."
	case "reauth_wrong_account":
		return "This browser signed in to another account while GitHub was open. Try again."
	case "csrf_invalid":
		return "This page was out of date. Try again."
	case "rename_failed":
		return "Couldn't rename that passkey. Try again."
	case "invalid_name":
		return "Use a name of up to 64 characters."
	}
	return ""
}

// handleSettingsSignInRename serves POST /settings/sign-in/rename, a
// passkey row's inline rename: the label of the identity the form names,
// if it is the viewer's. A label changes no way in, so it needs no recent
// sign-in.
func (s *Server) handleSettingsSignInRename(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.currentSession(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	code := ""
	method := r.PostFormValue("method")
	if method != users.MethodPasskey {
		// Only a passkey's label is the viewer's to name.
		code = "rename_failed"
	} else {
		switch err := s.opts.Users.RenameIdentity(r.Context(), user.ULID, method, r.PostFormValue("provider"), r.PostFormValue("subject"), r.PostFormValue("name")); {
		case errors.Is(err, users.ErrNotFound):
			// Gone, or never the viewer's: the section re-renders without it.
		case errors.Is(err, users.ErrIdentityName):
			code = "invalid_name"
		case err != nil:
			log.ErrorContext(r.Context(), "ui settings rename passkey", "err", err)
			code = "rename_failed"
		}
	}
	if !isHTMX(r) {
		target := "/settings"
		if code != "" {
			target += "?sign_in_err=" + code
		}
		http.Redirect(w, r, target+"#"+signInSection, http.StatusSeeOther)
		return
	}
	d, ok := s.settingsSignInData(r.Context(), user, time.Now(), "", sess.CSRFToken)
	if !ok {
		s.serverError(w, r, "list sign-in methods", errors.New("identities unavailable"))
		return
	}
	d.Error = signInErrMessage(code, user.GitHubLogin, s.oidcLabel())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsSignInFragment(d).Render(r.Context(), w)
}

// handleSettingsSignInRemove serves POST /settings/sign-in/remove, the
// confirm strip's button: the identity the form names, if it is the
// viewer's. A session that has not signed in recently is sent to
// re-authenticate, back to the page with this row's confirm open.
func (s *Server) handleSettingsSignInRemove(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.currentSession(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	id := users.Identity{
		Method:   r.PostFormValue("method"),
		Provider: r.PostFormValue("provider"),
		Subject:  r.PostFormValue("subject"),
	}
	now := time.Now()
	if !sess.AuthedWithin(now, sessions.RecentAuth) {
		back := "/settings?remove=" + url.QueryEscape(signInRowID(id))
		if r.PostFormValue("devices") == "1" {
			// The box the viewer ticked is ticked again when the confirm
			// comes back open.
			back += "&devices=1"
		}
		back += "#" + signInSection
		redirectTo(w, r, reauthURL(back))
		return
	}
	// The removal's notice names the method (a passkey's name, the
	// GitHub login), which only the stored identity has.
	if ids, err := s.opts.Users.Identities(r.Context(), user.ULID); err == nil {
		for _, have := range ids {
			if have.Method == id.Method && have.Provider == id.Provider && have.Subject == id.Subject {
				id.Name = have.Name
			}
		}
	}
	code := ""
	switch err := s.opts.Users.RemoveIdentity(r.Context(), user.ULID, id.Method, id.Provider, id.Subject, s.signInMethods().Works); {
	case errors.Is(err, users.ErrNotFound):
		// Gone already, or never the viewer's: the section re-renders
		// without it.
	case errors.Is(err, users.ErrLastSignInMethod):
		code = "last_sign_in_method"
	case err != nil:
		log.ErrorContext(r.Context(), "ui settings remove sign-in method", "method", id.Method, "err", err)
		code = "remove_failed"
	default:
		if !s.signInRemoved(r, user, id) {
			code = "sign_out_failed"
		}
	}
	if !isHTMX(r) {
		target := "/settings"
		if code != "" {
			target += "?sign_in_err=" + code
		}
		http.Redirect(w, r, target+"#"+signInSection, http.StatusSeeOther)
		return
	}
	d, ok := s.settingsSignInData(r.Context(), user, now, "", sess.CSRFToken)
	if !ok {
		s.serverError(w, r, "list sign-in methods", errors.New("identities unavailable"))
		return
	}
	d.Error = signInErrMessage(code, user.GitHubLogin, s.oidcLabel())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsSignInFragment(d).Render(r.Context(), w)
}

// signInRemoved is what follows a removal (the plan's revocation table):
// every other session of the user's is signed out, this one kept; their gs
// login devices and scoped tokens too when the form asks; and the audit
// row. It reports
// whether the other sessions' revocation stuck
// (sessions.Store.DeleteByUserExcept).
func (s *Server) signInRemoved(r *http.Request, user *users.User, id users.Identity) bool {
	ctx := r.Context()
	var keep string
	if c, err := r.Cookie(sessions.CookieName); err == nil {
		keep = c.Value
	}
	signedOut := true
	if err := s.opts.Sessions.DeleteByUserExcept(ctx, user.ULID, keep); err != nil {
		log.ErrorContext(ctx, "ui settings remove sign-in method: sign out other sessions", "err", err)
		signedOut = false
	}
	revoked, scoped, scopedFailed := 0, int64(0), false
	if r.PostFormValue("devices") == "1" {
		for _, dev := range s.opts.Devices.ByUser(ctx, user.ULID) {
			if err := s.opts.Devices.Delete(ctx, dev.ULID); err != nil && !errors.Is(err, devices.ErrNotFound) {
				log.ErrorContext(ctx, "ui settings remove sign-in method: revoke device", "device", dev.ULID, "err", err)
				continue
			}
			revoked++
		}
		if s.opts.RevokeScopedTokens != nil {
			n, err := s.opts.RevokeScopedTokens(ctx, user.ULID)
			if err != nil {
				log.ErrorContext(ctx, "ui settings remove sign-in method: revoke scoped tokens", "err", err)
				scopedFailed = true
			}
			scoped = n
		}
	}
	if s.opts.Audit != nil {
		args := map[string]any{
			"method": id.Method, "provider": id.Provider, "subject": id.Subject,
			"devices_revoked": revoked, "scoped_tokens_revoked": scoped, "sessions_revoked": signedOut,
		}
		if scopedFailed {
			args["scoped_tokens_failed"] = true
		}
		s.opts.Audit(ctx, user.ULID, "auth.method_remove", "user", user.ULID, args)
	}
	s.opts.Notices.SignInChanged(ctx, user, id, s.oidcLabel(), false)
	return signedOut
}

// oidcLabel is the OIDC provider's name, "" when the server has none.
func (s *Server) oidcLabel() string {
	if m, ok := s.signInMethods().Get(methods.OIDC); ok {
		return m.Label()
	}
	return ""
}
