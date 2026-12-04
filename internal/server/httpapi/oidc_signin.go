package httpapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/nextpath"
)

// OIDC sign-in (docs/design/2026-11-01-sign-in.md, "Generic OIDC client"):
// one provider per server, configured by GITSTACK_OIDC_*. Every round trip
// leaves for the provider and comes back to /auth/oidc/callback, which
// finishes it by what it was begun for (identity/oidc's Purpose):
//
//   - Sign-in (GET /auth/oidc/start, anonymous): an identity at the issuer
//     signs its account in; a new person the signup gate admits goes to
//     /signup/confirm to pick a handle, and nothing is made until then.
//   - Link (POST /auth/oidc/link, the session's CSRF token as a field,
//     recent sign-in): adds the provider's account to the signed-in
//     user's methods, if the browser is still theirs when it comes back.
//   - Re-authentication (POST /auth/reauth with method oidc): prompt=login
//     and max_age=0, and the ID token's auth_time must be recent.
//
// The state is bound to the browser by the gs_oidc_state cookie. iss and
// sub are the identity and nothing else: an account is never matched by
// email. A provider trusted for emails (GITSTACK_OIDC_TRUST_EMAILS) has the
// verified email it vouches for stored for commit matching only.

// The sign_in_method of an OIDC sign-in, signup or re-authentication.
const signInOIDC = "oidc"

// oidcStateCookieName binds a round trip's state to the browser that
// began it.
const oidcStateCookieName = "gs_oidc_state"

// oidcStateCookiePath limits the cookie to the OIDC routes, so it rides
// along only on the callback.
const oidcStateCookiePath = "/auth/oidc/"

// The OIDC refusal codes beside methods.CodeOIDCUnavailable and
// methods.CodeOIDCReauthStale.
const (
	codeOIDCStateInvalid = "oidc_state_invalid"
	codeOIDCTokenInvalid = "oidc_token_invalid"
	// The settings section's codes for a link: GitHub's link has
	// "cancelled" and "reauth_wrong_account", whose copy names GitHub.
	codeOIDCCancelled    = "oidc_cancelled"
	codeOIDCWrongAccount = "oidc_wrong_account"
)

// oidcRediscoverEvery bounds how often a provider that could not be
// discovered is asked again: a sign-in while it is down answers
// oidc_unavailable at once rather than waiting on it each time.
const oidcRediscoverEvery = 30 * time.Second

// oidcDiscoveryTimeout bounds one discovery, as identity/oidc bounds each
// request to the provider.
const oidcDiscoveryTimeout = 10 * time.Second

// oidcClient is the configured provider: its settings, the begun sign-ins
// (kept across rediscoveries), and the provider once discovery succeeds.
type oidcClient struct {
	cfg         oidc.Config
	opts        oidc.Options
	issuer      string // normalized
	label       string
	trustEmails bool
	pending     *oidc.PendingStore

	// prov is the discovered provider, nil until a discovery succeeds. It
	// is read without a lock: every page's CSP reads it (formActionOrigins).
	prov atomic.Pointer[oidc.Provider]

	// mu guards the discovery's bookkeeping, never a discovery itself.
	mu       sync.Mutex
	tried    time.Time
	lastErr  error
	inflight *oidcDiscovery
}

// oidcDiscovery is one discovery in progress; done closes when p and err
// are set.
type oidcDiscovery struct {
	done chan struct{}
	p    *oidc.Provider
	err  error
}

// provider is the discovered provider, discovering it first when no
// attempt is under oidcRediscoverEvery old. One discovery runs at a time,
// outside the lock and on a context of its own, as identity/oidc's JWKS
// fetch does: callers that need the provider wait for that one (or give up
// with their request), and nothing else waits at all. Inside the interval
// a failed discovery answers its error at once. A failure is
// methods.CodeOIDCUnavailable's.
func (c *oidcClient) provider(ctx context.Context) (*oidc.Provider, error) {
	if p := c.prov.Load(); p != nil {
		return p, nil
	}
	c.mu.Lock()
	if p := c.prov.Load(); p != nil {
		c.mu.Unlock()
		return p, nil
	}
	call := c.inflight
	if call == nil {
		if !c.tried.IsZero() && time.Since(c.tried) < oidcRediscoverEvery {
			err := c.lastErr
			c.mu.Unlock()
			return nil, err
		}
		call = &oidcDiscovery{done: make(chan struct{})}
		c.inflight, c.tried = call, time.Now()
		// The discovery is every waiter's, not this request's: a caller
		// that goes away must not fail it for the others. It has its own
		// deadline, whatever the HTTP client's timeout.
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oidcDiscoveryTimeout)
		go func() {
			defer cancel()
			p, err := oidc.Discover(dctx, c.cfg, c.opts)
			c.mu.Lock()
			if err == nil {
				c.prov.Store(p)
			}
			c.lastErr, c.inflight = err, nil
			c.mu.Unlock()
			call.p, call.err = p, err
			close(call.done)
		}()
	}
	c.mu.Unlock()
	select {
	case <-call.done:
		return call.p, call.err
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: gave up waiting for discovery: %v", oidc.ErrDiscovery, ctx.Err())
	}
}

// cached is the discovered provider, nil before discovery succeeds. It
// never waits.
func (c *oidcClient) cached() *oidc.Provider { return c.prov.Load() }

// WithOIDC gives the server its OIDC provider: cfg (its redirect URI on
// cfg.PublicURL) and whether its verified emails are kept for commit
// matching. It checks cfg without the network (oidc.CheckConfig) and
// discovers the provider in the background; a provider that cannot be
// reached at boot is asked again on the first sign-in.
func (s *Server) WithOIDC(ctx context.Context, cfg oidc.Config, trustEmails bool, opts oidc.Options) error {
	issuer, err := oidc.CheckConfig(cfg)
	if err != nil {
		return err
	}
	pending := oidc.NewPendingStore(opts.Now)
	if s.sharedState != nil {
		pending = oidc.NewSharedPendingStore(s.sharedState, opts.Now)
	}
	c := &oidcClient{
		cfg: cfg, opts: opts, issuer: issuer, label: oidc.Label(cfg), trustEmails: trustEmails,
		pending: pending,
	}
	s.oidc = c
	go func() {
		if _, err := c.provider(ctx); err != nil {
			log.WarnContext(ctx, "oidc: discovery failed; sign-ins will try again", "issuer", issuer, "err", err)
			return
		}
		log.InfoContext(ctx, "oidc: provider discovered", "issuer", issuer)
	}()
	return nil
}

// StartOIDCSweep drops expired begun sign-ins every minute until ctx is
// done. Called by the serve graft node.
func (s *Server) StartOIDCSweep(ctx context.Context, r jobs.Runner) {
	// A shared store is swept by its backend's cluster job.
	if s.oidc == nil || s.oidc.pending.SweptByCluster() {
		return
	}
	r.Start(ctx, jobs.Job{
		Name:     "oidc-pending-sweep",
		Scope:    jobs.PerServer,
		Interval: time.Minute,
		Run: func(ctx context.Context) {
			if err := s.oidc.pending.Sweep(ctx); err != nil {
				log.WarnContext(ctx, "oidc pending sweep", "err", err)
			}
		},
	})
}

// OIDCIssuer is the configured issuer, normalized; "" when OIDC is off.
func (s *Server) OIDCIssuer() string {
	if s.oidc == nil {
		return ""
	}
	return s.oidc.issuer
}

// oidcTrustedIssuer is the issuer whose emails are kept, "" for none.
func (s *Server) oidcTrustedIssuer() string {
	if s.oidc == nil || !s.oidc.trustEmails {
		return ""
	}
	return s.oidc.issuer
}

// PruneOIDCEmails drops every provider's stored emails but the trusted
// issuer's: a provider no longer trusted for emails, or no longer this
// server's, vouches for none. Run at boot.
func (s *Server) PruneOIDCEmails(ctx context.Context) error {
	n, err := s.users.PruneOIDCEmails(ctx, s.oidcTrustedIssuer())
	if err != nil {
		return fmt.Errorf("prune oidc emails: %w", err)
	}
	if n > 0 {
		log.InfoContext(ctx, "oidc: dropped emails from providers not trusted for them", "rows", n)
	}
	return nil
}

// oidcMethod is OIDC sign-in as a methods.Method; Usable is false without
// a provider.
func (s *Server) oidcMethod() methods.OIDCMethod {
	m := methods.OIDCMethod{Users: s.users}
	if s.oidc != nil {
		m.Issuer, m.ProviderName = s.oidc.issuer, s.oidc.label
		m.Reauth = s.beginOIDCReauth
	}
	return m
}

// formActionOrigins are the origins a page's forms may send the browser to
// beyond GitHub: the discovered provider's issuer and authorization
// endpoint, which /signup's form and the link and re-authentication forms
// redirect to. None before discovery proves them (a form that leaves then
// would find the provider unavailable anyway). Every page asks, so it
// never waits on a discovery.
func (s *Server) formActionOrigins() []string {
	if s.oidc == nil {
		return nil
	}
	p := s.oidc.cached()
	if p == nil {
		return nil
	}
	return []string{p.Issuer(), p.AuthorizationEndpoint()}
}

// startOIDC begins a round trip for st: the state, kept with st, bound to
// this browser by the state cookie. It returns the provider's
// authorization URL.
func (s *Server) startOIDC(w http.ResponseWriter, r *http.Request, st oidc.Start) (string, error) {
	p, err := s.oidc.provider(r.Context())
	if err != nil {
		return "", err
	}
	authURL, state, err := p.Begin(r.Context(), s.oidc.pending, st)
	if err != nil {
		return "", err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     oidcStateCookieName,
		Value:    state,
		Path:     oidcStateCookiePath,
		MaxAge:   int(oidc.PendingTTL.Seconds()),
		HttpOnly: true,
		// Lax: the callback is a top-level navigation from the provider.
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
	})
	return authURL, nil
}

// takeOIDCStateCookie is the browser's state, the cookie expired either
// way: a state is good for one callback.
func takeOIDCStateCookie(w http.ResponseWriter, r *http.Request) string {
	http.SetCookie(w, &http.Cookie{
		Name:     oidcStateCookieName,
		Value:    "",
		Path:     oidcStateCookiePath,
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
	})
	if c, err := r.Cookie(oidcStateCookieName); err == nil && len(c.Value) <= 64 {
		return c.Value
	}
	return ""
}

// oidcStartCode is the refusal code a round trip that could not begin
// answers: the provider out of reach, or too many sign-ins in progress.
func oidcStartCode(err error) (string, bool) {
	switch {
	case errors.Is(err, oidc.ErrBusy), errors.Is(err, oidc.ErrStoreUnavailable), errors.Is(err, oidc.ErrDiscovery), errors.Is(err, oidc.ErrIssuerMismatch),
		errors.Is(err, oidc.ErrInsecureEndpoint), errors.Is(err, oidc.ErrConfig):
		return methods.CodeOIDCUnavailable, true
	}
	return "", false
}

// handleOIDCStart serves GET /auth/oidc/start?next=&handle=: an anonymous
// sign-in, or the first step of a signup (handle is what the visitor typed
// on /signup), counted against the client's sign-in budget.
func (s *Server) handleOIDCStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	next := nextpath.Safe(r.URL.Query().Get("next"))
	if s.oidc == nil {
		http.Redirect(w, r, loginErrorURL(methods.CodeOIDCUnavailable, next), http.StatusFound)
		return
	}
	authURL, err := s.startOIDC(w, r, oidc.Start{
		Purpose: oidc.PurposeSignIn, ClientKey: clientip.RateKey(r),
		Next: next, Handle: signupHandleParam(r),
	})
	if err != nil {
		code, ok := oidcStartCode(err)
		if !ok {
			log.ErrorContext(r.Context(), "oidc sign-in: begin", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "start sign-in")
			return
		}
		log.WarnContext(r.Context(), "oidc sign-in could not begin", "err", err)
		http.Redirect(w, r, loginErrorURL(code, next), http.StatusFound)
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

// beginOIDCReauth is the OIDC method's re-authentication: a round trip
// that asks the provider to sign the person in again.
func (s *Server) beginOIDCReauth(w http.ResponseWriter, r *http.Request, in methods.Reauth) (string, error) {
	authURL, err := s.startOIDC(w, r, oidc.Start{Purpose: oidc.PurposeReauth, UserULID: in.User.ULID, Next: in.Next})
	if code, ok := oidcStartCode(err); ok {
		return "", methods.Refused{Code: code, Err: err}
	}
	return authURL, err
}

// handleOIDCLink serves POST /auth/oidc/link: start adding the provider's
// account to the session's user. The CSRF and auth middlewares leave the
// path to it, as they do /auth/github/link.
func (s *Server) handleOIDCLink(w http.ResponseWriter, r *http.Request) {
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
	if s.oidc == nil {
		http.Redirect(w, r, signInSettingsErrURL(methods.CodeOIDCUnavailable), http.StatusSeeOther)
		return
	}
	if !mayAddMethod(sess, time.Now()) {
		http.Redirect(w, r, reauthPageURL(signInSettingsPath, ""), http.StatusSeeOther)
		return
	}
	authURL, err := s.startOIDC(w, r, oidc.Start{Purpose: oidc.PurposeLink, UserULID: u.ULID, Next: signInSettingsPath})
	if err != nil {
		code, ok := oidcStartCode(err)
		if !ok {
			log.ErrorContext(r.Context(), "oidc link: begin", "handle", u.Handle, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "start linking")
			return
		}
		log.WarnContext(r.Context(), "oidc link could not begin", "handle", u.Handle, "err", err)
		http.Redirect(w, r, signInSettingsErrURL(code), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, authURL, http.StatusSeeOther)
}

// handleOIDCCallback serves GET /auth/oidc/callback: identity/oidc checks
// the state against this browser's cookie and the ID token, and the round
// trip finishes as what it was begun for.
func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.oidc == nil {
		http.Redirect(w, r, loginErrorURL(methods.CodeOIDCUnavailable, ""), http.StatusFound)
		return
	}
	browserState := takeOIDCStateCookie(w, r)
	// A refusal drops what this browser began, by its own cookie's state:
	// no later callback can finish it once the cookie is gone. A refusal
	// before Finish consumes the state takes the entry here, so it still
	// lands where the round trip started (a link's settings section, a
	// re-authentication's page). The success path reads the store once,
	// in Finish.
	refuse := func(res oidc.Result, err error) {
		begun, ok, derr := s.oidc.pending.Drop(r.Context(), browserState)
		if derr != nil {
			log.WarnContext(r.Context(), "oidc refused callback: drop state", "err", derr)
		}
		if res.Purpose == "" && ok {
			res = oidc.Result{Purpose: begun.Purpose, UserULID: begun.UserULID, Next: begun.Next}
		}
		s.oidcRefused(w, r, res, err)
	}
	cb, err := oidc.CallbackFromQuery(r.URL.Query())
	if err != nil {
		refuse(oidc.Result{}, err)
		return
	}
	p, err := s.oidc.provider(r.Context())
	if err != nil {
		refuse(oidc.Result{}, fmt.Errorf("%w: %v", oidc.ErrUnavailable, err))
		return
	}
	res, err := p.Finish(r.Context(), s.oidc.pending, browserState, cb)
	if err == nil && len(res.Subject) >= signup.MaxOIDCClaim {
		// OpenID Connect caps sub at 255 characters; an identity is
		// never stored cut short.
		err = fmt.Errorf("%w: sub over %d bytes", oidc.ErrTokenInvalid, signup.MaxOIDCClaim-1)
	}
	if err != nil {
		// A Result with no Purpose was refused before the state was
		// consumed (it is not this browser's): refuse ends the
		// browser's own round trip.
		refuse(res, err)
		return
	}
	switch res.Purpose {
	case oidc.PurposeReauth:
		s.finishOIDCReauth(w, r, res)
	case oidc.PurposeLink:
		s.finishOIDCLink(w, r, res)
	default:
		s.finishOIDCSignIn(w, r, res)
	}
}

// oidcErrCode is the refusal code for a callback identity/oidc refused.
func oidcErrCode(err error) string {
	switch {
	case errors.Is(err, oidc.ErrCancelled):
		return "cancelled"
	case errors.Is(err, oidc.ErrStateInvalid):
		return codeOIDCStateInvalid
	case errors.Is(err, oidc.ErrReauthStale):
		return methods.CodeOIDCReauthStale
	case errors.Is(err, oidc.ErrUnavailable), errors.Is(err, oidc.ErrStoreUnavailable):
		return methods.CodeOIDCUnavailable
	}
	return codeOIDCTokenInvalid
}

// oidcRefused answers a refused callback where its round trip began: the
// re-authentication page, the settings section, or the login page.
func (s *Server) oidcRefused(w http.ResponseWriter, r *http.Request, res oidc.Result, err error) {
	code := oidcErrCode(err)
	if code == "cancelled" {
		log.InfoContext(r.Context(), "oidc sign-in cancelled at the provider", "purpose", string(res.Purpose))
	} else {
		log.WarnContext(r.Context(), "oidc sign-in refused", "purpose", string(res.Purpose), "code", code, "err", err, "ip", clientIP(r))
	}
	switch res.Purpose {
	case oidc.PurposeReauth:
		http.Redirect(w, r, reauthPageURL(res.Next, code), http.StatusFound)
	case oidc.PurposeLink:
		if code == "cancelled" {
			// The section's "cancelled" is GitHub's.
			code = codeOIDCCancelled
		}
		http.Redirect(w, r, signInSettingsErrURL(code), http.StatusFound)
	default:
		http.Redirect(w, r, loginErrorURL(code, res.Next), http.StatusFound)
	}
}

// oidcIdentity is res's identity as the store keeps it, named by the
// account's username, else its email, else its name.
func oidcIdentity(userULID string, id oidc.Identity) users.Identity {
	name := ""
	for _, n := range []string{id.PreferredUsername, id.Email, id.Name} {
		if c, err := users.CleanIdentityName(clip(n, signup.MaxOIDCClaim)); err == nil && c != "" {
			name = c
			break
		}
	}
	return users.Identity{UserULID: userULID, Method: users.MethodOIDC, Provider: id.Issuer, Subject: id.Subject, Name: name}
}

// clip keeps at most n bytes of s, whole runes only.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// recordOIDCUse is what a sign-in through the provider records for the
// user ulid: the identity's last use, and, when the provider is trusted
// for emails, the verified email it vouched for (replacing the last
// one). A failed write is logged; the sign-in stands.
func (s *Server) recordOIDCUse(ctx context.Context, ulid string, id oidc.Identity) {
	if err := s.users.TouchIdentity(ctx, users.MethodOIDC, id.Issuer, id.Subject); err != nil && !errors.Is(err, users.ErrNotFound) {
		log.ErrorContext(ctx, "oidc sign-in: record use", "err", err)
	}
	if !s.oidc.trustEmails || id.Issuer != s.oidc.issuer {
		return
	}
	var emails []string
	if id.EmailVerified && id.Email != "" {
		emails = []string{clip(id.Email, signup.MaxOIDCClaim)}
	}
	if err := s.users.SetOIDCEmails(ctx, ulid, id.Issuer, emails); err != nil {
		log.ErrorContext(ctx, "oidc sign-in: store the provider's emails", "err", err)
	}
}

// finishOIDCSignIn signs in the account the identity names, or sends a new
// person the signup gate admits to pick a handle.
func (s *Server) finishOIDCSignIn(w http.ResponseWriter, r *http.Request, res oidc.Result) {
	ctx := r.Context()
	// The invite the browser stashed, handed to the signup and expired
	// whatever happens, as the GitHub callback does.
	token := ""
	if s.invites != nil {
		if token = inviteTokenFromRequest(r); token != "" {
			clearInviteCookie(w, r)
		}
	}
	u, found, err := s.users.ByIdentity(ctx, users.MethodOIDC, res.Issuer, res.Subject)
	if err != nil {
		s.signupRefused(w, r, fmt.Errorf("%w: %v", githuboauth.ErrUsersUnavailable, err), res.Next)
		return
	}
	if found {
		s.recordOIDCUse(ctx, u.ULID, res.Identity)
		s.finishSignInBy(w, r, signInOIDC, u, false, res.Next, nil, "")
		return
	}
	if err := s.signupAdmission(ctx).Check(ctx, signup.Request{Method: signup.MethodOIDC}, token); err != nil {
		s.signupRefused(w, r, err, res.Next)
		return
	}
	h := signup.NormalizeHandle(res.Handle)
	if len(h) > oidc.MaxHandle {
		h = ""
	}
	s.startPendingSignup(w, r, signup.Pending{
		Method: signup.MethodOIDC,
		OIDC: &signup.OIDCAccount{
			Issuer: res.Issuer, Subject: res.Subject,
			PreferredUsername: clip(res.PreferredUsername, signup.MaxOIDCClaim),
			Name:              clip(res.Name, signup.MaxOIDCClaim),
			Email:             clip(res.Email, signup.MaxOIDCClaim),
			EmailVerified:     res.EmailVerified,
		},
		Handle:      h,
		InviteToken: token,
		Next:        res.Next,
	})
}

// completeOIDCSignup makes the account of the OIDC signup p with handle:
// admission decides again and spends what it costs, and the account, its
// handle and the identity are created in one transaction. An identity
// another tab signed up meanwhile signs that account in (NewUser false).
// Refusals are githuboauth.CompleteSignup's, so the confirm page answers
// both signups the same way.
func (s *Server) completeOIDCSignup(ctx context.Context, p signup.Pending, handle string) (githuboauth.SignupResult, error) {
	acct := p.OIDC
	existing := func() (githuboauth.SignupResult, bool, error) {
		u, found, err := s.users.ByIdentity(ctx, users.MethodOIDC, acct.Issuer, acct.Subject)
		if err != nil {
			return githuboauth.SignupResult{}, false, fmt.Errorf("%w: %v", githuboauth.ErrUsersUnavailable, err)
		}
		return githuboauth.SignupResult{User: u}, found, nil
	}
	if res, found, err := existing(); err != nil || found {
		return res, err
	}
	switch signup.ValidateHandle(handle) {
	case signup.HandleReserved:
		return githuboauth.SignupResult{}, signup.ErrHandleReserved
	case signup.HandleInvalid:
		return githuboauth.SignupResult{}, signup.ErrHandleInvalid
	}
	adm, err := s.signupAdmission(ctx).Admit(ctx, signup.Request{Method: signup.MethodOIDC}, p.InviteToken)
	if err != nil {
		return githuboauth.SignupResult{}, err
	}
	id := oidcIdentity("", oidc.Identity{Issuer: acct.Issuer, Subject: acct.Subject, PreferredUsername: acct.PreferredUsername, Email: acct.Email, Name: acct.Name})
	display, err := users.CleanIdentityName(acct.Name)
	if err != nil {
		display = ""
	}
	u, err := s.users.Create(ctx, users.NewUser{Handle: handle, DisplayName: display, InvitedBy: adm.InvitedBy, Identity: id})
	if err != nil {
		adm.Release(ctx)
		switch {
		case errors.Is(err, users.ErrHandleTaken):
			return githuboauth.SignupResult{}, signup.ErrHandleTaken
		case errors.Is(err, users.ErrIdentityTaken):
			if res, found, err := existing(); err != nil || found {
				return res, err
			}
		}
		return githuboauth.SignupResult{}, fmt.Errorf("create: %w", err)
	}
	adm.Complete(ctx, u.ULID)
	log.InfoContext(ctx, "signup", "handle", u.Handle, "method", signInOIDC)
	return githuboauth.SignupResult{User: u, NewUser: true}, nil
}

// finishOIDCReauth ends a re-authentication the provider came back from:
// the proof is the account the identity signs in, held to the session's
// user by finishReauth.
func (s *Server) finishOIDCReauth(w http.ResponseWriter, r *http.Request, res oidc.Result) {
	ctx := r.Context()
	proof := methods.Proof{Method: methods.OIDC}
	u, found, err := s.users.ByIdentity(ctx, users.MethodOIDC, res.Issuer, res.Subject)
	if err != nil {
		writeInternalErr(r.Context(), w, "reauth", err)
		return
	}
	if found {
		proof.UserULID = u.ULID
		if u.ULID == res.UserULID {
			s.recordOIDCUse(ctx, u.ULID, res.Identity)
		}
	}
	s.finishReauth(w, r, res.UserULID, proof, res.Next)
}

// finishOIDCLink ends a link the provider came back from: the browser must
// still be the account it was begun for, and still recently signed in;
// then the identity joins the account's methods, unless it signs someone
// else in (identity_taken).
func (s *Server) finishOIDCLink(w http.ResponseWriter, r *http.Request, res oidc.Result) {
	ctx := r.Context()
	_, sess, u, ok := s.cookieSession(r)
	if !ok {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(signInSettingsPath), http.StatusFound)
		return
	}
	if u.ULID != res.UserULID {
		log.WarnContext(ctx, "oidc link: the browser signed in as another account",
			"handle", u.Handle, "for", res.UserULID, "ip", clientIP(r))
		http.Redirect(w, r, signInSettingsErrURL(codeOIDCWrongAccount), http.StatusFound)
		return
	}
	if !mayAddMethod(sess, time.Now()) {
		http.Redirect(w, r, reauthPageURL(signInSettingsPath, ""), http.StatusFound)
		return
	}
	id := oidcIdentity(u.ULID, res.Identity)
	switch err := s.users.AddIdentity(ctx, id); {
	case errors.Is(err, users.ErrIdentityTaken):
		holder, found, rerr := s.users.ByIdentity(ctx, id.Method, id.Provider, id.Subject)
		if rerr != nil {
			writeInternalErr(r.Context(), w, "oidc_link", rerr)
			return
		}
		if !found || holder.ULID != u.ULID {
			http.Redirect(w, r, signInSettingsErrURL(codeIdentityTaken), http.StatusFound)
			return
		}
		// Linked already (a second tab): nothing changes, nothing to
		// audit.
	case err != nil:
		log.ErrorContext(ctx, "oidc link", "handle", u.Handle, "err", err)
		writeInternalErr(r.Context(), w, "oidc_link", err)
		return
	default:
		s.auditAuth(ctx, u.ULID, "auth.method_add", map[string]any{
			"method": id.Method, "provider": id.Provider, "subject": id.Subject, "name": id.Name,
		})
		s.notices.SignInChanged(ctx, u, id, s.OIDCLabel(), true)
		if sess.Recovery() {
			if err := s.completeRecovery(w, r, u, sess, id.Method); err != nil {
				writeInternalErr(r.Context(), w, "oidc_link", err)
				return
			}
		}
	}
	s.recordOIDCUse(ctx, u.ULID, res.Identity)
	http.Redirect(w, r, signInSettingsPath, http.StatusFound)
}

// oidcSignupAdmits reports whether the visitor could sign up through the
// OIDC provider now, spending nothing: a provider is configured and
// admission would admit them (open to it, or their invite).
func (s *Server) oidcSignupAdmits(ctx context.Context, inviteToken string) bool {
	if s.oidc == nil {
		return false
	}
	return s.signupAdmission(ctx).Check(ctx, signup.Request{Method: signup.MethodOIDC}, inviteToken) == nil
}

// OIDCLabel is the provider's name, for the pages' buttons; "" when OIDC
// is off.
func (s *Server) OIDCLabel() string {
	if s.oidc == nil {
		return ""
	}
	return s.oidc.label
}
