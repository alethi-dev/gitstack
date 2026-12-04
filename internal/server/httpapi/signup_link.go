package httpapi

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Adding a GitHub signup's account to an account the person has: a GitHub
// account no account signs in with comes back from GitHub as a pending
// signup (signup_confirm.go). Someone whose account signs in with a
// passkey or the OIDC provider would make a second account there, and
// their GitHub would then be taken. So the confirm page also offers "Add
// this GitHub to it": the person signs in to the account they have, by any
// method it holds, and the GitHub account becomes its GitHub sign-in, as
// Settings' Add GitHub makes it (linkGitHubSignIn).
//
// The pending signup carries the GitHub account across that sign-in. It is
// the confirm page's own entry: in memory, under the key in this browser's
// gs_signup cookie (HttpOnly, Path=/signup), gone at signup.PendingTTL from
// GitHub's callback, and taken by the link that spends it. The confirm
// page's POST marks it LinkChosen; GET /signup/link then shows the sign-in,
// the re-authentication for a browser signed in too long ago, or, for one
// signed in recently, a page naming both accounts. Only that page's POST,
// with the session's CSRF token, links: a GET never writes, so a planted
// gs_signup cookie and a link to the page add nothing. A link this browser
// did not choose, an expired one, a GitHub account another user took
// meanwhile, and an account with a different GitHub are refused.

// signupLinkPath is the sign-in that adds the pending GitHub account.
const signupLinkPath = "/signup/link"

// signupActionLink is the confirm form's action field that chooses the
// link over creating an account.
const signupActionLink = "link"

// signupActionSwitch is the link page's action field that signs this
// browser out, to sign in to another account.
const signupActionSwitch = "switch"

// signupLinkRefusal is the login page's code for an admission refusal
// after which the GitHub account may still go to an account the person
// has: the mode, the allowlist, the user cap or a dead invite refused a
// new account. "" for any other error, which ends the sign-in as before.
func signupLinkRefusal(err error) string {
	switch {
	case errors.Is(err, signup.ErrSignupClosed):
		return "signup_closed"
	case errors.Is(err, signup.ErrNotAllowed):
		return "not_allowed"
	case errors.Is(err, signup.ErrServerFull):
		return "server_full"
	case errors.Is(err, signup.ErrInviteInvalid):
		return "invite_invalid"
	}
	return ""
}

// loginRefusalWithLinkURL is the login page's refusal code, with
// link=1: the page then also offers adding the GitHub account to an
// account the person has (/signup/link), for the refused signup kept in
// this browser.
func loginRefusalWithLinkURL(code, next string) string {
	return loginErrorURL(code, next) + "&link=1"
}

// signupRefusedMessage is the link page's note for a signup that may not
// make an account, by its refusal code.
func signupRefusedMessage(code string) string {
	switch code {
	case "signup_closed":
		return "This server is not accepting new signups."
	case "not_allowed":
		return "Your GitHub account is not on this server's allowlist."
	case "server_full":
		return "This server is at capacity."
	case "invite_invalid":
		return "This invite link is invalid, already used, or expired."
	case "invite_required":
		return "Creating an account this way needs an invite."
	}
	return ""
}

// signupCanLink reports whether p's GitHub account can go to an account
// the person has: a GitHub signup, on a server that offers a way to sign
// in to an account without GitHub (one that signs in with GitHub has a
// GitHub account already).
func (s *Server) signupCanLink(p signup.Pending) bool {
	if p.OIDC != nil || p.GitHub.ID == 0 {
		return false
	}
	set := s.signInMethods()
	for _, name := range []string{methods.Passkey, methods.OIDC, methods.Dev} {
		if _, ok := set.Get(name); ok {
			return true
		}
	}
	return false
}

// chooseSignupLink is the confirm page's "Add this GitHub to it": the
// pending signup under key is marked for a link, and the browser goes to
// sign in to the account it is added to.
func (s *Server) chooseSignupLink(w http.ResponseWriter, r *http.Request, key string) {
	canLink := false
	// The same entry and expiry: choosing a link does not lengthen it.
	found, err := s.signups.Update(r.Context(), key, func(p *signup.Pending) {
		canLink = s.signupCanLink(*p)
		if canLink {
			p.LinkChosen = true
		}
	})
	switch {
	case err != nil:
		signupUnavailable(w, r, err)
	case !found:
		s.renderSignupConfirm(w, r, http.StatusGone, views.SignupConfirmData{Expired: true})
	case !canLink:
		http.Redirect(w, r, "/signup/confirm", http.StatusSeeOther)
	default:
		http.Redirect(w, r, signupLinkPath, http.StatusSeeOther)
	}
}

// pendingSignupLink is the browser's pending signup when it was marked for
// a link. Otherwise it has answered: the expired page, or back to the
// picker.
func (s *Server) pendingSignupLink(w http.ResponseWriter, r *http.Request) (signup.Pending, bool) {
	p, ok, err := s.pendingSignup(r)
	if err != nil {
		signupUnavailable(w, r, err)
		return signup.Pending{}, false
	}
	if !ok {
		s.renderSignupConfirm(w, r, http.StatusGone, views.SignupConfirmData{Expired: true})
		return signup.Pending{}, false
	}
	if !p.LinkChosen {
		http.Redirect(w, r, "/signup/confirm", http.StatusSeeOther)
		return signup.Pending{}, false
	}
	return p, true
}

// handleSignupLink serves GET /signup/link: the sign-in to the account the
// pending GitHub account is added to, the re-authentication for a browser
// signed in too long ago, then the page that names both accounts. It never
// links: that page's POST does (handleSignupLinkPost). Every sign-in on
// the page comes back here.
func (s *Server) handleSignupLink(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p, ok := s.pendingSignupLink(w, r)
	if !ok {
		return
	}
	_, sess, u, signedIn := s.cookieSession(r)
	if !signedIn {
		s.renderSignupLinkSignIn(w, r, p)
		return
	}
	if !mayAddMethod(sess, time.Now()) {
		// A browser signed in before the choice, too long ago: the
		// re-authentication page proves it is still this person, then
		// comes back.
		http.Redirect(w, r, reauthPageURL(signupLinkPath, ""), http.StatusSeeOther)
		return
	}
	d := views.SignupLinkConfirmData{GitHubLogin: p.GitHub.Login, AvatarURL: p.GitHub.AvatarURL, Handle: u.Handle, CSRF: sess.CSRFToken}
	if r.URL.Query().Get("err") == "csrf_invalid" {
		d.ErrMsg = "This page was out of date. Try again."
	}
	if u.GitHubID != 0 && u.GitHubID != p.GitHub.ID {
		// The POST would refuse it (github_account_other): say so now,
		// with no Add GitHub to click. Another account is still a click
		// away.
		d.Refused = true
		d.ErrMsg = "This account already has a GitHub account."
		if u.GitHubLogin != "" {
			d.ErrMsg = "This account already has a GitHub account, @" + u.GitHubLogin + "."
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = views.SignupLinkConfirmPage(d).Render(r.Context(), w)
}

// handleSignupLinkPost serves POST /signup/link, the link page's form: Add
// GitHub links the pending GitHub account to the signed-in account, and
// "Sign in as someone else" (action=switch) signs this browser out and
// goes back to the link's sign-in. The form carries the session's CSRF
// token as a field, checked here; the CSRF middleware leaves the path to
// it, as it does /auth/github/link.
func (s *Server) handleSignupLinkPost(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	sid, sess, u, ok := s.cookieSession(r)
	if !ok {
		http.Redirect(w, r, signupLinkPath, http.StatusSeeOther)
		return
	}
	got := r.PostFormValue("csrf")
	if sess.CSRFToken == "" || got == "" || subtle.ConstantTimeCompare([]byte(sess.CSRFToken), []byte(got)) != 1 {
		http.Redirect(w, r, signupLinkPath+"?err=csrf_invalid", http.StatusSeeOther)
		return
	}
	if r.PostFormValue("action") == signupActionSwitch {
		if err := s.sessions.Delete(r.Context(), sid); err != nil {
			log.ErrorContext(r.Context(), "signup link: sign out", "handle", u.Handle, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "sign out")
			return
		}
		setSessionCookie(w, r, "", -1)
		http.Redirect(w, r, signupLinkPath, http.StatusSeeOther)
		return
	}
	if _, ok := s.pendingSignupLink(w, r); !ok {
		return
	}
	if !mayAddMethod(sess, time.Now()) {
		http.Redirect(w, r, reauthPageURL(signupLinkPath, ""), http.StatusSeeOther)
		return
	}
	// Take: one request spends the link.
	p, ok, err := s.signups.Take(r.Context(), signupKey(r))
	if err != nil {
		signupUnavailable(w, r, err)
		return
	}
	if !ok || !p.LinkChosen {
		s.renderSignupConfirm(w, r, http.StatusGone, views.SignupConfirmData{Expired: true})
		return
	}
	s.setSignupCookie(w, r, "", -1)
	s.linkGitHubSignIn(w, r, u, sess, p.GitHub, "github_account_other", "signup_link")
}

// renderSignupLinkSignIn is the link's sign-in page: the GitHub account to
// add, and the server's ways in other than GitHub.
func (s *Server) renderSignupLinkSignIn(w http.ResponseWriter, r *http.Request, p signup.Pending) {
	set := s.signInMethods()
	d := views.SignupLinkData{
		GitHubLogin: p.GitHub.Login,
		AvatarURL:   p.GitHub.AvatarURL,
		Next:        url.QueryEscape(signupLinkPath),
	}
	if p.Refused != "" {
		// No account can be made here: the note says why, and the way
		// back is the login page's own refusal (the waitlist, for some).
		d.RefusedMsg = signupRefusedMessage(p.Refused)
		d.BackURL = loginRefusalWithLinkURL(p.Refused, p.Next)
	}
	if m, ok := set.Get(methods.OIDC); ok {
		d.OIDC = m.Label()
	}
	_, d.Passkeys = set.Get(methods.Passkey)
	_, d.DevAuth = set.Get(methods.Dev)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = views.SignupLinkPage(d).Render(r.Context(), w)
}
