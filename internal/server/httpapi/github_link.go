package httpapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// Linking GitHub sign-in (docs/design/2026-11-01-sign-in.md, "Linking and
// the last-method guard"): Settings, Sign-in methods posts to
// /auth/github/link with the session's CSRF token as a field, since the
// form leaves for GitHub; the session must have signed in recently. The
// round trip comes back through /auth/github/callback, which links the
// GitHub account GitHub vouched for to the signed-in account only when the
// browser is still that account's and still recent. Matching is by
// GitHub's account id, never by email. Refusals land on the settings
// section as ?sign_in_err=<code>: github_account_mismatch (another account
// than the connected one), github_account_taken (another user's),
// cancelled, reauth_wrong_account (the browser signed in as someone else
// while GitHub was out).

// signInSettingsPath is the settings section a link starts from and
// returns to.
const signInSettingsPath = "/settings#sign-in"

// signInSettingsErrURL is the section showing the refusal code.
func signInSettingsErrURL(code string) string {
	return "/settings?sign_in_err=" + url.QueryEscape(code) + "#sign-in"
}

// handleGitHubLink serves POST /auth/github/link: start linking GitHub
// sign-in to the session's user. The CSRF middleware and the auth
// middleware leave the path to it, as they do /auth/reauth: it checks the
// form's csrf field against the session it reads itself.
func (s *Server) handleGitHubLink(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	_, sess, u, ok := s.cookieSession(r)
	if !ok {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(signInSettingsPath), http.StatusSeeOther)
		return
	}
	got := r.PostFormValue("csrf")
	if sess.CSRFToken == "" || got == "" || subtle.ConstantTimeCompare([]byte(sess.CSRFToken), []byte(got)) != 1 {
		http.Redirect(w, r, signInSettingsErrURL("csrf_invalid"), http.StatusSeeOther)
		return
	}
	if s.oauthClient() == nil || s.ghStates == nil {
		writeErr(w, http.StatusServiceUnavailable, "github_oauth_disabled", "GitHub OAuth is not configured on this server.")
		return
	}
	if !mayAddMethod(sess, time.Now()) {
		http.Redirect(w, r, reauthPageURL(signInSettingsPath, ""), http.StatusSeeOther)
		return
	}
	// GitHub suggests the connected account, the only one that can link.
	authURL, err := s.startGitHubOAuth(w, r, githuboauth.Pending{Next: signInSettingsPath, LinkUser: u.ULID}, u.GitHubLogin)
	if err != nil {
		s.oauthStartFailed(w, err)
		return
	}
	http.Redirect(w, r, authURL, http.StatusSeeOther)
}

// finishGitHubLink ends a link GitHub came back from: the browser must
// still be the account it was started for, and still recently signed in;
// then the store links the account or refuses it.
func (s *Server) finishGitHubLink(w http.ResponseWriter, r *http.Request, link githuboauth.LinkResult) {
	_, sess, u, ok := s.cookieSession(r)
	if !ok {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(signInSettingsPath), http.StatusFound)
		return
	}
	if u.ULID != link.For {
		log.WarnContext(r.Context(), "github link: the browser signed in as another account",
			"handle", u.Handle, "for", link.For, "ip", clientIP(r))
		http.Redirect(w, r, signInSettingsErrURL("reauth_wrong_account"), http.StatusFound)
		return
	}
	if !mayAddMethod(sess, time.Now()) {
		http.Redirect(w, r, reauthPageURL(signInSettingsPath, ""), http.StatusFound)
		return
	}
	s.linkGitHubSignIn(w, r, u, sess, link.Account, "github_account_mismatch", "")
}

// linkGitHubSignIn makes gh the GitHub sign-in of u, whose browser session
// sess has passed mayAddMethod: the store's link and its checks
// (users.Store.LinkGitHub), the audit row, and the end of a recovery the
// link completes. It answers the browser: the settings section, or the
// section with the refusal code (mismatchCode when u has a different
// GitHub account, github_account_taken when another user holds gh). via,
// when set, names the path in the audit row (signup_link).
func (s *Server) linkGitHubSignIn(w http.ResponseWriter, r *http.Request, u *users.User, sess sessions.Session, gh users.GitHubProfile, mismatchCode, via string) {
	added, err := s.users.LinkGitHub(r.Context(), u.ULID, users.GitHubAccount{ID: gh.ID, Login: gh.Login, AvatarURL: gh.AvatarURL})
	switch {
	case errors.Is(err, users.ErrGitHubAccountMismatch):
		http.Redirect(w, r, signInSettingsErrURL(mismatchCode), http.StatusFound)
		return
	case errors.Is(err, users.ErrGitHubAccountTaken):
		http.Redirect(w, r, signInSettingsErrURL("github_account_taken"), http.StatusFound)
		return
	case err != nil:
		log.ErrorContext(r.Context(), "github link", "handle", u.Handle, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "link GitHub sign-in")
		return
	}
	// GitHub's sign-in already read the emails (githuboauth's GetUser), so
	// they are stored now rather than at the next GitHub sign-in.
	s.storeGitHubEmails(r.Context(), u.ULID, gh.ID, gh.Email, gh.VerifiedEmails)
	if added {
		// A link of the sign-in the account had already changes nothing
		// to audit.
		id := users.GitHubIdentity(gh.ID, gh.Login)
		args := map[string]any{"method": id.Method, "subject": id.Subject, "login": gh.Login}
		if via != "" {
			args["via"] = via
		}
		s.auditAuth(r.Context(), u.ULID, "auth.method_add", args)
		s.notices.SignInChanged(r.Context(), u, id, "", true)
		if sess.Recovery() {
			if err := s.completeRecovery(w, r, u, sess, id.Method); err != nil {
				log.ErrorContext(r.Context(), "github link: complete the recovery", "handle", u.Handle, "err", err)
				writeErr(w, http.StatusInternalServerError, "internal", "complete the recovery")
				return
			}
		}
	}
	http.Redirect(w, r, signInSettingsPath, http.StatusFound)
}

// storeGitHubEmails records the emails GitHub reported for the user's
// GitHub account githubID when it was linked or connected: the account
// email and the verified ones (users.Store.SetGitHubEmails). A failure is
// logged, not a failed link: the next GitHub sign-in writes them again.
func (s *Server) storeGitHubEmails(ctx context.Context, userULID string, githubID int64, email string, verified []string) {
	if email == "" && verified == nil {
		return
	}
	if err := s.users.SetGitHubEmails(ctx, userULID, githubID, email, verified); err != nil {
		log.WarnContext(ctx, "github link: store the emails", "user", userULID, "github_id", githubID, "err", err)
	}
}
