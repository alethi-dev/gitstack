package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/redact"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/nextpath"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/ui"
	"github.com/alethi-dev/gitstack/ui/cspnonce"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

func (s *Server) handleGitHubAppInstallStart(w http.ResponseWriter, r *http.Request) {
	if s.ghAppProvider == nil || s.ghAppStates == nil {
		writeErr(w, http.StatusServiceUnavailable, "github_app_disabled", "")
		return
	}
	user := ctxUser(r)
	if user == nil {
		s.deny(w, r)
		return
	}
	state, err := randomState()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "mint state")
		return
	}
	if !s.putGitHubAppState(w, r, state, githubapp.PendingInstall{
		UserULID:     user.ULID,
		Next:         nextpath.Safe(r.URL.Query().Get("next")),
		NotifyOpener: r.URL.Query().Get("notify_opener") == "1",
		ExpiresAt:    time.Now().Add(10 * time.Minute),
	}) {
		return
	}
	installURL, err := s.ghAppProvider.InstallURL(state)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "github_app_disabled", err.Error())
		return
	}
	http.Redirect(w, r, installURL, http.StatusFound)
}

func (s *Server) handleGitHubAppInstallCallback(w http.ResponseWriter, r *http.Request) {
	if s.ghAppProvider == nil || s.ghAppStates == nil {
		writeErr(w, http.StatusServiceUnavailable, "github_app_disabled", "")
		return
	}
	user := ctxUser(r)
	if user == nil {
		s.deny(w, r)
		return
	}
	pending, ok, err := s.ghAppStates.Take(r.Context(), r.URL.Query().Get("state"))
	if err != nil {
		gitHubAppStateUnavailable(w, r, err)
		return
	}
	if !ok || pending.UserULID != user.ULID {
		writeErr(w, http.StatusBadRequest, "github_app_state_invalid", "")
		return
	}
	// GitHub's setup redirect carries installation_id as a plain query
	// parameter, and anyone can edit it: the state above proves only that
	// this user started an install, not which one. Storing the id as given
	// would let any signed-in user claim another account's installation and
	// with it membership in that org's namespace. So the id is never trusted:
	// the installations recorded for the user are the ones GitHub lists for
	// the user's OWN token. Without a usable token, the user authorizes first
	// and the authorization callback runs the same discovery.
	fresh, ok := s.users.ByULID(r.Context(), user.ULID)
	if !ok {
		writeErr(w, http.StatusNotFound, "user_missing", "")
		return
	}
	token, insts, err := s.discoverUserInstallations(r.Context(), fresh)
	if errors.Is(err, githubapp.ErrUserAuthorizationRequired) {
		pending.ForInstall = true
		s.redirectToGitHubUserAuth(w, r, pending)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, "github_app_installation_unverified", err.Error())
		return
	}
	s.setUserInstallations(r.Context(), fresh.ULID, insts)
	s.syncConfirmedOrgMemberships(r.Context(), fresh.ULID, token, insts)
	if fresh, ok = s.users.ByULID(r.Context(), user.ULID); !ok {
		writeErr(w, http.StatusNotFound, "user_missing", "")
		return
	}
	// The query id still says which installation just changed, so pending
	// repo links get resolved through it, but only once GitHub listed it for
	// this user.
	if installationID, err := parseInt64Param(r.URL.Query().Get("installation_id")); err == nil && userInstallationListed(insts, installationID) {
		s.reconcileGitHubPendingLinks(r.Context(), fresh, installationID)
	}
	next := pending.Next
	if next == "" || next == "/dashboard" {
		next = "/" + url.PathEscape(fresh.Handle)
	}
	if pending.NotifyOpener {
		writeGitHubAppInstallCompletePage(w, cspnonce.FromContext(r.Context()), next)
		return
	}
	http.Redirect(w, r, next, http.StatusFound)
}

func (s *Server) handleGitHubAppUserStart(w http.ResponseWriter, r *http.Request) {
	if s.ghAppProvider == nil || s.ghAppStates == nil {
		writeErr(w, http.StatusServiceUnavailable, "github_app_disabled", "")
		return
	}
	user := ctxUser(r)
	if user == nil {
		s.deny(w, r)
		return
	}
	// A first connect adds GitHub sign-in too: re-authenticate first,
	// then come back here and go on to GitHub.
	if s.refuseStaleConnect(w, r, user, r.URL.RequestURI()) {
		return
	}
	state, err := randomState()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "mint state")
		return
	}
	if !s.putGitHubAppState(w, r, state, githubapp.PendingInstall{
		UserULID:     user.ULID,
		Next:         nextpath.Safe(r.URL.Query().Get("next")),
		NotifyOpener: r.URL.Query().Get("notify_opener") == "1",
		// for_install=1: the authorization stands in for an install the
		// opener is waiting on (the import card's membership check), so the
		// completion page reports an install.
		ForInstall: r.URL.Query().Get("for_install") == "1",
		ExpiresAt:  time.Now().Add(10 * time.Minute),
	}) {
		return
	}
	authURL, err := s.ghAppProvider.UserAuthURL(state)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "github_app_user_auth_disabled", err.Error())
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (s *Server) handleGitHubAppUserCallback(w http.ResponseWriter, r *http.Request) {
	if s.ghAppProvider == nil || s.ghAppStates == nil {
		writeErr(w, http.StatusServiceUnavailable, "github_app_disabled", "")
		return
	}
	user := ctxUser(r)
	if user == nil {
		s.deny(w, r)
		return
	}
	pending, ok, err := s.ghAppStates.Take(r.Context(), r.URL.Query().Get("state"))
	if err != nil {
		gitHubAppStateUnavailable(w, r, err)
		return
	}
	if !ok || pending.UserULID != user.ULID {
		writeErr(w, http.StatusBadRequest, "github_app_state_invalid", "")
		return
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		writeErr(w, http.StatusBadRequest, "github_app_user_code_missing", "")
		return
	}
	token, err := s.ghAppProvider.ExchangeUserCode(r.Context(), code)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "github_app_user_token", err.Error())
		return
	}
	// Record whose token this is before storing it. A token for another
	// GitHub account than the user's, or for one another user holds, is
	// dropped, and the user is told on the settings page.
	acct, err := s.ghAppProvider.AuthenticatedUser(r.Context(), token.AccessToken)
	switch {
	case errors.Is(err, githubapp.ErrNoUserAccount):
		// Local mode: one shared token, no account to record.
	case err != nil:
		writeErr(w, http.StatusBadGateway, "github_user_lookup", err.Error())
		return
	default:
		// The sign-in may have aged past the window while GitHub was out:
		// a connect that adds GitHub sign-in starts over after a fresh one.
		if s.refuseStaleConnect(w, r, user, gitHubAppUserStartURL(pending)) {
			return
		}
		refusal, added, err := s.connectGitHubAccount(r.Context(), user.ULID, acct)
		if err != nil {
			writeInternalErr(r.Context(), w, "store", err)
			return
		}
		if refusal != "" {
			http.Redirect(w, r, "/settings?err="+refusal+"#account", http.StatusFound)
			return
		}
		if added {
			id := users.GitHubIdentity(acct.ID, acct.Login)
			s.auditAuth(r.Context(), user.ULID, "auth.method_add", map[string]any{
				"method": id.Method, "subject": id.Subject, "login": acct.Login,
			})
			s.notices.SignInChanged(r.Context(), user, id, "", true)
			// A new GitHub sign-in: its emails now, with the token in
			// hand, rather than at its first sign-in.
			email, verified := s.gitHubAppUserEmails(r.Context(), token.AccessToken, acct)
			s.storeGitHubEmails(r.Context(), user.ULID, acct.ID, email, verified)
		}
	}
	if err := s.storeGitHubAppUserToken(r.Context(), user.ULID, token); err != nil {
		writeInternalErr(r.Context(), w, "store", err)
		return
	}
	if insts, err := s.ghAppProvider.ListUserInstallations(r.Context(), token.AccessToken); err == nil {
		s.setUserInstallations(r.Context(), user.ULID, insts)
		s.syncConfirmedOrgMemberships(r.Context(), user.ULID, token.AccessToken, insts)
	} else {
		log.WarnContext(r.Context(), "github user installations discovery", "err", err)
	}
	fresh, ok := s.users.ByULID(r.Context(), user.ULID)
	if !ok {
		writeErr(w, http.StatusNotFound, "user_missing", "")
		return
	}
	next := pending.Next
	if next == "" || next == "/dashboard" {
		next = "/" + url.PathEscape(fresh.Handle)
	}
	if pending.NotifyOpener {
		if pending.ForInstall {
			writeGitHubAppInstallCompletePage(w, cspnonce.FromContext(r.Context()), next)
			return
		}
		writeGitHubAppUserCompletePage(w, cspnonce.FromContext(r.Context()), next)
		return
	}
	http.Redirect(w, r, next, http.StatusFound)
}

// connectGitHubAccount records acct as the user's connected GitHub account.
// It answers a refusal code instead when the user already has another
// account (github_account_mismatch) or another user holds this one
// (github_account_taken); the store checks both in the write's own
// transaction. added reports that a first connect also added the account
// as the user's GitHub sign-in.
func (s *Server) connectGitHubAccount(ctx context.Context, userULID string, acct githubapp.UserAccount) (refusal string, added bool, err error) {
	added, err = s.users.SetGitHubAccount(ctx, userULID, users.GitHubAccount{
		ID: acct.ID, Login: acct.Login, AvatarURL: acct.AvatarURL,
	})
	switch {
	case errors.Is(err, users.ErrGitHubAccountMismatch):
		refusal = "github_account_mismatch"
	case errors.Is(err, users.ErrGitHubAccountTaken):
		refusal = "github_account_taken"
	case err != nil:
		return "", false, err
	}
	if refusal != "" {
		log.WarnContext(ctx, "github connect refused", "user", userULID, "code", refusal, "github_id", acct.ID)
		return refusal, false, nil
	}
	return "", added, nil
}

// gitHubAppUserEmails is what the GitHub App's user token says about
// acct's emails, read as a GitHub sign-in reads them (githuboauth's
// GetUser): every verified email, and the account email, the public one
// or else the primary verified one. A list GitHub will not give (the app
// lacks the Email addresses permission) leaves verified nil, so the
// stored list is kept, and is logged.
func (s *Server) gitHubAppUserEmails(ctx context.Context, token string, acct githubapp.UserAccount) (string, []string) {
	email := acct.Email
	list, err := s.ghAppProvider.UserEmails(ctx, token)
	if err != nil {
		log.WarnContext(ctx, "github connect: read /user/emails", "github_login", acct.Login, "err", err)
		return email, nil
	}
	verified := []string{}
	for _, e := range list {
		if !e.Verified {
			continue
		}
		verified = append(verified, e.Email)
		if email == "" && e.Primary {
			email = e.Email
		}
	}
	return email, verified
}

// refuseStaleConnect holds a Connect GitHub to the rule for adding a
// sign-in method. Connecting a first GitHub account also makes it the
// user's GitHub sign-in (users.Store.SetGitHubAccount), so it needs a
// recent sign-in as the Settings link does (mayAddMethod); connecting
// again, for an account the user has, adds nothing and needs none. A
// browser without one goes to the re-authentication page, back to back,
// and anything but a browser session is refused. It reports whether it
// answered.
func (s *Server) refuseStaleConnect(w http.ResponseWriter, r *http.Request, u *users.User, back string) bool {
	if u.GitHubID != 0 {
		return false
	}
	if via, _ := r.Context().Value(ctxKeyAuthVia).(string); via == "cookie" {
		if _, sess, _, ok := s.cookieSession(r); ok && mayAddMethod(sess, time.Now()) {
			return false
		}
		http.Redirect(w, r, reauthPageURL(back, ""), http.StatusFound)
		return true
	}
	writeErrDetails(w, http.StatusForbidden, codeReauthRequired, "Sign in again to connect GitHub.",
		map[string]any{"redirect": reauthPageURL(back, "")})
	return true
}

// gitHubAppUserStartURL is the Connect GitHub start that begins pending's
// round trip again, for a re-authentication to come back to.
func gitHubAppUserStartURL(pending githubapp.PendingInstall) string {
	q := url.Values{}
	if pending.Next != "" {
		q.Set("next", pending.Next)
	}
	if pending.NotifyOpener {
		q.Set("notify_opener", "1")
	}
	if pending.ForInstall {
		q.Set("for_install", "1")
	}
	if len(q) == 0 {
		return "/github/app/user/start"
	}
	return "/github/app/user/start?" + q.Encode()
}

// discoverUserInstallations lists the GitHub App installations GitHub shows
// to user's own user-to-server token. It is the only trustworthy source of
// "which installations may this user claim": every id it returns is one
// GitHub itself says the user can see. ErrUserAuthorizationRequired means
// there is no usable token (never authorized, or the refresh failed) and the
// caller should send the user through authorization.
//
// The token is returned too, for the org membership checks that follow.
func (s *Server) discoverUserInstallations(ctx context.Context, user *users.User) (string, []githubapp.UserInstallation, error) {
	token, err := s.githubUserToken(ctx, user)
	if err != nil {
		return "", nil, err
	}
	insts, err := s.ghAppProvider.ListUserInstallations(ctx, token)
	return token, insts, err
}

// githubUserToken is the user's GitHub App user-to-server token, refreshed
// if needed; local mode's fake GitHub takes any token.
func (s *Server) githubUserToken(ctx context.Context, user *users.User) (string, error) {
	if s.appMode() == "local" {
		return "local", nil
	}
	return s.githubAppUserAccessToken(ctx, user)
}

// syncConfirmedOrgMemberships adds the user to the org namespaces of the
// discovered installations whose org GitHub confirms they are an admin of.
// An org member here can read and write every org repo, so a plain member
// of the GitHub org, whom its base permission and teams may keep out of
// some repos there, is not added: an org owner or admin adds them by
// handle. Seeing an org's installation is not enough either: GitHub lists it
// to outside collaborators too. Fails closed: an org GitHub will not confirm
// (including when the app lacks the Members permission) adds no one.
//
// It then re-checks every other membership GitHub added for the user,
// including orgs whose installation the user no longer sees, against each
// org's roster read through the org's installation, and removes the ones
// GitHub definitely no longer confirms (recheckUserGitHubOrgMembers). The
// user's token only ever adds; the orgs it just confirmed are not
// re-checked.
func (s *Server) syncConfirmedOrgMemberships(ctx context.Context, userULID, token string, insts []githubapp.UserInstallation) {
	if s.orgNamespaces == nil || s.orgMembers == nil {
		return
	}
	admin, members, err := githubapp.ConfirmedOrgAdminInstallations(ctx, s.ghAppProvider, token, insts)
	if err != nil {
		log.WarnContext(ctx, "github org membership check", "user", userULID, "err", err)
	}
	if len(members) > 0 {
		log.InfoContext(ctx, "github org membership: not joining orgs the user is a plain member of", "user", userULID, "orgs", members)
	}
	s.syncOrgMemberships(ctx, userULID, admin)
	s.recheckUserGitHubOrgMembers(ctx, userULID, "sign_in", admin)
}

// redirectToGitHubUserAuth restarts pending as a user authorization: a new
// single-use state carrying the same destination, then GitHub's authorize
// page. The authorization callback stores the token and runs installation
// discovery.
func (s *Server) redirectToGitHubUserAuth(w http.ResponseWriter, r *http.Request, pending githubapp.PendingInstall) {
	if u := ctxUser(r); u != nil && s.refuseStaleConnect(w, r, u, gitHubAppUserStartURL(pending)) {
		return
	}
	state, err := randomState()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "mint state")
		return
	}
	pending.ExpiresAt = time.Now().Add(10 * time.Minute)
	if !s.putGitHubAppState(w, r, state, pending) {
		return
	}
	authURL, err := s.ghAppProvider.UserAuthURL(state)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "github_app_user_auth_disabled", err.Error())
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

func userInstallationListed(insts []githubapp.UserInstallation, id int64) bool {
	if id == 0 {
		return false
	}
	for _, in := range insts {
		if in.ID == id {
			return true
		}
	}
	return false
}

func (s *Server) storeGitHubAppUserToken(ctx context.Context, userULID string, token githubapp.UserToken) error {
	if token.AccessToken == "" {
		return githubapp.ErrUserAuthorizationRequired
	}
	accessToken, err := githubapp.SealSecret(s.token, token.AccessToken)
	if err != nil {
		return err
	}
	stored := users.GitHubAppTokens{
		AccessToken:          accessToken,
		AccessTokenExpiresAt: formatOptionalTime(token.AccessTokenExpiresAt),
	}
	if token.RefreshToken != "" {
		refreshToken, err := githubapp.SealSecret(s.token, token.RefreshToken)
		if err != nil {
			return err
		}
		stored.RefreshToken = refreshToken
		stored.RefreshTokenExpiresAt = formatOptionalTime(token.RefreshTokenExpiresAt)
	}
	return s.users.SetGitHubAppTokens(ctx, userULID, stored)
}

func formatOptionalTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (s *Server) reconcileGitHubPendingLinks(ctx context.Context, user *users.User, installationID int64) {
	if user == nil || s.ghAppProvider == nil || installationID == 0 {
		return
	}
	for _, rec := range s.repos.List(ctx) {
		if rec.OwnerULID != user.ULID || rec.GitHubLink.Owner == "" || rec.GitHubLink.Repo == "" || rec.GitHubLink.InstallationID != 0 {
			continue
		}
		info, err := s.ghAppProvider.FindRepo(ctx, []int64{installationID}, rec.GitHubLink.Owner, rec.GitHubLink.Repo)
		if err != nil {
			continue
		}
		if !rec.GitHubLink.PendingMatches(info.RepoID) {
			log.WarnContext(ctx, "github pending link: repository id changed", "repo", rec.QualifiedName(), "want", rec.GitHubLink.RepoID, "got", info.RepoID)
			continue
		}
		link := rec.GitHubLink
		link.Owner = info.Owner
		link.Repo = info.Name
		link.RepoID = info.RepoID
		link.InstallationID = info.InstallationID
		link.MirrorEnabled = true
		link.LastMirrorError = ""
		if err := s.repos.SetGitHubLink(ctx, rec.Namespace, rec.Name, link); err != nil {
			log.WarnContext(ctx, "github pending link", "repo", rec.QualifiedName(), "github_repo_id", link.RepoID, "err", err)
			continue
		}
		if s.mirror != nil {
			fresh, ok := s.repos.Get(ctx, rec.Namespace, rec.Name)
			if !ok {
				continue
			}
			// The same safe resync as gs repo resync-github: an existing
			// GitHub repo's branches are only overwritten where GitHub is
			// behind, never where it has history of its own.
			plan, err := s.mirror.PlanResync(ctx, *fresh, nil)
			if err != nil {
				log.WarnContext(ctx, "github mirror initial sync: plan failed", "repo", fresh.QualifiedName(), "err", err)
				continue
			}
			for _, sk := range plan.Skipped {
				log.InfoContext(ctx, "github mirror initial sync: branch differs on GitHub; left alone",
					"repo", fresh.QualifiedName(), "branch", sk.Branch, "github", sk.GitHub, "forge", sk.Forge)
			}
			_ = s.mirror.RunResync(ctx, *fresh, plan)
		}
	}
}

func writeGitHubAppInstallCompletePage(w http.ResponseWriter, nonce, next string) {
	writeGitHubAppCompletePage(w, nonce, next, "GitHub App updated", "GitStack is finishing the import in the original tab. This tab will close when the import succeeds.", "gitstack:github-app-installed", "Waiting for import")
}

func writeGitHubAppUserCompletePage(w http.ResponseWriter, nonce, next string) {
	writeGitHubAppCompletePage(w, nonce, next, "GitHub authorized", "GitStack can now create GitHub repositories for you. The original tab will continue automatically.", "gitstack:github-app-user-authorized", "Waiting for GitStack")
}

// writeGitHubAppCompletePage renders the popup page that notifies the opener
// (via postMessage) after a GitHub App install or user-auth. nonce is the
// request's CSP nonce: this is a full-page navigation the popup lands on, so
// its inline <script> must carry the nonce this same response's CSP header
// authorizes (script-src 'self' 'nonce-<n>'). Without it the browser blocks
// the script and the opener never learns to retry, so the import spins forever.
func writeGitHubAppCompletePage(w http.ResponseWriter, nonce, next, title, message, eventType, status string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	escapedNonce := html.EscapeString(nonce)
	escapedNext := html.EscapeString(next)
	escapedTitle := html.EscapeString(title)
	escapedMessage := html.EscapeString(message)
	escapedEventType := html.EscapeString(eventType)
	escapedStatus := html.EscapeString(status)
	body := `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="icon" type="image/svg+xml" href="/favicon.svg">
<title>` + escapedTitle + ` · gitstack</title>
<style>
@font-face{font-family:IBMPlexSans;src:url('` + ui.FontURL("IBMPlexSans-Regular.woff2") + `') format('woff2');font-weight:400}
@font-face{font-family:IBMPlexSans;src:url('` + ui.FontURL("IBMPlexSans-SemiBold.woff2") + `') format('woff2');font-weight:600}
@font-face{font-family:IBMPlexMono;src:url('` + ui.FontURL("IBMPlexMono-Regular.woff2") + `') format('woff2');font-weight:400}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;display:grid;place-items:center;padding:28px 16px;background:linear-gradient(90deg,rgba(255,255,255,.035) 1px,transparent 1px),linear-gradient(0deg,rgba(255,255,255,.027) 1px,transparent 1px),#0b0f14;background-size:34px 34px;color:#e6edf3;font:14px IBMPlexSans,system-ui,sans-serif}
main{width:min(100%,420px);padding:30px;border:1px solid #303a49;border-radius:6px;background:rgba(22,26,33,.95);box-shadow:inset 0 1px 0 rgba(255,255,255,.035),0 22px 80px rgba(0,0,0,.42)}
.mark{display:grid;place-items:center;width:66px;height:66px;margin:0 auto 20px;border:1px solid rgba(88,166,255,.34);border-radius:5px;background:rgba(88,166,255,.12)}
.mark img{width:42px;height:42px}
.kicker{display:block;margin-bottom:8px;color:#9fb4cc;font:11px IBMPlexMono,monospace;letter-spacing:.16em;text-align:center;text-transform:uppercase}
h1{margin:0;color:#f0f6fc;font-size:24px;line-height:1.2;text-align:center}
p{margin:14px 0 0;color:#9fb4cc;line-height:1.55;text-align:center}
.status{display:flex;align-items:center;justify-content:center;gap:9px;margin-top:18px;padding:10px 12px;border:1px solid rgba(88,166,255,.34);border-radius:4px;background:rgba(88,166,255,.08);color:#9ecbff;font:12px IBMPlexMono,monospace}
.spinner{width:14px;height:14px;border:2px solid rgba(88,166,255,.24);border-top-color:#58a6ff;border-radius:999px;animation:spin .72s linear infinite}
.actions{margin-top:20px;text-align:center}
a{display:inline-flex;align-items:center;justify-content:center;min-height:34px;padding:0 12px;border:1px solid rgba(88,166,255,.52);border-radius:4px;background:rgba(88,166,255,.1);color:#9ecbff;font:11px IBMPlexMono,monospace;letter-spacing:.1em;text-decoration:none;text-transform:uppercase}
a:hover{background:rgba(88,166,255,.16);color:#c5ddff}
@keyframes spin{to{transform:rotate(360deg)}}
</style>
</head>
<body>
<main>
<div class="mark"><img src="/favicon.svg" alt=""></div>
<span class="kicker">gitstack</span>
<h1>` + escapedTitle + `</h1>
<p>` + escapedMessage + `</p>
<div class="status"><span class="spinner" aria-hidden="true"></span><span>` + escapedStatus + `</span></div>
<div class="actions"><a href="` + escapedNext + `">Return to GitStack</a></div>
</main>
<script nonce="` + escapedNonce + `">
(function () {
	var message = { type: '` + escapedEventType + `' };
	try {
		if (window.opener) {
			window.opener.postMessage(message, '*');
		}
	} catch (_) {}
	window.addEventListener('message', function (event) {
		if (window.opener && event.source !== window.opener) return;
		if (event.data && event.data.type === 'gitstack:github-import-complete') {
			window.close();
		}
	});
})();
</script>
</body>
</html>`
	_, _ = w.Write([]byte(body))
}

func (s *Server) handleGitHubRepoImport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		GitHubOwner string `json:"github_owner"`
		GitHubRepo  string `json:"github_repo"`
		Namespace   string `json:"namespace,omitempty"`
		Name        string `json:"name,omitempty"`
		Visibility  string `json:"visibility,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	req.GitHubOwner = strings.TrimSpace(req.GitHubOwner)
	req.GitHubRepo = strings.TrimSpace(req.GitHubRepo)
	if req.GitHubOwner == "" || req.GitHubRepo == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "github_owner and github_repo required")
		return
	}
	caller := ctxUser(r)
	if req.Namespace != "" && req.Namespace != caller.Handle {
		writeErr(w, http.StatusBadRequest, "unsupported_import_override", "GitHub imports are created in your namespace")
		return
	}
	if req.Name != "" || req.Visibility != "" {
		writeErr(w, http.StatusBadRequest, "unsupported_import_override", "GitHub imports use the GitHub repository name and visibility")
		return
	}
	rec, err := s.ImportGitHubRepo(r.Context(), uiserver.GitHubImportRequest{
		Caller: caller, Owner: req.GitHubOwner, Repo: req.GitHubRepo,
	})
	if err != nil {
		writeGitHubRepoError(r.Context(), w, err)
		return
	}
	resp := map[string]any{
		"clone_url":      cloneURLFor(r, rec.Namespace, rec.Name),
		"default_branch": rec.DefaultBranch,
		"github_mirror":  githubMirrorResponse(rec.GitHubLink),
	}
	if warn := s.githubProtectionWarnings(r, rec.Namespace, rec.Name, rec.GitHubLink, rec.DefaultBranch); len(warn) > 0 {
		resp["warnings"] = warn
	}
	writeJSON(w, http.StatusOK, resp)
}

// ImportGitHubRepo imports the GitHub repository req.Owner/req.Repo for
// req.Caller. It is the one import behind both gs repo import
// (handleGitHubRepoImport) and the web import form (ui/server, wired through
// uiserver.Options), so every guard below holds on both: the web form used
// to carry its own copy that checked only the repo count. A refusal is a
// *uiserver.GitHubRepoError carrying the JSON envelope; each caller decides
// how it reads.
func (s *Server) ImportGitHubRepo(ctx context.Context, req uiserver.GitHubImportRequest) (registry.Repo, error) {
	if s.ghAppProvider == nil {
		return registry.Repo{}, githubRepoRefusalDetails(http.StatusServiceUnavailable, "github_app_disabled",
			"GitHub App access is not configured.", map[string]any{"install_url": "/github/install/start"})
	}
	// Low-disk read-only mode (#198): an import is the largest single write
	// the server performs, so refuse before any GitHub-side work.
	if !s.storageWritable() {
		return registry.Repo{}, storageReadOnlyRefusal()
	}
	// Shape-check the pair before any provider call: in local mode the
	// provider turns it into a filesystem path, and in github mode into API
	// and clone URL paths, so garbage is refused here rather than there (#260).
	if err := githubapp.ValidateRepoRef(req.Owner, req.Repo); err != nil {
		return registry.Repo{}, githubRepoRefusal(http.StatusBadRequest, "invalid_github_repo",
			"github_owner and github_repo must be a GitHub account and repository name")
	}
	caller := req.Caller
	ns := caller.Handle
	if req.OrgNamespace != "" {
		ns = req.OrgNamespace
	}
	owner, err := s.validateRepoCreateOwner(ctx, ns, caller)
	if err != nil {
		return registry.Repo{}, ownerRefusal(err)
	}
	// An account with no GitHub here at all (a passkey signup) has no
	// GitHub account for GitStack to ask about the repository with, so
	// every import would end at the access check below. Ask it to connect
	// GitHub instead. A site admin skips the access check, so needs none.
	if !caller.IsAdmin && caller.GitHubUnconnected() {
		return registry.Repo{}, githubRepoRefusalDetails(http.StatusForbidden, "github_app_user_auth_required",
			"Connect GitHub so GitStack can check you are an admin of the repository, then retry.",
			map[string]any{"auth_url": githubAppUserAuthBackURL(caller.Handle)})
	}
	// The importer's own GitHub access decides, before anything else is
	// read or said about the repository: the import makes them its admin
	// here (and an org import gives every org member write), so GitHub
	// must say they are its admin there. The app's installation token
	// reaches every repository of an installation, so it proves nothing
	// about the caller. Asking first, with the caller's token, also means a
	// repository they cannot see gets the same refusal as one that does not
	// exist, and nothing about its size or installation leaks. A site admin
	// keeps the operator's bypass.
	var access githubapp.UserRepo
	if !caller.IsAdmin {
		var refusal *uiserver.GitHubRepoError
		if access, refusal = s.importerRepoAccess(ctx, caller, req.Owner, req.Repo); refusal != nil {
			return registry.Repo{}, refusal
		}
	}
	info, err := s.ghAppProvider.FindRepo(ctx, caller.GitHubInstallations, req.Owner, req.Repo)
	if err != nil {
		switch {
		case errors.Is(err, githubapp.ErrDisabled):
			return registry.Repo{}, githubRepoRefusalDetails(http.StatusServiceUnavailable, "github_app_disabled",
				"GitHub App access is not configured.", map[string]any{"install_url": "/github/install/start"})
		case errors.Is(err, githubapp.ErrInstallationRequired):
			// Only reached once the caller showed they can see the
			// repository (a public one the app is not installed on), or by
			// a site admin, so naming the missing install leaks nothing.
			return registry.Repo{}, githubRepoRefusalDetails(http.StatusForbidden, "github_app_install_required",
				"Install the GitHub App on this repository, then retry.",
				map[string]any{"install_url": "/github/install/start"})
		case errors.Is(err, githubapp.ErrRepoNotFound):
			return registry.Repo{}, githubRepoUnreachable(req.Owner, req.Repo)
		default:
			return registry.Repo{}, githubRepoRefusal(http.StatusBadGateway, "github_repo_lookup", err.Error())
		}
	}
	// The repository the app found must be the one the caller's token was
	// asked about: a rename or delete-and-recreate between the two reads
	// could otherwise swap in a repository the caller never showed access to.
	if !caller.IsAdmin && info.RepoID != access.RepoID {
		return registry.Repo{}, githubRepoUnreachable(req.Owner, req.Repo)
	}
	// A GitHub repository mirrors one GitStack repo: webhooks find the repo
	// by the GitHub id. The registry refuses a second link too; asking here
	// refuses before anything is cloned.
	if _, linked := s.repos.ByGitHubRepoID(ctx, info.RepoID); linked && info.RepoID != 0 {
		return registry.Repo{}, githubRepoLinkedRefusal(info.Owner, info.Name)
	}
	if info.DefaultBranch == "" {
		info.DefaultBranch = "main"
	}
	if info.Visibility == "" {
		info.Visibility = registry.VisibilityPrivate
	}
	// Per-repo size cap (#197), checked against GitHub's own reported
	// repository size before any namespace/org work or clone: an obviously
	// oversized import is refused with zero bytes written to the shared data
	// volume. SizeKB is 0 when the provider doesn't report a size (e.g. local
	// mode) or GitHub rounds a tiny repo down to it; importBareRepo's checks
	// remain the authoritative backstop for those cases and for GitHub
	// under-reporting the true mirror size.
	//
	// OPERATOR CAP ONLY here, deliberately. The PLAN cap cannot be applied at
	// this point because an org import reassigns ns below, so the namespace
	// whose plan governs is not known yet; the plan-aware tightening of this
	// same reported size happens once ns is final, still before any clone.
	if repoOverReportedSize(info.SizeKB, s.cfg.Limits.MaxRepoBytes) {
		return registry.Repo{}, githubRepoRefusal(http.StatusRequestEntityTooLarge, "repo_too_large", fmt.Sprintf(
			"GitHub reports this repository as %s, which is over this server's repository size limit of %s",
			billing.FormatBytes(info.SizeKB*1024), billing.FormatBytes(s.cfg.Limits.MaxRepoBytes)))
	}
	// Free-space headroom, part two of the low-disk guard (#198): the entry
	// check above only proves the volume is not already below the mark. A
	// repo whose reported size alone would drive it below the mark must be
	// refused here, before a byte of it is cloned, not discovered at ENOSPC
	// with SQLite on the same volume (nothing but the operator freeing or
	// adding space can make it succeed, so no Retry-After).
	if !s.disk.canFit(info.SizeKB * 1024) {
		return registry.Repo{}, githubRepoRefusal(http.StatusInsufficientStorage, "insufficient_storage", fmt.Sprintf(
			"GitHub reports this repository as %s, which does not fit in the free space remaining on this server's data volume; ask the operator to free or add space",
			billing.FormatBytes(info.SizeKB*1024)))
	}
	switch {
	case req.OrgNamespace != "":
		// Importing into an EXISTING org namespace (the web form on an org's
		// page): restrict to repos GitHub reports as owned by this org, so a
		// manager can never pull an arbitrary owner's repos into the org's
		// namespace. validateRepoCreateOwner proved the org exists. The
		// owner is matched by GitHub id, not login: a login GitHub gave to
		// another account after a rename or a deletion is not this org.
		org, _ := s.orgNamespaces.ByHandle(ctx, ns)
		if !strings.EqualFold(info.Owner, org.GitHubOwner) {
			return registry.Repo{}, githubRepoRefusal(http.StatusForbidden, "github_owner_mismatch", fmt.Sprintf(
				"Only repositories owned by the %s GitHub organization can be imported here.", org.GitHubOwner))
		}
		if org.GitHubID == 0 {
			// An org from before GitStack recorded ids. Its manager here,
			// shown to be an admin of the repository there, links it when
			// the repository is reached through the installation the org
			// was created with.
			if err := namespace.LinkOrgGitHubID(ctx, s.orgNamespaces, org.Handle, info.OwnerID, info.InstallationID, caller.IsAdmin); err != nil {
				return registry.Repo{}, githubRepoFailure("org_github_link", err)
			}
			if linked, ok := s.orgNamespaces.ByHandle(ctx, ns); ok {
				org = linked
			}
		}
		if err := namespace.MatchOrgGitHubID(org, info.OwnerID); err != nil {
			return registry.Repo{}, orgGitHubRefusal(org.Handle, info.Owner, err)
		}
	case !githubOwnerMatchesCaller(info.Owner, info.OwnerID, caller):
		// Org import: when the resolved repo owner is not the caller's own
		// GitHub login, redirect the import into the org namespace. The caller
		// must be a member of the org on GitHub; importerRepoAccess already
		// proved, with their own token, that they are an admin of the repo.
		org, refusal := s.importOrgNamespace(ctx, caller, info)
		if refusal != nil {
			return registry.Repo{}, refusal
		}
		ns = org
	}
	// Persist the installation only after the org-membership gate, so a
	// rejected non-member import cannot poison the caller's installation list
	// (FindRepo can resolve an org installation via its app-wide fallback
	// for a caller who holds none of their own).
	s.rememberGitHubInstallation(ctx, caller.ULID, info.InstallationID)
	name := info.Name
	if name == "" {
		name = req.Repo
	}
	if !registry.ValidName(name) {
		return registry.Repo{}, githubRepoRefusal(http.StatusBadRequest, "invalid_repo_name", "GitHub repository name is not supported by GitStack")
	}
	if _, exists := s.repos.Get(ctx, ns, name); exists {
		return registry.Repo{}, githubRepoRefusal(http.StatusConflict, "already_exists", ns+"/"+name)
	}
	link := registry.GitHubLink{
		Owner: info.Owner, Repo: info.Name, RepoID: info.RepoID,
		InstallationID: info.InstallationID, MirrorEnabled: true,
	}
	id, err := registry.NewID()
	if err != nil {
		return registry.Repo{}, githubRepoFailure("repo_id", err)
	}
	rec := registry.Repo{
		ID: id, Namespace: ns, Name: name, OwnerULID: owner.ULID,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Visibility: info.Visibility, DefaultBranch: info.DefaultBranch, GitHubLink: link,
	}
	if s.repoQuotaExceeded(ctx, ns) {
		return registry.Repo{}, planRequiredRefusal(ns, plans.FeatureRepoLimit, repoLimitMsg)
	}
	if rec.Visibility == registry.VisibilityPrivate {
		if refusal := s.trialCreateRefusal(ctx, ns, caller, trialKeepImport); refusal != nil {
			return registry.Repo{}, refusal
		}
	}
	// STORAGE QUOTAS ON THE IMPORT PATH (#215). ns is final here (an org
	// import reassigned it above), so this is the first point at which the
	// governing plan is known, and it is still before any clone.
	//
	// Import is the widest ingress the server has, and it was the one write
	// path the storage quotas did not cover: the push, pull and materialize
	// paths all call receivePackCap, while this one was bounded by the
	// operator cap alone. Since GITSTACK_MAX_REPO_BYTES ships unset (0 =
	// unlimited), that meant a Free namespace with plan enforcement on could
	// import an arbitrarily large repository, bypassing both the 1 GiB
	// per-repo cap and the 2 GiB pool, and only discover it on the next push.
	adminBypass := caller.IsAdmin
	importCeiling := s.effectiveImportCap(ctx, ns, adminBypass)
	if reported := info.SizeKB * 1024; repoOverReportedSize(info.SizeKB, importCeiling.bytes) {
		return registry.Repo{}, githubRepoRefusal(http.StatusRequestEntityTooLarge, "repo_too_large",
			importCeiling.tooLargeReported(reported).Error())
	}
	// The POOL pre-check. No per-repo ceiling can catch this case: a repo
	// comfortably under the per-repo cap can still be the one that pushes the
	// namespace past its pool. Skipped when GitHub reported no size, since
	// there is nothing to add.
	if msg, over := s.importOverNamespacePool(ctx, ns, info.SizeKB*1024, adminBypass); over {
		return registry.Repo{}, githubRepoRefusal(http.StatusRequestEntityTooLarge, "namespace_storage_exhausted", msg)
	}
	// Admission gate (#199): the full clone --mirror below is the heaviest
	// git subprocess the server spawns, so it runs inside the bounded
	// create/import pool. Acquired after the GitHub-side lookups so API
	// latency never holds a slot.
	releaseSlot, refusal := s.admitCreateImport(ctx, ns, name, userPrincipal(caller.ULID))
	if refusal != nil {
		return registry.Repo{}, refusal
	}
	defer releaseSlot()
	// The git side clones under the effective per-repo cap, killing the
	// clone the moment it passes it (#197) or the volume drops below its
	// free-space mark (#198), and leaves nothing behind when it fails. It
	// also points HEAD at GitHub's default branch and installs the hooks.
	repoID := rec.RepoID()
	if _, err := s.lifecycle.ImportRepo(ctx, gitserver.ImportRepoRequest{
		Repo:          repoID,
		Remote:        gitserver.Remote{URL: info.CloneURL, Enabled: true},
		DefaultBranch: info.DefaultBranch,
		MaxBytes:      importCeiling.bytes,
		StopOnLowDisk: true,
	}); err != nil {
		var tooLarge *gitserver.RepoTooLargeError
		var step *gitserver.StepError
		switch {
		case errors.As(err, &tooLarge):
			// Same cap the push path enforces (#197): an import must not be
			// able to blow the limit a push respects.
			return registry.Repo{}, githubRepoRefusal(http.StatusRequestEntityTooLarge, "repo_too_large",
				importCeiling.tooLarge(tooLarge.Size).Error())
		case errors.Is(err, gitserver.ErrLowDisk):
			// Same posture as the entry gate (#198): the volume crossed the
			// low-water mark while the clone ran, and the partial clone has
			// been removed.
			return registry.Repo{}, githubRepoRefusal(http.StatusServiceUnavailable, "storage_readonly", errImportAbortedLowDisk.Error())
		case errors.As(err, &step):
			return registry.Repo{}, githubRepoFailure(step.Step, step.Err)
		default:
			return registry.Repo{}, githubRepoRefusal(http.StatusBadGateway, "github_import", err.Error())
		}
	}
	// Until the row is ours, the clone is the only thing to undo: a failed
	// Create means another request registered the name first, and its row
	// and folder (under its own id) are not this request's to delete.
	created := false
	defer func() {
		if !created {
			_ = s.lifecycle.DeleteRepo(context.Background(), repoID)
		}
	}()
	if err := s.repos.Create(ctx, rec); err != nil {
		if errors.Is(err, registry.ErrGitHubRepoLinked) {
			return registry.Repo{}, githubRepoLinkedRefusal(info.Owner, info.Name)
		}
		return registry.Repo{}, githubRepoRefusal(http.StatusConflict, "already_exists", err.Error())
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		return registry.Repo{}, githubRepoFailure("path", err)
	}
	// The import just added a repository's worth of bytes to the namespace.
	// Without this the pool gate on the very next push still serves the
	// pre-import rollup, so the imported bytes are invisible for a full
	// storage.TTL — the same direction of staleness the delete path fixes,
	// only here it UNDER-counts and wrongly allows.
	s.storageCounter().Invalidate(ns, name)
	created = true
	if s.ghPoller != nil && !req.DeferBackfill {
		s.ghPoller.EnqueueBackfill(ctx, rec)
	}
	// Count the imported history's commits for the chart's Commits mode.
	s.kickCommitIndex(&rec)
	return rec, nil
}

// importerRepoAccess asks GitHub, with caller's own token, what caller may
// do in owner/repo, and refuses unless they are its admin. Every way the
// token can fail to reach the repository (it does not exist, the caller
// cannot see it, the app is not installed on it) is the one
// githubRepoUnreachable refusal.
func (s *Server) importerRepoAccess(ctx context.Context, caller *users.User, owner, repo string) (githubapp.UserRepo, *uiserver.GitHubRepoError) {
	fresh, ok := s.users.ByULID(ctx, caller.ULID)
	if !ok {
		return githubapp.UserRepo{}, githubRepoFailure("user_missing", users.ErrNotFound)
	}
	token, err := s.githubUserToken(ctx, fresh)
	var access githubapp.UserRepo
	if err == nil {
		access, err = s.ghAppProvider.UserRepo(ctx, token, owner, repo)
	}
	var sso *githubapp.OrgSSORequiredError
	switch {
	case err == nil && access.Permissions.Admin:
		return access, nil
	case err == nil:
		return githubapp.UserRepo{}, githubRepoRefusal(http.StatusForbidden, "github_repo_admin_required", fmt.Sprintf(
			"You need admin access to %s/%s on GitHub to import it. Ask an admin of the repository to import it, or to make you an admin.", access.Owner, access.Name))
	case githubNeedsReconnect(err):
		return githubapp.UserRepo{}, githubRepoRefusalDetails(http.StatusForbidden, "github_app_user_auth_required",
			caller.GitHubConnectVerb()+" GitHub so GitStack can check you are an admin of the repository, then retry.",
			map[string]any{"auth_url": githubAppUserAuthBackURL(caller.Handle)})
	case errors.Is(err, githubapp.ErrRepoNotFound), errors.Is(err, githubapp.ErrInvalidRepoName):
		return githubapp.UserRepo{}, githubRepoUnreachable(owner, repo)
	case errors.As(err, &sso):
		return githubapp.UserRepo{}, githubRepoRefusalDetails(http.StatusForbidden, "github_sso_required", fmt.Sprintf(
			"%s uses SAML single sign-on. Authorize SSO for GitStack on GitHub, then retry.", sso.Org),
			map[string]any{"sso_url": sso.URL})
	case errors.Is(err, githubapp.ErrDisabled):
		return githubapp.UserRepo{}, githubRepoRefusalDetails(http.StatusServiceUnavailable, "github_app_disabled",
			"GitHub App access is not configured.", map[string]any{"install_url": "/github/install/start"})
	default:
		return githubapp.UserRepo{}, githubRepoRefusal(http.StatusBadGateway, "github_repo_lookup", err.Error())
	}
}

// githubRepoUnreachable is the one refusal for a repository the importer
// cannot reach: it does not exist, their GitHub account cannot see it, or
// the app is not installed on it. GitHub answers all three the same to the
// caller's token, so GitStack says one thing for them, which tells someone
// probing names nothing.
func githubRepoUnreachable(owner, repo string) *uiserver.GitHubRepoError {
	return githubRepoRefusalDetails(http.StatusNotFound, "github_repo_not_found", fmt.Sprintf(
		"GitStack can't reach %s/%s on GitHub. Check the name, that your GitHub account can see the repository, and that the GitStack App is installed on it.", owner, repo),
		map[string]any{"install_url": "/github/install/start"})
}

// importOrgNamespace resolves the org namespace an import of an org-owned
// repository lands in, creating it (with the caller as owner) when it does
// not exist yet. The caller must be a GitHub-confirmed member of the org;
// to create it, GitHub must confirm they are an admin of it, since its
// creator becomes its owner here; and for an org that already existed, they
// must be a GitStack member of it (an admin of the GitHub org joins on
// import; an org owner adds a plain member).
func (s *Server) importOrgNamespace(ctx context.Context, caller *users.User, info githubapp.RepoInfo) (string, *uiserver.GitHubRepoError) {
	// Verify membership BEFORE creating the namespace so a non-member (who
	// can reach the repo only via FindRepo's app-wide installation fallback)
	// cannot create an orphan org namespace. info.InstallationID is the
	// installation FindRepo resolved for this repo; a member has it in their
	// connected installations. Holding it is not enough on its own: GitHub
	// shows an org's installation to outside collaborators too, and creating
	// the org namespace makes the caller its owner, so GitHub must also
	// confirm the membership.
	if !caller.IsAdmin && !containsInt64(caller.GitHubInstallations, info.InstallationID) {
		return "", githubRepoRefusal(http.StatusForbidden, "github_owner_mismatch", "You are not a member of this GitHub organization.")
	}
	// The org's GitHub id: GitHub's membership answer names it for the
	// caller's own token; it must agree with the repository's owner.
	githubID := info.OwnerID
	mayLink := caller.IsAdmin
	// githubOrgAdmin: GitHub confirms the caller is an admin of the org,
	// the only GitHub role that joins an existing org on import.
	githubOrgAdmin := false
	if !caller.IsAdmin {
		membership, err := s.confirmGitHubOrgMember(ctx, caller, info.Owner)
		// An answer short of a confirmed admin re-checks a membership
		// GitHub added before, against the org's roster read through the
		// installation the org was made with (never by this login, which
		// another GitHub org may hold now): someone who left the org, or is
		// no longer an admin of it, loses it here and is refused below as a
		// non-member.
		if err != nil || !membership.Admin() {
			if row, ok := s.orgMembers.Get(ctx, strings.ToLower(info.Owner), caller.ULID); ok && row.Source == registry.OrgMemberSourceGitHub {
				if rerr := s.recheckGitHubOrgMembers(ctx, caller.ULID, []registry.OrgMember{*row}, "import"); rerr != nil {
					return "", githubRepoFailure("org_member_sync", rerr)
				}
			}
		}
		switch {
		case errors.Is(err, githubapp.ErrUserAuthorizationRequired):
			return "", githubRepoRefusalDetails(http.StatusForbidden, "github_app_user_auth_required",
				caller.GitHubConnectVerb()+" GitHub so GitStack can confirm your organization membership, then retry.",
				map[string]any{"auth_url": githubAppUserAuthBackURL(caller.Handle)})
		case err != nil:
			return "", githubRepoRefusal(http.StatusForbidden, "github_owner_mismatch", "GitHub does not confirm you are a member of this GitHub organization.")
		}
		// A new org's creator becomes its owner, so only an admin of the
		// org on GitHub may create it. A plain member waits for one, and
		// for an org owner to add them. The check and EnsureOrg are not
		// one step: if an admin creates the org in between, EnsureOrg
		// finds it, and a plain member is refused below as a non-member.
		if _, exists := s.orgNamespaces.ByHandle(ctx, strings.ToLower(info.Owner)); !exists && !membership.Admin() {
			return "", githubRepoRefusal(http.StatusForbidden, "github_org_admin_required", fmt.Sprintf(
				"%s isn't on GitStack yet, and only an admin of the organization on GitHub can add it. Ask an admin of %s to create it on GitStack and add you, then import again.", info.Owner, info.Owner))
		}
		if membership.OrgID != 0 {
			if githubID != 0 && githubID != membership.OrgID {
				return "", orgGitHubRefusal(strings.ToLower(info.Owner), info.Owner, namespace.ErrOrgGitHubMismatch)
			}
			githubID = membership.OrgID
		}
		githubOrgAdmin = membership.Admin()
		mayLink = githubOrgAdmin
	}
	// An org from before GitStack recorded ids is tied to the GitHub
	// account holding its login now only by an admin of that account,
	// reaching it through the installation the org was created with; a
	// plain member is refused below until one does.
	if mayLink {
		if err := namespace.LinkOrgGitHubID(ctx, s.orgNamespaces, info.Owner, githubID, info.InstallationID, caller.IsAdmin); err != nil {
			return "", githubRepoFailure("org_github_link", err)
		}
	}
	org, oerr := namespace.EnsureOrg(ctx, s.orgNamespaces, s.orgMembers, s.users, s.repos, info.Owner, info.OwnerAvatarURL, githubID, info.InstallationID, caller.ULID)
	if oerr != nil {
		// Naming problems are the client's; store failures (e.g. a failed
		// owner seed) are server faults and must not masquerade as a
		// permanent naming conflict. GitHub allows org logins like "api"
		// or "settings" that GitStack reserves as route segments, so a
		// namespace-validation rejection is a legitimate 4xx, not a 500
		// (mirrors validateRepoCreateOwner).
		switch {
		case errors.Is(oerr, namespace.ErrOrgGitHubMismatch), errors.Is(oerr, namespace.ErrOrgGitHubUnrecorded):
			return "", orgGitHubRefusal(strings.ToLower(info.Owner), info.Owner, oerr)
		case errors.Is(oerr, namespace.ErrHandleCollision):
			return "", githubRepoRefusal(http.StatusConflict, "org_handle_collision", oerr.Error())
		case errors.Is(oerr, namespace.ErrNamespaceOccupied):
			return "", githubRepoRefusal(http.StatusConflict, "org_namespace_occupied", fmt.Sprintf("GitHub org name %q matches a GitStack namespace that still holds repos from a deleted account; ask the operator to delete or move them first", info.Owner))
		case errors.Is(oerr, registry.ErrReservedNamespace):
			return "", githubRepoRefusal(http.StatusBadRequest, "invalid_namespace", fmt.Sprintf("GitHub org name %q is reserved by GitStack and cannot be used as a namespace", info.Owner))
		case errors.Is(oerr, registry.ErrInvalidNS):
			return "", githubRepoRefusal(http.StatusBadRequest, "invalid_namespace", fmt.Sprintf("GitHub org name %q is not a valid GitStack namespace", info.Owner))
		default:
			return "", githubRepoFailure("ensure_org", oerr)
		}
	}
	// A new org seeded the caller as its owner. For an org that already
	// existed, an admin of the GitHub org joins it here, unless an owner
	// removed them or the org is at its member cap. A plain member of the GitHub org does
	// not: membership here is write on every org repo, which the GitHub
	// org's base permission and teams may not give them. Either way nobody
	// imports into an org they do not belong to.
	if !caller.IsAdmin {
		if githubOrgAdmin {
			if err := namespace.SyncOrgMember(ctx, s.orgMembers, org.Handle, caller.ULID, func(h string) bool { return s.seatQuotaExceeded(ctx, h) }); err != nil {
				return "", githubRepoFailure("org_member_sync", err)
			}
		}
		if _, member := s.orgMembers.Get(ctx, org.Handle, caller.ULID); !member {
			return "", githubRepoRefusal(http.StatusForbidden, "org_membership_required", fmt.Sprintf(
				"You are not a member of the %s organization on GitStack. Ask an org owner to add you.", org.Handle))
		}
	}
	return org.Handle, nil
}

// orgGitHubRefusal is the refusal for an import into the GitStack org
// handle when the GitHub org now named login is not the one it was made for
// (namespace.ErrOrgGitHubMismatch), or when the org has no GitHub id on
// record and the caller may not link it (namespace.ErrOrgGitHubUnrecorded).
func orgGitHubRefusal(handle, login string, err error) *uiserver.GitHubRepoError {
	if errors.Is(err, namespace.ErrOrgGitHubUnrecorded) {
		return githubRepoRefusal(http.StatusForbidden, "org_github_unlinked", fmt.Sprintf(
			"The %s organization on GitStack isn't linked to a GitHub organization yet. An admin of %s on GitHub links it by importing one of its repositories through the GitStack App installation it was created with; if that fails, ask the server operator.", handle, login))
	}
	return githubRepoRefusal(http.StatusForbidden, "org_github_mismatch", fmt.Sprintf(
		"The %s organization on GitStack belongs to a different GitHub account than the one now named %s, so its repositories can't be imported there. Ask the server operator if the GitHub organization was renamed.", handle, login))
}

// githubRepoLinkedRefusal refuses linking owner/repo on GitHub to a repo
// when another GitStack repo is linked to it already
// (registry.ErrGitHubRepoLinked). It names no GitStack repo: the other one
// may be one the caller can't read.
func githubRepoLinkedRefusal(owner, repo string) *uiserver.GitHubRepoError {
	return githubRepoRefusal(http.StatusConflict, "github_repo_linked", fmt.Sprintf(
		"%s/%s on GitHub is already linked to another GitStack repository. A GitHub repository can be linked to one GitStack repository only.", owner, repo))
}

// githubRepoRefusal is a GitHub import or create refused with the given
// JSON envelope.
func githubRepoRefusal(status int, code, msg string) *uiserver.GitHubRepoError {
	return &uiserver.GitHubRepoError{Status: status, Code: code, Message: msg}
}

// githubRepoRefusalDetails is githubRepoRefusal with envelope details.
func githubRepoRefusalDetails(status int, code, msg string, details map[string]any) *uiserver.GitHubRepoError {
	return &uiserver.GitHubRepoError{Status: status, Code: code, Message: msg, Details: details}
}

// githubRepoFailure is an internal fault: the envelope says only "internal
// error" under code, and err is logged when it is written.
func githubRepoFailure(code string, err error) *uiserver.GitHubRepoError {
	return &uiserver.GitHubRepoError{Status: http.StatusInternalServerError, Code: code, Message: "internal error", Err: err}
}

// ownerRefusal maps a validateRepoCreateOwner error onto the envelope its
// handlers have always written.
func ownerRefusal(err error) *uiserver.GitHubRepoError {
	if status := ownerErrStatus(err); status != http.StatusInternalServerError {
		return githubRepoRefusal(status, ownerErrCode(err), err.Error())
	}
	return githubRepoFailure(ownerErrCode(err), err)
}

// writeGitHubRepoError writes an ImportGitHubRepo or CreateGitHubRepo
// failure as the JSON error envelope.
func writeGitHubRepoError(ctx context.Context, w http.ResponseWriter, err error) {
	var e *uiserver.GitHubRepoError
	if !errors.As(err, &e) {
		writeInternalErr(ctx, w, "internal", err)
		return
	}
	if e.Status == http.StatusInternalServerError {
		writeInternalErr(ctx, w, e.Code, e.Err)
		return
	}
	if e.RetryAfter != "" {
		w.Header().Set("Retry-After", e.RetryAfter)
	}
	writeErrDetails(w, e.Status, e.Code, e.Message, e.Details)
}

// githubProtectionTimeout bounds the branch protection read a link response
// waits for; a slow GitHub costs the warning, never the import.
const githubProtectionTimeout = 5 * time.Second

// githubProtectionWarnings reads GitHub's rules on the newly linked repo's
// base branch and, when they would refuse GitStack's pushes, says so and
// where the details live (#297). Best-effort: a failed read warns nothing.
func (s *Server) githubProtectionWarnings(r *http.Request, ns, name string, link registry.GitHubLink, branch string) []string {
	if s.ghAppProvider == nil || !link.Configured() || !link.MirrorEnabled || branch == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), githubProtectionTimeout)
	defer cancel()
	bp, err := s.ghAppProvider.BranchProtection(ctx, link, branch)
	if err != nil {
		log.WarnContext(r.Context(), "github branch protection read", "repo", ns+"/"+name, "err", err)
		return nil
	}
	warn := bp.Warning()
	if warn == "" {
		return nil
	}
	return []string{warn + " Details: " + strings.TrimSuffix(cloneURLFor(r, ns, name), ".git") + "/settings#github"}
}

func (s *Server) handleGitHubRepoCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Namespace   string `json:"namespace"`
		Name        string `json:"name"`
		GitHubOwner string `json:"github_owner,omitempty"`
		Visibility  string `json:"visibility,omitempty"`
		// FirstReview starts the repo's review numbers there (R5000).
		FirstReview int `json:"first_review,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	req.Namespace = strings.TrimSpace(req.Namespace)
	req.Name = strings.TrimSpace(req.Name)
	req.GitHubOwner = strings.TrimSpace(req.GitHubOwner)
	if req.Namespace == "" || req.Name == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "namespace and name required")
		return
	}
	rec, pendingInstall, err := s.CreateGitHubRepo(r.Context(), uiserver.GitHubCreateRequest{
		Caller: ctxUser(r), Namespace: req.Namespace, Name: req.Name,
		GitHubOwner: req.GitHubOwner, Visibility: req.Visibility,
		FirstReview: req.FirstReview,
	})
	if err != nil {
		writeGitHubRepoError(r.Context(), w, err)
		return
	}
	resp := map[string]any{
		"clone_url":      cloneURLFor(r, rec.Namespace, rec.Name),
		"default_branch": rec.BaseBranch(),
		"github_mirror":  githubMirrorResponse(rec.GitHubLink),
	}
	if pendingInstall {
		resp["install_url"] = githubInstallBackURL(rec.Namespace)
	} else if warn := s.githubProtectionWarnings(r, rec.Namespace, rec.Name, rec.GitHubLink, rec.BaseBranch()); len(warn) > 0 {
		// A fresh GitHub repo can still inherit an organization ruleset.
		resp["warnings"] = warn
	}
	writeJSON(w, http.StatusOK, resp)
}

// CreateGitHubRepo creates the GitHub repository req.GitHubOwner/req.Name
// and the GitStack repo req.Namespace/req.Name mirroring it, for req.Caller.
// Like ImportGitHubRepo it is the one create behind both gs (handleGitHub-
// RepoCreate) and the web create form, which used to carry its own copy
// outside the create/import admission pool. pendingInstall reports that
// mirroring waits on the GitHub App being installed on the new repository.
// A refusal is a *uiserver.GitHubRepoError.
func (s *Server) CreateGitHubRepo(ctx context.Context, req uiserver.GitHubCreateRequest) (rec registry.Repo, pendingInstall bool, err error) {
	if s.ghAppProvider == nil {
		return registry.Repo{}, false, githubRepoRefusalDetails(http.StatusServiceUnavailable, "github_app_disabled", "GitHub App access is not configured.",
			map[string]any{"auth_url": "/github/app/user/start", "install_url": "/github/install/start"})
	}
	caller := req.Caller
	owner, err := s.validateRepoCreateOwner(ctx, req.Namespace, caller)
	if err != nil {
		return registry.Repo{}, false, ownerRefusal(err)
	}
	if !registry.ValidName(req.Name) {
		return registry.Repo{}, false, githubRepoRefusal(http.StatusBadRequest, "invalid_repo_name", "Repository name can use letters, numbers, underscores, and hyphens.")
	}
	if !validFirstReview(req.FirstReview) && req.FirstReview != 0 {
		return registry.Repo{}, false, githubRepoRefusal(http.StatusBadRequest, "invalid_first_review", firstReviewRange)
	}
	if _, exists := s.repos.Get(ctx, req.Namespace, req.Name); exists {
		return registry.Repo{}, false, githubRepoRefusal(http.StatusConflict, "already_exists", req.Namespace+"/"+req.Name)
	}
	// Gate before any GitHub-side work so a rejected create doesn't orphan a repo
	// on GitHub.
	if s.repoQuotaExceeded(ctx, req.Namespace) {
		return registry.Repo{}, false, planRequiredRefusal(req.Namespace, plans.FeatureRepoLimit, repoLimitMsg)
	}
	visibility := registry.VisibilityPrivate
	if req.Visibility != "" {
		visibility = registry.Visibility(req.Visibility)
		if !registry.ValidVisibility(visibility) {
			return registry.Repo{}, false, githubRepoRefusal(http.StatusBadRequest, "invalid_visibility", "visibility must be 'public' or 'private'")
		}
	}
	if visibility == registry.VisibilityPrivate {
		if refusal := s.trialCreateRefusal(ctx, req.Namespace, caller, trialKeepCreate); refusal != nil {
			return registry.Repo{}, false, refusal
		}
	}
	ghOwner, refusal := s.githubCreateOwner(ctx, req.Namespace, req.GitHubOwner, caller, nil)
	if refusal != nil {
		return registry.Repo{}, false, refusal
	}
	accessToken, refusal := s.githubCreateToken(ctx, caller, req.Namespace)
	if refusal != nil {
		return registry.Repo{}, false, refusal
	}
	// Admission gate (#199): acquired before the GitHub-side create so an
	// overload rejection cannot orphan a repo on GitHub. The slot spans the
	// GitHub API call plus the local bare init; that couples a little
	// network latency to the pool, which is acceptable for a surge gate.
	releaseSlot, refusal := s.admitCreateImport(ctx, req.Namespace, req.Name, userPrincipal(caller.ULID))
	if refusal != nil {
		return registry.Repo{}, false, refusal
	}
	defer releaseSlot()
	info, refusal := s.createGitHubRepo(ctx, accessToken, caller, req.Namespace, githubapp.CreateRepoRequest{
		Owner: ghOwner, Name: req.Name, Visibility: visibility, DefaultBranch: "main",
	}, "GitHub repository already exists; import it instead.")
	if refusal != nil {
		return registry.Repo{}, false, refusal
	}
	rec, pendingInstall, err = s.createGitStackRepoLinkedToGitHub(ctx, req.Namespace, req.Name, owner.ULID, info, visibility, caller.GitHubInstallations, req.FirstReview)
	if errors.Is(err, registry.ErrGitHubRepoLinked) {
		return registry.Repo{}, false, githubRepoLinkedRefusal(info.Owner, info.Name)
	}
	if err != nil {
		return registry.Repo{}, false, githubRepoFailure("gitstack_repo_create", err)
	}
	return rec, pendingInstall, nil
}

// githubCreateOwner resolves the GitHub account a repository for namespace
// ns is created under on GitHub: requested; else defaultOwner's answer
// (nil or "" skips it); else the caller's GitHub login. An org namespace
// with a GitHub account allows that account only, so a member cannot put
// the org's repo under an arbitrary GitHub account. The one owner rule
// behind CreateGitHubRepo and MirrorRepoToGitHub.
func (s *Server) githubCreateOwner(ctx context.Context, ns, requested string, caller *users.User, defaultOwner func() string) (string, *uiserver.GitHubRepoError) {
	ghOwner := requested
	if s.orgNamespaces != nil {
		if org, found := s.orgNamespaces.ByHandle(ctx, ns); found && org.GitHubOwner != "" {
			if ghOwner != "" && !strings.EqualFold(ghOwner, org.GitHubOwner) {
				return "", githubRepoRefusal(http.StatusBadRequest, "invalid_github_owner", fmt.Sprintf(
					"Repositories in the %s organization must be created under the %s GitHub account.", org.Handle, org.GitHubOwner))
			}
			ghOwner = org.GitHubOwner
		}
	}
	if ghOwner == "" && defaultOwner != nil {
		ghOwner = defaultOwner()
	}
	if ghOwner == "" {
		ghOwner = caller.GitHubLogin
	}
	if ghOwner == "" && caller.GitHubUnconnected() {
		// No GitHub account to create under, and no authorization to
		// create with: connecting gives both.
		return "", githubRepoRefusalDetails(http.StatusForbidden, "github_app_user_auth_required",
			"Connect GitHub to create repositories on it, then retry.",
			map[string]any{"auth_url": githubAppUserAuthBackURL(ns)})
	}
	if ghOwner == "" {
		return "", githubRepoRefusal(http.StatusBadRequest, "invalid_github_owner", "github_owner is required: your account has no GitHub login to default to")
	}
	if !githubapp.ValidOwner(ghOwner) {
		return "", githubRepoRefusal(http.StatusBadRequest, "invalid_github_owner", "github_owner must be a GitHub account or organization name")
	}
	return ghOwner, nil
}

// githubCreateToken is the caller's GitHub user token, which creates
// repositories on GitHub as them; local mode's fake GitHub takes any.
// backNS is where a reconnect returns to.
func (s *Server) githubCreateToken(ctx context.Context, caller *users.User, backNS string) (string, *uiserver.GitHubRepoError) {
	if s.appMode() == "local" {
		return "local", nil
	}
	token, err := s.githubAppUserAccessToken(ctx, caller)
	if err != nil {
		if githubNeedsReconnect(err) || errors.Is(err, githubapp.ErrDisabled) {
			return "", githubRepoRefusalDetails(http.StatusForbidden, "github_app_user_auth_required",
				caller.GitHubConnectVerb()+" GitHub to create repositories on it, then retry.",
				map[string]any{"auth_url": githubAppUserAuthBackURL(backNS)})
		}
		return "", githubRepoFailure("github_app_user_token", err)
	}
	return token, nil
}

// createGitHubRepo creates req's repository on GitHub with the caller's
// token: the one GitHub-side create behind CreateGitHubRepo and
// MirrorRepoToGitHub. It never adopts a repository GitHub already has;
// existsMsg is the refusal then.
func (s *Server) createGitHubRepo(ctx context.Context, token string, caller *users.User, backNS string, req githubapp.CreateRepoRequest, existsMsg string) (githubapp.RepoInfo, *uiserver.GitHubRepoError) {
	info, err := s.ghAppProvider.CreateRepo(ctx, token, req)
	switch {
	case err == nil:
		return info, nil
	case errors.Is(err, githubapp.ErrRepoAlreadyExists):
		return githubapp.RepoInfo{}, githubRepoRefusal(http.StatusConflict, "github_repo_exists", existsMsg)
	case errors.Is(err, githubapp.ErrUserAuthorizationRequired):
		return githubapp.RepoInfo{}, githubRepoRefusalDetails(http.StatusForbidden, "github_app_user_auth_required",
			caller.GitHubConnectVerb()+" GitHub to create repositories on it, then retry.",
			map[string]any{"auth_url": githubAppUserAuthBackURL(backNS)})
	default:
		return githubapp.RepoInfo{}, githubRepoRefusal(http.StatusBadGateway, "github_repo_create", err.Error())
	}
}

// errGitHubTokenUnreadable is a stored GitHub user token that no longer
// decrypts: the user has to authorize again.
var errGitHubTokenUnreadable = errors.New("decrypt stored github token")

func (s *Server) githubAppUserAccessToken(ctx context.Context, user *users.User) (string, error) {
	if user == nil || user.GitHubAppAccessToken == "" {
		return "", githubapp.ErrUserAuthorizationRequired
	}
	access, err := githubapp.OpenSecret(s.token, user.GitHubAppAccessToken)
	if err != nil {
		return "", fmt.Errorf("%w (was GITSTACK_SECRET_KEY changed?): %w", errGitHubTokenUnreadable, err)
	}
	exp, _ := time.Parse(time.RFC3339, user.GitHubAppAccessTokenExpiresAt)
	if exp.IsZero() || time.Now().Before(exp.Add(-5*time.Minute)) {
		return access, nil
	}
	if user.GitHubAppRefreshToken == "" {
		return "", githubapp.ErrUserAuthorizationRequired
	}
	refreshExp, _ := time.Parse(time.RFC3339, user.GitHubAppRefreshTokenExpiresAt)
	if !refreshExp.IsZero() && time.Now().After(refreshExp.Add(-5*time.Minute)) {
		return "", githubapp.ErrUserAuthorizationRequired
	}
	refresh, err := githubapp.OpenSecret(s.token, user.GitHubAppRefreshToken)
	if err != nil {
		return "", fmt.Errorf("%w (was GITSTACK_SECRET_KEY changed?): %w", errGitHubTokenUnreadable, err)
	}
	token, err := s.ghAppProvider.RefreshUserToken(ctx, refresh)
	if err != nil {
		return "", err
	}
	if err := s.storeGitHubAppUserToken(ctx, user.ULID, token); err != nil {
		return "", err
	}
	return token.AccessToken, nil
}

// createdRepoLink is the mirror link to info, a repository just created on
// GitHub, through one of installationIDs. pendingInstall reports that none
// of them reaches it yet: the link then has no installation, and mirroring
// starts when the app is given the repository
// (reconcileGitHubPendingLinks).
func (s *Server) createdRepoLink(ctx context.Context, info githubapp.RepoInfo, installationIDs []int64) (link registry.GitHubLink, pendingInstall bool, err error) {
	link = registry.GitHubLink{
		Owner: info.Owner, Repo: info.Name, RepoID: info.RepoID,
		MirrorEnabled: true,
	}
	installed, err := s.ghAppProvider.FindRepo(ctx, installationIDs, info.Owner, info.Name)
	switch {
	case err == nil:
		link.Owner = installed.Owner
		link.Repo = installed.Name
		link.RepoID = installed.RepoID
		link.InstallationID = installed.InstallationID
	case errors.Is(err, githubapp.ErrInstallationRequired):
		pendingInstall = true
		link.LastMirrorError = "GitHub App installation required."
	default:
		return registry.GitHubLink{}, false, err
	}
	return link, pendingInstall, nil
}

func (s *Server) createGitStackRepoLinkedToGitHub(ctx context.Context, ns, name, ownerULID string, info githubapp.RepoInfo, visibility registry.Visibility, installationIDs []int64, firstReview int) (registry.Repo, bool, error) {
	if info.DefaultBranch == "" {
		info.DefaultBranch = "main"
	}
	if visibility == "" {
		visibility = info.Visibility
	}
	if visibility == "" {
		visibility = registry.VisibilityPrivate
	}
	link, pendingInstall, err := s.createdRepoLink(ctx, info, installationIDs)
	if err != nil {
		return registry.Repo{}, false, err
	}
	id, err := registry.NewID()
	if err != nil {
		return registry.Repo{}, false, err
	}
	rec := registry.Repo{
		ID: id, Namespace: ns, Name: name, OwnerULID: ownerULID,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Visibility: visibility, DefaultBranch: info.DefaultBranch, GitHubLink: link,
	}
	if err := s.repos.Create(ctx, rec); err != nil {
		return registry.Repo{}, false, err
	}
	created := false
	dirPreexisting := false
	repoID := rec.RepoID()
	defer func() {
		if !created {
			_ = s.repos.Delete(ctx, ns, name)
			// Never delete a directory this request did not create: on
			// ErrRepoExists the path holds leftover data (crashed deletion,
			// pre-#133 orphan) that the operator must inspect; destroying
			// it here would be as bad as adopting it.
			if dirPreexisting {
				return
			}
			_ = s.lifecycle.DeleteRepo(context.Background(), repoID)
		}
	}()
	if err := s.lifecycle.CreateRepo(ctx, gitserver.CreateRepoRequest{
		Repo:          repoID,
		DefaultBranch: info.DefaultBranch,
	}); err != nil {
		dirPreexisting = errors.Is(err, gitserver.ErrRepoExists)
		return registry.Repo{}, false, err
	}
	// The first review number is part of the create, as in CreateRepo: a
	// repo that cannot be given it is removed again.
	if err := s.raiseFirstReview(ctx, rec, firstReview); err != nil {
		return registry.Repo{}, false, fmt.Errorf("first review number: %w", err)
	}
	created = true
	return rec, pendingInstall, nil
}

// pinGitHubRepoID records the GitHub repository's id on rec's link, as
// GitHub reports it for the link's owner and name through its
// installation, and returns the repo as it is now. Best effort: a lookup
// or write that fails leaves the link as it was, and is logged.
func (s *Server) pinGitHubRepoID(ctx context.Context, rec *registry.Repo) *registry.Repo {
	link := rec.GitHubLink
	if s.ghAppProvider == nil || link.RepoID != 0 || !link.Configured() {
		return rec
	}
	info, err := s.ghAppProvider.FindRepo(ctx, []int64{link.InstallationID}, link.Owner, link.Repo)
	if err != nil || info.RepoID == 0 {
		log.WarnContext(ctx, "github link: look up the repository id", "repo", rec.QualifiedName(), "err", err)
		return rec
	}
	link.RepoID = info.RepoID
	if err := s.repos.SetGitHubLink(ctx, rec.Namespace, rec.Name, link); err != nil {
		log.WarnContext(ctx, "github link: record the repository id", "repo", rec.QualifiedName(), "err", err)
		return rec
	}
	if fresh, ok := s.repos.Get(ctx, rec.Namespace, rec.Name); ok && fresh != nil {
		return fresh
	}
	return rec
}

func (s *Server) handleGitHubMirrorRetry(w http.ResponseWriter, r *http.Request) {
	if s.mirror == nil {
		writeErr(w, http.StatusServiceUnavailable, "github_app_disabled", "")
		return
	}
	rec := ctxRepo(r)
	if !rec.GitHubLink.Configured() || !rec.GitHubLink.MirrorEnabled {
		writeErr(w, http.StatusBadRequest, "github_mirror_not_configured", "")
		return
	}
	if err := gsrepo.Validate(rec.Namespace, rec.Name); err != nil {
		writeErr(w, http.StatusNotFound, "repo_not_found", err.Error())
		return
	}
	// "force" names branches to push even though GitHub moved them outside
	// GitStack. Older clients send no body.
	var req struct {
		Force []string `json:"force"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	// A link made before links recorded the GitHub repository's id gets it
	// now: a rename needs it (github_link_unpinned), and it scopes the
	// mirror's tokens to that repository.
	if rec.GitHubLink.RepoID == 0 {
		rec = s.pinGitHubRepoID(r.Context(), rec)
	}
	// Plan synchronously: it reads GitHub's branches, and the caller needs
	// to know which branches were left alone. A resync that cannot see
	// GitHub pushes nothing rather than overwriting blind.
	repo := *rec
	plan, err := s.mirror.PlanResync(r.Context(), repo, req.Force)
	var step *gitserver.StepError
	var managedErr *githubapp.ErrForceManaged
	switch {
	case errors.As(err, &managedErr):
		writeErrDetails(w, http.StatusBadRequest, "github_managed", managedErr.Error(),
			map[string]any{"branches": managedErr.Branches})
		return
	case errors.As(err, &step) && step.Step == "remote_url":
		// GitStack could not get credentials for the mirror at all, which
		// usually means the GitHub App's access was suspended or revoked.
		log.WarnContext(r.Context(), "github mirror resync: no mirror credentials", "repo", repo.QualifiedName(), "err", err)
		writeErr(w, http.StatusBadGateway, "github_credentials",
			"GitStack could not get access to this repo on GitHub, so nothing was pushed. The GitHub App's access may be suspended or revoked: if this keeps happening, reinstall or reauthorize the GitHub App for the repo")
		return
	case errors.Is(err, githubapp.ErrMirrorUnreadable):
		log.WarnContext(r.Context(), "github mirror resync: could not read GitHub", "repo", repo.QualifiedName(), "err", err)
		writeErr(w, http.StatusBadGateway, "github_unreadable",
			"could not read the branches on GitHub, so nothing was pushed; try again shortly")
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "mirror_resync_plan", err)
		return
	}
	// Push in the background and return immediately: a repo with many
	// branches can exceed the gateway's request timeout, and the caller only
	// needs the resync kicked off, not its completion. Errors are logged
	// (mirroring the automatic Enqueue path); the detached context lets the
	// work outlive the request.
	go func() {
		if err := s.mirror.RunResync(context.Background(), repo, plan); err != nil {
			log.WarnContext(context.Background(), "github mirror retry failed", "repo", repo.QualifiedName(), "err", err)
		}
	}()
	s.auditIfAdmin(r, "repo.mirror_retry", "repo", rec.Namespace+"/"+rec.Name, map[string]any{"force": req.Force})
	skipped := make([]map[string]any, 0, len(plan.Skipped))
	for _, sk := range plan.Skipped {
		skipped = append(skipped, map[string]any{"branch": sk.Branch, "github_sha": sk.GitHub, "forge_sha": sk.Forge})
	}
	skippedTags := make([]map[string]any, 0, len(plan.SkippedTags))
	for _, sk := range plan.SkippedTags {
		skippedTags = append(skippedTags, map[string]any{"tag": sk.Tag, "github_sha": sk.GitHub, "forge_sha": sk.Forge})
	}
	fresh, _ := s.repos.Get(r.Context(), rec.Namespace, rec.Name)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"github_mirror": githubMirrorResponse(fresh.GitHubLink),
		"pushing":       append([]string{}, plan.Pushing...),
		"skipped":       skipped,
		"managed":       append([]string{}, plan.Managed...),
		// Tags: created where GitHub lacks them, never moved or deleted.
		"pushing_tags": append([]string{}, plan.PushingTags...),
		"skipped_tags": skippedTags,
	})
}

// handleGitHubMirrorStatus serves GET /repos/{ns}/{name}/mirror/status: the
// per-ref mirror push outcomes (source of truth for mirror health, #151) next
// to the repo-level link summary. Backs `gs repo mirror-status`.
//
// Persisted outcomes alone can lie: a server-side ref move that never enqueued
// a mirror push leaves the last outcome "ok" while GitHub serves a stale tip
// (issue #243). So each row also carries forge_sha — what the forge's branch
// actually points at — and branches that exist on the forge with no status row
// (never pushed) get a row of their own instead of being invisible. The
// forge_sha enrichment is additive (ref/sha/at/error are unchanged for older
// clients), and so is github_sha: GitHub's live tip, read with one
// ls-remote, so the client can tell a branch GitHub is behind on from one
// someone moved on GitHub directly. Never-pushed rows are always included
// (clients may still send ?include_missing=1, which is ignored).
func (s *Server) handleGitHubMirrorStatus(w http.ResponseWriter, r *http.Request) {
	rec := ctxRepo(r)
	if !rec.GitHubLink.Configured() || !rec.GitHubLink.MirrorEnabled {
		writeErr(w, http.StatusBadRequest, "github_mirror_not_configured", "")
		return
	}
	refs, err := s.repos.ListGitHubMirrorRefStatus(r.Context(), rec.Namespace, rec.Name)
	if err != nil {
		writeInternalErr(r.Context(), w, "mirror_status", err)
		return
	}
	if err := gsrepo.Validate(rec.Namespace, rec.Name); err != nil {
		writeErr(w, http.StatusNotFound, "repo_not_found", err.Error())
		return
	}
	forgeTips, err := s.forgeBranchTips(r.Context(), rec)
	if err != nil {
		writeInternalErr(r.Context(), w, "mirror_status_forge", err)
		return
	}
	// What GitHub actually has. Without it a branch that reached GitHub some
	// other way (pushed there directly, then pulled in) has no push record
	// and reads as missing. A failed read degrades to the records alone.
	githubHeads, herr := s.github.MirrorHeads(r.Context(), rec.RepoID())
	if herr != nil {
		log.WarnContext(r.Context(), "mirror status: could not read GitHub", "repo", rec.QualifiedName(), "err", herr)
	}
	githubSHA := func(ref string) string { return githubHeads[strings.TrimPrefix(ref, "refs/heads/")] }
	// github_moved: GitHub's tip is neither GitStack's nor the one gs last
	// knew GitHub had, so someone changed the branch on GitHub directly and
	// a resync leaves it alone (githubapp.PlanResync's rule).
	known := s.mirror.KnownTips(r.Context(), *rec)
	// GitHub-managed branches follow GitHub: the client shows them as
	// managed, with no hint to push them.
	managed := func(string) bool { return false }
	if f, perr := s.mirrorPolicy(r.Context(), rec); perr == nil {
		managed = f.GitHubManaged
	}
	setGitHub := func(row map[string]any, ref string) {
		if managed(strings.TrimPrefix(ref, "refs/heads/")) {
			row["managed"] = true
		}
		// pending: a push of the branch is "queued" or "pushing" now, to
		// pending_sha (gs submit waits on it after a mirror_pending refusal).
		if p, ok := s.mirror.PendingPush(*rec, strings.TrimPrefix(ref, "refs/heads/")); ok {
			row["pending"], row["pending_sha"] = "queued", p.SHA
			if p.Pushing {
				row["pending"] = "pushing"
			}
		}
		if herr != nil {
			return
		}
		gh := githubSHA(ref)
		row["github_sha"] = gh
		row["github_moved"] = gh != "" && gh != forgeTips[ref] && gh != known[ref]
	}
	setTag := s.mirrorStatusTags(r, rec, refs)
	out := make([]map[string]any, 0, len(refs))
	seen := make(map[string]bool, len(refs))
	for _, st := range refs {
		if githubapp.IsPRRef(st.Ref) {
			continue // never mirrored (forgeBranchTips)
		}
		seen[st.Ref] = true
		row := map[string]any{
			"ref": st.Ref, "sha": st.SHA, "at": st.At,
			// Stored errors are redacted at record time; re-redact so a row
			// written before that fix can never surface a token.
			"error":     redact.URLCreds(st.Error),
			"forge_sha": forgeTips[st.Ref],
		}
		if githubapp.IsTagRef(st.Ref) {
			setTag(row, st.Ref)
			if githubapp.IsTagConflict(st.Error) {
				// GitHub made the tag at another object (the inbound
				// side's record); the row's SHA is GitHub's, and GitStack
				// keeps its own (named in the error).
				row["tag_conflict"] = true
				if row["github_sha"] == nil || row["github_sha"] == "" {
					row["github_sha"] = st.SHA
				}
				row["hint"] = githubapp.TagConflictHint(strings.TrimPrefix(st.Ref, "refs/tags/"))
			}
			out = append(out, row)
			continue
		}
		setGitHub(row, st.Ref)
		// A failure retrying or resyncing can't clear gets its own
		// explanation, so the client doesn't suggest a resync for it.
		switch {
		case githubapp.IsProtectedBranchRejection(st.Error):
			row["protected"] = true
			row["hint"] = githubapp.ProtectedBranchHint(strings.TrimPrefix(st.Ref, "refs/heads/"))
		}
		out = append(out, row)
	}
	for ref, sha := range forgeTips {
		if seen[ref] {
			continue
		}
		row := map[string]any{
			"ref": ref, "sha": "", "at": "", "error": "", "forge_sha": sha,
		}
		setGitHub(row, ref)
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["ref"].(string) < out[j]["ref"].(string) })
	writeJSON(w, http.StatusOK, map[string]any{
		"github_mirror": githubMirrorResponse(rec.GitHubLink),
		"refs":          out,
		// github_checked says each row's github_sha is GitHub's live tip
		// ("" = the branch is not on GitHub); false means GitHub could not
		// be read and only the push records are shown.
		"github_checked": herr == nil,
	})
}

// mirrorStatusTags returns what fills a tag's mirror-status row: tag
// true, forge_sha (GitStack's object, "" when the tag is gone here) and,
// when GitHub could be read, github_sha and github_moved (GitHub has the
// tag at another object, which no push or resync changes). A repo keeps a
// row only for a tag whose push failed, so both sides are read only when
// there is one.
func (s *Server) mirrorStatusTags(r *http.Request, rec *registry.Repo, rows []registry.MirrorRefStatus) func(row map[string]any, ref string) {
	var local, github map[string]string
	var lerr, gerr error
	for _, st := range rows {
		if githubapp.IsTagRef(st.Ref) {
			local, lerr = s.git.Tags(r.Context(), rec.RepoID())
			github, gerr = s.github.MirrorTags(r.Context(), rec.RepoID())
			if lerr != nil || gerr != nil {
				log.WarnContext(r.Context(), "mirror status: could not read tags", "repo", rec.QualifiedName(), "local_err", lerr, "github_err", gerr)
			}
			break
		}
	}
	return func(row map[string]any, ref string) {
		name := strings.TrimPrefix(ref, "refs/tags/")
		row["tag"] = true
		if lerr == nil {
			row["forge_sha"] = local[name]
		}
		if gerr == nil && lerr == nil {
			gh := github[name]
			row["github_sha"] = gh
			row["github_moved"] = gh != "" && gh != local[name]
		}
	}
}

// forgeBranchTips maps refs/heads/<branch> to its tip SHA on the forge,
// for every branch the mirror carries: a pull request's branch
// (githubapp.IsPRRef) is left out, since it is never pushed to GitHub.
func (s *Server) forgeBranchTips(ctx context.Context, rec *registry.Repo) (map[string]string, error) {
	refs, err := s.git.Refs(ctx, rec.RepoID())
	if err != nil {
		return nil, fmt.Errorf("list forge branches: %w", err)
	}
	tips := map[string]string{}
	for _, b := range refs.Branches {
		if ref := "refs/heads/" + b.Name; githubapp.IsBranchUpdate(ref) && !githubapp.IsPRRef(ref) {
			tips[ref] = b.SHA
		}
	}
	return tips, nil
}

// errImportAbortedLowDisk aborts an in-flight import clone when the data
// volume drops below its free-space low-water mark mid-clone (#198): letting
// the clone run on to ENOSPC is exactly the shared-volume outage the guard
// exists to prevent.
var errImportAbortedLowDisk = errors.New(
	"the server's disk ran low on free space while the repository was being imported, so the import was aborted and its partial clone removed")

func cloneURLFor(r *http.Request, ns, name string) string {
	scheme := "http"
	if isSecureRequest(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host + "/" + ns + "/" + name + ".git"
}

func githubInstallBackURL(ns string) string {
	return "/github/install/start?next=" + url.QueryEscape("/"+url.PathEscape(ns))
}

func githubAppUserAuthBackURL(ns string) string {
	return "/github/app/user/start?next=" + url.QueryEscape("/"+url.PathEscape(ns))
}

func githubMirrorResponse(link registry.GitHubLink) map[string]any {
	if !link.Configured() {
		return nil
	}
	return map[string]any{
		"owner":             link.Owner,
		"repo":              link.Repo,
		"repo_id":           link.RepoID,
		"installation_id":   link.InstallationID,
		"mirror_enabled":    link.MirrorEnabled,
		"last_mirror_ref":   link.LastMirrorRef,
		"last_mirror_sha":   link.LastMirrorSHA,
		"last_mirror_at":    link.LastMirrorAt,
		"last_mirror_error": link.LastMirrorError,
	}
}

func containsInt64(xs []int64, target int64) bool {
	if target == 0 {
		return false
	}
	for _, x := range xs {
		if x == target {
			return true
		}
	}
	return false
}

// rememberGitHubInstallation records the installation an import resolved for
// the caller. It records only: joining an org namespace takes a confirmed
// GitHub org membership (see confirmGitHubOrgMember).
func (s *Server) rememberGitHubInstallation(ctx context.Context, userULID string, installationID int64) {
	if installationID == 0 {
		return
	}
	fresh, ok := s.users.ByULID(ctx, userULID)
	if !ok {
		return
	}
	if !containsInt64(fresh.GitHubInstallations, installationID) {
		if err := s.users.SetGitHubInstallations(ctx, userULID, append(fresh.GitHubInstallations, installationID)); err != nil {
			// Non-fatal: the repo record keeps the installation id needed for
			// mirroring, and a future import can discover the installation again.
			log.WarnContext(ctx, "remember github installation", "user", userULID, "err", err)
		}
	}
}

// confirmGitHubOrgMember asks GitHub, with the caller's own token, whether
// they are an active member of org, and in what role. A nil error means
// confirmed. A check that fails for any reason other than a missing
// authorization is logged and reported as not confirmed.
func (s *Server) confirmGitHubOrgMember(ctx context.Context, caller *users.User, org string) (githubapp.OrgMembership, error) {
	fresh, ok := s.users.ByULID(ctx, caller.ULID)
	if !ok {
		return githubapp.OrgMembership{}, users.ErrNotFound
	}
	token, err := s.githubUserToken(ctx, fresh)
	if err != nil {
		return githubapp.OrgMembership{}, err
	}
	m, err := s.ghAppProvider.ConfirmOrgMembership(ctx, token, org)
	if err != nil && !errors.Is(err, githubapp.ErrNotOrgMember) && !errors.Is(err, githubapp.ErrUserAuthorizationRequired) {
		log.WarnContext(ctx, "github org membership check", "user", caller.ULID, "org", org, "err", err)
	}
	return m, err
}

// syncOrgMemberships additively upserts member rows for every org namespace
// whose installation appears in installationIDs, never past an org's member
// cap. installationIDs must be ones whose org GitHub confirmed the user is
// an admin of.
// Runs only when a user's installations are refreshed (install callback,
// user-auth discovery), never per-request, and never removes or demotes;
// removal is recheckUserGitHubOrgMembers's.
func (s *Server) syncOrgMemberships(ctx context.Context, userULID string, installationIDs []int64) {
	if s.orgNamespaces == nil || s.orgMembers == nil {
		return
	}
	atSeatLimit := func(orgHandle string) bool { return s.seatQuotaExceeded(ctx, orgHandle) }
	if err := namespace.SyncOrgMemberships(ctx, s.orgNamespaces, s.orgMembers, userULID, installationIDs, atSeatLimit); err != nil {
		log.ErrorContext(ctx, "sync org memberships", "user", userULID, "err", err)
	}
}

// setUserInstallations replaces the user's stored installations with the
// list discovery just read from GitHub for the user's own token.
//
// It replaces rather than appends: the list is GitHub's current answer, so an
// installation the user lost access to (they left the org, the app was
// uninstalled, a repo grant was revoked) stops counting toward the
// create/import gates instead of lingering forever. Callers only reach this
// after a successful API call, so a GitHub outage never empties the list.
// Org membership rows are untouched by a shrinking list: org_members is the
// system of record, and an installation dropping out of the list says
// nothing definite about membership. Membership sync is the caller's
// separate step (syncConfirmedOrgMemberships), which adds by asking GitHub
// about each org with the user's token and re-checks through each org's
// roster, since seeing an installation does not make the user a member of
// its org.
//
// This is a read-modify-write (ByULID, SetGitHubInstallations) of the
// installations alone, last-write-wins,
// so a concurrent rememberGitHubInstallation for the same user can drop its
// id. That fails closed (a lost id denies org access, never grants it) and the
// next discovery or import restores it.
func (s *Server) setUserInstallations(ctx context.Context, userULID string, insts []githubapp.UserInstallation) {
	fresh, ok := s.users.ByULID(ctx, userULID)
	if !ok {
		return
	}
	ids := make([]int64, 0, len(insts))
	for _, in := range insts {
		if in.ID != 0 && !containsInt64(ids, in.ID) {
			ids = append(ids, in.ID)
		}
	}
	if sameInstallations(fresh.GitHubInstallations, ids) {
		return
	}
	if err := s.users.SetGitHubInstallations(ctx, userULID, ids); err != nil {
		log.ErrorContext(ctx, "set user installations", "err", err)
	}
}

// sameInstallations reports whether a and b hold the same ids, ignoring order.
func sameInstallations(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for _, id := range a {
		if !containsInt64(b, id) {
			return false
		}
	}
	return true
}

// githubOwnerMatchesCaller reports whether the GitHub account owner (with
// GitHub id ownerID) is the caller's own. It matches by id: GitHub hands a
// login to another account after a rename or a deletion, so a login match
// alone could be someone else's account. A caller with no GitHub id matches
// no account that has one. Only when the provider reports no id (local
// mode's stand-in) does the login decide, and a caller with no GitHub login
// matches nothing: the handle is not a GitHub name.
func githubOwnerMatchesCaller(owner string, ownerID int64, caller *users.User) bool {
	if caller == nil {
		return false
	}
	if ownerID != 0 {
		return caller.GitHubID == ownerID
	}
	return caller.GitHubLogin != "" && strings.EqualFold(owner, caller.GitHubLogin)
}

func parseInt64Param(s string) (int64, error) {
	var out int64
	_, err := fmt.Sscanf(s, "%d", &out)
	return out, err
}

type ownerValidationErr struct {
	status int
	code   string
	msg    string
}

func (e *ownerValidationErr) Error() string { return e.msg }

func (s *Server) validateRepoCreateOwner(ctx context.Context, ns string, caller *users.User) (*users.User, error) {
	if err := registry.ValidateNamespace(ns); err != nil {
		if errors.Is(err, registry.ErrReservedNamespace) {
			return nil, &ownerValidationErr{http.StatusBadRequest, "invalid_namespace", "namespace is reserved"}
		}
		return nil, &ownerValidationErr{http.StatusBadRequest, "invalid_namespace", err.Error()}
	}
	owner, ok := s.users.ByHandle(ctx, ns)
	if !ok {
		return s.validateOrgRepoCreateOwner(ctx, ns, caller)
	}
	if !caller.IsAdmin && caller.ULID != owner.ULID {
		return nil, &ownerValidationErr{http.StatusForbidden, "forbidden", "not the namespace owner"}
	}
	return owner, nil
}

// validateOrgRepoCreateOwner is the org half of validateRepoCreateOwner: ns
// is not a user handle, so it must name an org namespace the caller belongs
// to. Any org role grants create, mirroring authz.isOrgMember (any membership
// grants read+write on the org's repos); server admins bypass membership like
// they bypass user-namespace ownership. Membership is read from
// caller.OrgMemberships, which the auth middleware loads from the org-member
// store per request — the same source the authz policy consults. The
// returned owner is the CALLER: an org has no user row, and the repo row
// records the creating member's ULID, same as the GitHub import path. A
// server wired with only one of the two org stores is treated as having no
// org support (400 unknown_namespace), matching the sibling org paths.
func (s *Server) validateOrgRepoCreateOwner(ctx context.Context, ns string, caller *users.User) (*users.User, error) {
	if s.orgNamespaces == nil || s.orgMembers == nil {
		return nil, &ownerValidationErr{http.StatusBadRequest, "unknown_namespace", ns}
	}
	if _, found := s.orgNamespaces.ByHandle(ctx, ns); !found {
		return nil, &ownerValidationErr{http.StatusBadRequest, "unknown_namespace", ns}
	}
	if !caller.IsAdmin && caller.OrgMemberships[ns] == "" {
		return nil, &ownerValidationErr{http.StatusForbidden, "forbidden", "not a member of the namespace"}
	}
	return caller, nil
}

func ownerErrStatus(err error) int {
	var e *ownerValidationErr
	if errors.As(err, &e) {
		return e.status
	}
	return http.StatusInternalServerError
}

func ownerErrCode(err error) string {
	var e *ownerValidationErr
	if errors.As(err, &e) {
		return e.code
	}
	return "internal"
}

// putGitHubAppState stores pending under state for the GitHub App's
// callback, answering a retryable 503 and reporting false when the store
// cannot take it.
func (s *Server) putGitHubAppState(w http.ResponseWriter, r *http.Request, state string, pending githubapp.PendingInstall) bool {
	if err := s.ghAppStates.Put(r.Context(), state, pending); err != nil {
		gitHubAppStateUnavailable(w, r, err)
		return false
	}
	return true
}

// gitHubAppStateUnavailable answers a GitHub App round trip whose state
// store did not answer: retry, since nothing was decided.
func gitHubAppStateUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	log.ErrorContext(r.Context(), "github app state store", "err", err)
	w.Header().Set("Retry-After", "5")
	writeErr(w, http.StatusServiceUnavailable, "github_app_state_unavailable", "try again in a few seconds")
}
