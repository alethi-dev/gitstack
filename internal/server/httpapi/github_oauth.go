package httpapi

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/nextpath"
)

// handleGitHubStart mints a fresh state token, persists the pending entry,
// and 302s the browser to GitHub's authorize URL.
func (s *Server) handleGitHubStart(w http.ResponseWriter, r *http.Request) {
	// browser_url from before the confirm page: /auth/github/start?cli=<id>.
	// Signing in never approves a gs login, so the link goes to the
	// confirm page, which signs the browser in first if it needs to (by
	// whatever sign-in the server offers, GitHub or not).
	if cli := r.URL.Query().Get("cli"); cli != "" {
		http.Redirect(w, r, cliConfirmURL(cli), http.StatusFound)
		return
	}
	if s.oauthClient() == nil || s.ghStates == nil {
		writeErr(w, http.StatusServiceUnavailable, "github_oauth_disabled",
			"GitHub OAuth is not configured on this server.")
		return
	}
	next := nextpath.Safe(r.URL.Query().Get("next"))
	authURL, err := s.startGitHubOAuth(w, r, githuboauth.Pending{
		Next: next,
		// Campaign tags of the landing visit, for signup attribution. The
		// login page forwards them in the query; a CTA that links here
		// directly leaves them in the Referer.
		UTM: analytics.LandingUTM(r),
		// The other site an untagged landing visit came from, forwarded by
		// the login page as ref.
		LandingReferrer: analytics.LandingReferrer(r),
		// The handle typed on /signup, which a new person's picker
		// starts from.
		Handle: signupHandleParam(r),
	}, "")
	if err != nil {
		s.oauthStartFailed(w, err)
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

// startGitHubOAuth begins a round trip through GitHub's authorize page with
// p pending (a sign-in, or a re-authentication when p.ReauthUser is set):
// a fresh state, stored for the callback with the client's key and the
// state's expiry, and bound to this browser by the state cookie. It returns
// the authorize URL; login, when set, is the account GitHub suggests. A
// full store is githuboauth.ErrStoreFull.
func (s *Server) startGitHubOAuth(w http.ResponseWriter, r *http.Request, p githuboauth.Pending, login string) (string, error) {
	state, err := randomState()
	if err != nil {
		return "", err
	}
	// Who started it, for the per-client cap: the rate limiters' key, so
	// it follows the trusted-proxy rules (clientip).
	p.ClientKey = clientip.RateKey(r)
	p.ExpiresAt = time.Now().Add(oauthStateTTL)
	if err := s.ghStates.Put(r.Context(), state, p); err != nil {
		return "", err
	}
	setOAuthStateCookie(w, r, state)
	return buildAuthorizeURL(s.oauthConfig(), state, login), nil
}

// oauthStartFailed answers a GitHub round trip that could not start.
func (s *Server) oauthStartFailed(w http.ResponseWriter, err error) {
	if errors.Is(err, githuboauth.ErrStoreFull) {
		// Pending map at its global cap (#135). Entries expire on the
		// janitor's TTL sweep, so this self-heals; surface an explicit
		// overload instead of growing without bound.
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, "oauth_overloaded",
			"too many sign-ins in progress; retry shortly")
		return
	}
	// Anything else is the state store failing (a shared store's
	// database): nothing was started, so the person retries.
	log.Error("start GitHub sign-in", "err", err)
	w.Header().Set("Retry-After", "5")
	writeErr(w, http.StatusServiceUnavailable, "oauth_unavailable", "could not start the sign-in; retry shortly")
}

// oauthStateCookieName binds a sign-in's state to the browser that started
// it. Without it, a state is valid in any browser: an attacker could start a
// sign-in, approve it with their own GitHub account, and send someone the
// callback URL, signing that person in as the attacker (login CSRF).
const oauthStateCookieName = "gs_oauth_state"

// oauthStateTTL is how long a started sign-in may take to come back.
const oauthStateTTL = 10 * time.Minute

// oauthStateCookiePath limits the cookie to the OAuth routes, so it rides
// along only on the callback.
const oauthStateCookiePath = "/auth/github/"

// setOAuthStateCookie stashes state for the callback to compare against.
func setOAuthStateCookie(w http.ResponseWriter, r *http.Request, state string) {
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookieName,
		Value:    state,
		Path:     oauthStateCookiePath,
		MaxAge:   int(oauthStateTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
	})
}

// takeOAuthStateCookie reports whether the request's state matches the one
// this browser stashed at /auth/github/start, and expires the cookie either
// way: a state is good for one callback.
func takeOAuthStateCookie(w http.ResponseWriter, r *http.Request) bool {
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookieName,
		Value:    "",
		Path:     oauthStateCookiePath,
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
	})
	c, err := r.Cookie(oauthStateCookieName)
	state := r.URL.Query().Get("state")
	if err != nil || c.Value == "" || state == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(state)) == 1
}

// handleGitHubCallback delegates the OAuth exchange and the account lookup
// to HandleCallback. An existing account signs in (a session cookie, then
// next); a new person the gate admits goes to /signup/confirm to pick a
// handle, and nothing is created until they do.
func (s *Server) handleGitHubCallback(w http.ResponseWriter, r *http.Request) {
	if s.oauthClient() == nil || s.ghStates == nil {
		writeErr(w, http.StatusServiceUnavailable, "github_oauth_disabled", "")
		return
	}
	// A state this browser did not start is refused before it is consumed,
	// so a forwarded callback URL signs no one in.
	if !takeOAuthStateCookie(w, r) {
		writeErr(w, http.StatusBadRequest, "oauth_state_invalid", "")
		return
	}
	// The spec's error table: error=access_denied → 302 /login?err=cancelled.
	// The sign-in is over, so its state is consumed here for its Next.
	if errParam := r.URL.Query().Get("error"); errParam != "" {
		pending, _, err := s.ghStates.Take(r.Context(), r.URL.Query().Get("state"))
		if err != nil {
			// The person cancelled anyway; only where to land is
			// unknown, so the login page takes them.
			log.WarnContext(r.Context(), "github sign-in cancel: state store", "err", err)
		}
		if pending.ReauthUser != "" {
			http.Redirect(w, r, reauthPageURL(pending.Next, "cancelled"), http.StatusFound)
			return
		}
		if pending.LinkUser != "" {
			http.Redirect(w, r, signInSettingsErrURL("cancelled"), http.StatusFound)
			return
		}
		http.Redirect(w, r, loginErrorURL("cancelled", pending.Next), http.StatusFound)
		return
	}

	in := githuboauth.CallbackInput{
		Code:      r.URL.Query().Get("code"),
		State:     r.URL.Query().Get("state"),
		States:    s.ghStates,
		Client:    s.oauthClient(),
		Users:     s.users,
		Admission: s.signupAdmission(r.Context()),
	}
	// Invite redemption (#170): hand the stashed token to the callback
	// core and expire the cookie unconditionally: whether the claim
	// succeeds, fails, or is skipped, a spent/dead token must not shadow
	// a later invite link in the same browser.
	if s.invites != nil {
		if token := inviteTokenFromRequest(r); token != "" {
			in.InviteToken = token
			clearInviteCookie(w, r)
		}
	}
	out, err := githuboauth.HandleCallback(r.Context(), in)
	if err != nil {
		switch {
		case errors.Is(err, githuboauth.ErrStateInvalid):
			writeErr(w, http.StatusBadRequest, "oauth_state_invalid", "")
		case errors.Is(err, githuboauth.ErrGitHubUnavailable):
			writeErr(w, http.StatusBadGateway, "github_unavailable", "")
		case errors.Is(err, githuboauth.ErrStateUnavailable):
			log.ErrorContext(r.Context(), "github sign-in callback", "err", err)
			w.Header().Set("Retry-After", "5")
			writeErr(w, http.StatusServiceUnavailable, "oauth_unavailable", "could not finish the sign-in; retry shortly")
		case errors.Is(err, githuboauth.ErrProfileInvalid):
			writeErr(w, http.StatusBadGateway, "github_profile_invalid", "")
		default:
			// Refused an account here, the GitHub account may still go to
			// one the person has (signup_link.go).
			if code := signupLinkRefusal(err); code != "" && out.Signup != nil && s.signupCanLink(*out.Signup) {
				p := *out.Signup
				p.Refused, p.LinkChosen = code, true
				s.startPendingSignup(w, r, p)
				return
			}
			s.signupRefused(w, r, err, out.Next)
		}
		return
	}

	// A re-authentication signs no one in: it rotates the session it was
	// started from, when GitHub vouched for that session's own user.
	if out.Reauth != nil {
		s.finishReauth(w, r, out.Reauth.For, methods.Proof{Method: methods.GitHub, UserULID: out.Reauth.Proved}, out.Next)
		return
	}
	// A link signs no one in either: it adds GitHub sign-in to the
	// account it was started for (github_link.go).
	if out.Link != nil {
		s.finishGitHubLink(w, r, *out.Link)
		return
	}
	// A new person: no account yet. They pick a handle on the confirm
	// page, which makes the account (signup_confirm.go).
	if out.Signup != nil {
		s.startPendingSignup(w, r, *out.Signup)
		return
	}
	s.finishSignIn(w, r, out.User, false, out.Next, nil, "")
}

// signupRefused answers a sign-in or signup that admission or the user
// store refused: the login page with the refusal's code, or a retryable 503.
func (s *Server) signupRefused(w http.ResponseWriter, r *http.Request, err error, next string) {
	switch {
	case errors.Is(err, signup.ErrSignupClosed):
		http.Redirect(w, r, loginErrorURL("signup_closed", next), http.StatusFound)
	case errors.Is(err, signup.ErrNotAllowed):
		http.Redirect(w, r, loginErrorURL("not_allowed", next), http.StatusFound)
	case errors.Is(err, signup.ErrServerFull):
		// User cap reached (#249): the login page pitches the
		// waitlist for this code, same as signup_closed/not_allowed.
		http.Redirect(w, r, loginErrorURL("server_full", next), http.StatusFound)
	case errors.Is(err, signup.ErrInviteInvalid):
		http.Redirect(w, r, loginErrorURL("invite_invalid", next), http.StatusFound)
	case errors.Is(err, githuboauth.ErrGitHubNotSignIn):
		// Someone's connected GitHub account that is not their sign-in:
		// it signs no one in and makes no second account.
		http.Redirect(w, r, loginErrorURL("github_not_sign_in", next), http.StatusFound)
	case errors.Is(err, signup.ErrSignupThrottled):
		// Operator-visible flood signal (#201): the refusal is counted
		// in signup_throttled_total; the log line carries the source IP
		// so a single-origin flood is diagnosable from the log alone.
		log.WarnContext(r.Context(), "signup throttled: account-creation velocity cap reached",
			"ip", clientIP(r))
		http.Redirect(w, r, loginErrorURL("signup_throttled", next), http.StatusFound)
	case errors.Is(err, githuboauth.ErrUsersUnavailable):
		// A transient store failure must read as "try again", never
		// as a dead login or a throttled signup. Same retryable shape
		// as oauth_overloaded above.
		log.ErrorContext(r.Context(), "sign-in: user store unavailable", "err", err)
		w.Header().Set("Retry-After", "30")
		writeErr(w, http.StatusServiceUnavailable, "user_store_unavailable",
			"temporary server error; retry shortly")
	default:
		log.ErrorContext(r.Context(), "sign-in", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "")
	}
}

// finishSignIn signs u in after GitHub: the session (mintSession) and the
// redirect to next. newUser marks a signup, whose event carries the landing
// visit's utm tags and referring site.
func (s *Server) finishSignIn(w http.ResponseWriter, r *http.Request, u *users.User, newUser bool, next string, utm map[string]string, landingReferrer string) {
	s.finishSignInBy(w, r, signInGitHub, u, newUser, next, utm, landingReferrer)
}

// finishSignInBy is finishSignIn after a provider round trip of the
// sign_in_method method (signInGitHub, signInOIDC).
func (s *Server) finishSignInBy(w http.ResponseWriter, r *http.Request, method string, u *users.User, newUser bool, next string, utm map[string]string, landingReferrer string) {
	// A fresh account moves the server toward its user cap (#249): drop
	// the cached count so a server at cap-1 closes the gate on the next
	// check instead of a TTL later.
	if newUser {
		s.userCount.Invalidate()
	}

	// Funnel analytics: a fresh account is a signup, everything else a
	// login. A sign-in on the way to a gs login's confirm page counts as a
	// cli one. A signup also carries the utm_* tags of the visit that
	// started the sign-in, so signups can be counted per campaign, and the
	// other site that visit came from (landing_referring_domain), for
	// untagged links.
	event := "login"
	if newUser {
		event = "signup"
	}
	via := "browser"
	if strings.HasPrefix(next, cliConfirmPath+"?") {
		via = "cli"
	}
	props := map[string]any{"method": via}
	if newUser {
		for k, v := range utm {
			props[k] = v
		}
		if landingReferrer != "" {
			props["landing_referring_domain"] = landingReferrer
		}
	}
	u, err := s.mintSession(w, r, sessionMint{User: u, Method: method, Event: event, Props: props})
	if errors.Is(err, errAccountDisabled) {
		// A disabled account is refused at login: no session cookie, no
		// CLI token. Request-time auth also rejects disabled users, but
		// refusing here gives a clear message instead of a dead session.
		http.Redirect(w, r, loginErrorURL("account_disabled", next), http.StatusFound)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "mint session")
		return
	}
	if next == "/dashboard" {
		next = "/" + url.PathEscape(u.Handle)
	}
	http.Redirect(w, r, loginContinueURLHTTPAPI(next), http.StatusFound)
}

// buildAuthorizeURL returns GitHub's authorize URL with the standard
// OAuth params filled in. login, when set, is the account GitHub suggests
// on its sign-in page.
func buildAuthorizeURL(cfg githuboauth.Config, state, login string) string {
	q := url.Values{}
	q.Set("client_id", cfg.ClientID)
	q.Set("scope", "read:user user:email")
	q.Set("state", state)
	q.Set("redirect_uri", cfg.CallbackURL)
	if login != "" {
		q.Set("login", login)
	}
	return cfg.AuthorizeURL() + "?" + q.Encode()
}

// randomState returns a base64url-encoded 32-byte random token.
func randomState() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// loginErrorURL is the login page showing the refusal code, carrying the
// sign-in's next so a retry from there still returns to the page it began
// on. The console destinations ("/", "/dashboard") are left off. An empty
// code is the plain login page.
func loginErrorURL(code, next string) string {
	q := url.Values{}
	if code != "" {
		q.Set("err", code)
	}
	if next = nextpath.Safe(next); next != "/dashboard" && next != "/" {
		q.Set("next", next)
	}
	if len(q) == 0 {
		return "/login"
	}
	return "/login?" + q.Encode()
}

func loginContinueURLHTTPAPI(next string) string {
	return "/login/continue?next=" + url.QueryEscape(nextpath.Safe(next))
}
