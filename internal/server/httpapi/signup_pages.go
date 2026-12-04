package httpapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/nextpath"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The signup page (/signup) and its handle check (/signup/handle). The page
// asks for a handle, then sends the visitor through GitHub or the OIDC
// provider, where the account is made only once they confirm a handle
// after it (signup_confirm.go), or makes a passkey on the page, which
// creates the account at once (passkeys.go).

// handleSignupPage serves GET /signup. A visitor who cannot sign up through
// any path is sent to the login page with the refusal, where the waitlist
// is pitched; a signed-in visitor goes to their home page.
func (s *Server) handleSignupPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if u := ctxUser(r); u != nil {
		http.Redirect(w, r, "/"+url.PathEscape(u.Handle), http.StatusFound)
		return
	}
	next := nextpath.Safe(r.URL.Query().Get("next"))
	inv := s.signupInvite(r)
	passkey := s.PasskeySignupAdmits(r)
	sso := s.oidcSignupAdmits(r.Context(), inviteTokenFromRequest(r))
	d := views.SignupPageData{
		InviterHandle: inv.inviterHandle, Hidden: signupHiddenFields(r, next), PublicHost: s.publicHost(r),
		GitHub: s.oauthClient() != nil, Passkey: passkey, Next: next,
	}
	if sso {
		d.OIDC = s.OIDCLabel()
	}
	if s.oauthClient() == nil {
		// Without GitHub, a passkey or the OIDC provider is the way to
		// create an account.
		if !passkey && !sso {
			http.Redirect(w, r, loginErrorURL(s.signupRefusalCode(r), next), http.StatusFound)
			return
		}
		d.PickHandle = true
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.SignupPage(d).Render(r.Context(), w)
		return
	}
	switch err := s.signupGate(r.Context()).Decide(signup.Request{Method: signup.MethodGitHub}); {
	case inv.live, err == nil, passkey, sso:
		d.PickHandle = true
	case errors.Is(err, signup.ErrNotAllowed):
		// Only GitHub can say whether this visitor is on the allowlist; the
		// handle is picked after it has.
	case inv.present:
		http.Redirect(w, r, loginErrorURL("invite_invalid", next), http.StatusFound)
		return
	case errors.Is(err, signup.ErrServerFull):
		http.Redirect(w, r, loginErrorURL("server_full", next), http.StatusFound)
		return
	default:
		http.Redirect(w, r, loginErrorURL("signup_closed", next), http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SignupPage(d).Render(r.Context(), w)
}

// publicHost is the server's host as people type it ("gitstack.sh"): the
// handle field's prefix, the start of the new account's address. A server
// reached by IP address or localhost has no address worth showing, so it
// returns "" and the field shows no prefix.
func (s *Server) publicHost(r *http.Request) string {
	host := r.Host
	if u, err := url.Parse(s.publicBaseURL(r)); err == nil && u.Host != "" {
		host = u.Host
	}
	return addressHost(host)
}

// addressHost is host when it is a domain name, port kept, and "" for an IP
// address or localhost.
func addressHost(host string) string {
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	name = strings.Trim(name, "[]")
	if name == "" || strings.EqualFold(name, "localhost") || net.ParseIP(name) != nil {
		return ""
	}
	return host
}

// signupHiddenFields is what the page's form carries to /auth/github/start
// beside the handle: next, and the landing visit's attribution (its utm_*
// tags, else ref), as the login page's GitHub link does.
func signupHiddenFields(r *http.Request, next string) []views.SignupHidden {
	var out []views.SignupHidden
	if next != "/dashboard" && next != "/" {
		out = append(out, views.SignupHidden{Name: "next", Value: next})
	}
	q, _ := url.ParseQuery(analytics.LandingAttribution(r))
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, views.SignupHidden{Name: k, Value: q.Get(k)})
	}
	return out
}

// signupInviteState is what the browser's stashed invite says.
type signupInviteState struct {
	// present: the browser carries an invite cookie.
	present bool
	// live: the invite can still be claimed.
	live bool
	// inviterHandle is the live invite's inviter, "" when their account
	// is gone.
	inviterHandle string
}

// signupInvite peeks at the invite the browser stashed at /invite/<token>,
// without claiming it.
func (s *Server) signupInvite(r *http.Request) signupInviteState {
	token := inviteTokenFromRequest(r)
	if token == "" || s.invites == nil {
		return signupInviteState{}
	}
	st := signupInviteState{present: true}
	inv, err := s.invites.Peek(r.Context(), token)
	if err != nil {
		return st
	}
	st.live = true
	if u, ok := s.users.ByULID(r.Context(), inv.InviterULID); ok {
		st.inviterHandle = u.Handle
	}
	return st
}

// SignupOpen reports whether the visitor could create an account now: with
// a passkey (PasskeySignupAdmits) or the OIDC provider (oidcSignupAdmits),
// or GitHub sign-in is configured and
// either anyone may sign up (open mode, below the cap) or the browser holds
// a live invite. The login page offers "Create account" on it.
func (s *Server) SignupOpen(r *http.Request) bool {
	if s.PasskeySignupAdmits(r) || s.oidcSignupAdmits(r.Context(), inviteTokenFromRequest(r)) {
		return true
	}
	if s.oauthClient() == nil {
		return false
	}
	return s.signupGate(r.Context()).OpenTo() || s.signupInvite(r).live
}

// maySignUp reports whether the handle check answers this visitor: one in
// a pending signup that may make an account, or one who could sign up now
// (SignupOpen). Anyone else, a refused signup kept only for its link
// included, would be using it as a free oracle for squatting handles.
func (s *Server) maySignUp(r *http.Request) bool {
	// A store that cannot answer reads as no pending signup: the check
	// then answers only a visitor who could sign up now.
	if p, ok, _ := s.pendingSignup(r); ok {
		return p.Refused == ""
	}
	return s.SignupOpen(r)
}

// handleSignupHandleCheck serves GET /signup/handle?handle=<as typed>, the
// handle field's live check: an htmx fragment saying whether the handle is
// free, taken, reserved or invalid. It answers only a visitor who may sign
// up (403 otherwise, which htmx leaves unswapped), and a visitor over the
// auth-tier rate limit is told to wait rather than refused, so the field
// says why it stopped answering.
func (s *Server) handleSignupHandleCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if ok, err := s.signupCheckLimiter.Allow(r.Context(), clientip.RateKey(r)); err != nil || !ok {
		// A limiter that cannot answer shows as the same wait.
		s.renderHandleCheck(w, r, views.SignupHandleLimited)
		return
	}
	if !s.maySignUp(r) {
		writeErr(w, http.StatusForbidden, "signup_not_open", "")
		return
	}
	h := signup.NormalizeHandle(r.URL.Query().Get("handle"))
	if h == "" {
		s.renderHandleCheck(w, r, views.SignupHandleEmpty)
		return
	}
	st, err := signup.CheckHandle(r.Context(), h, s.handleHeld)
	if err != nil {
		log.ErrorContext(r.Context(), "signup handle check", "err", err)
		writeErr(w, http.StatusServiceUnavailable, "user_store_unavailable", "")
		return
	}
	s.renderHandleCheck(w, r, string(st))
}

func (s *Server) renderHandleCheck(w http.ResponseWriter, r *http.Request, state string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SignupHandleCheck(state).Render(r.Context(), w)
}

// handleHeld reports whether a user or an org holds handle. A store read
// that fails reads as free here; the account insert claims the handle in
// its own transaction and refuses a taken one.
func (s *Server) handleHeld(ctx context.Context, handle string) (bool, error) {
	if _, ok := s.users.ByHandle(ctx, handle); ok {
		return true, nil
	}
	if s.orgNamespaces != nil {
		if _, ok := s.orgNamespaces.ByHandle(ctx, handle); ok {
			return true, nil
		}
	}
	return false, nil
}

// signupRefusalCode is why a visitor on a server without GitHub cannot
// sign up, as the login page's ?err= code: the passkey refusal, else the
// OIDC one.
func (s *Server) signupRefusalCode(r *http.Request) string {
	if code := s.passkeySignupCode(r); code != "" || s.oidc == nil {
		return code
	}
	return signupCheckCode(s.signupAdmission(r.Context()).Check(r.Context(), signup.Request{Method: signup.MethodOIDC}, inviteTokenFromRequest(r)))
}
