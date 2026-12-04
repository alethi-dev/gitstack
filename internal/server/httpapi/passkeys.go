package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/passkeys"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/nextpath"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Passkeys (docs/design/2026-11-01-sign-in.md, "Passkeys"). Every ceremony
// is two POSTs from the page's script (ui/static/passkeys.js): begin
// answers the options for navigator.credentials and sets the gs_passkey
// cookie to the ceremony's key; finish posts the browser's answer, as
// {"credential": <the PublicKeyCredential as JSON>, ...}, and the cookie
// brings the key back. The relying party comes only from the public URL
// (identity/passkeys); a server without one answers passkey_unavailable.
//
//   - Sign-in (/auth/passkey/signin/*) and signup (/auth/passkey/signup/*)
//     are anonymous: cross-origin protection stands in for the session's
//     CSRF token, as on /signup/confirm, and the auth tier limits them.
//   - Adding a passkey (/auth/passkey/register/*) needs a signed-in,
//     recently authenticated session and its CSRF header.
//   - Re-authentication begins at /auth/passkey/reauth/begin and finishes
//     in the re-authentication page's form POST to /auth/reauth
//     (methods.PasskeyMethod).
//
// Refusals are the JSON error envelope; the script shows its message.
// passkey_locked is a passkey whose signature counter went backwards
// (passkeys.ErrCloneWarning): the passkey is locked for good, so the
// message names it and sends the person to Settings to remove it.

// The sign_in_method of a passkey sign-in, signup or re-authentication.
const signInPasskey = "passkey"

// passkeyCookieName holds a ceremony's key, for the finish to bring back.
const passkeyCookieName = "gs_passkey"

// passkeyCookiePath covers the ceremonies' finishes: /auth/passkey/* and
// the re-authentication's /auth/reauth.
const passkeyCookiePath = "/auth"

// maxPasskeyBody bounds a finish's body: the browser's answer (a few KiB;
// identity/passkeys reads at most 64 KiB of it) and a few short fields.
const maxPasskeyBody = 128 << 10

// The passkey refusal codes, beside methods.CodePasskeyFailed and
// methods.CodePasskeyLocked.
const (
	codePasskeyUnavailable = "passkey_unavailable"
	codePasskeyUnknown     = "passkey_unknown"
	codePasskeyBusy        = "passkey_busy"
	codeIdentityTaken      = "identity_taken"
	codeReauthRequired     = "reauth_required"
)

// WithPasskeys gives the server its relying party (nil: passkeys are
// unusable here, as on a public URL that is an IP address) and whether new
// accounts may sign up with one (GITSTACK_PASSKEY_SIGNUP).
func (s *Server) WithPasskeys(rp *passkeys.RelyingParty, allowSignup bool) {
	s.passkeys = rp
	s.passkeySignup = allowSignup
}

// StartPasskeySweep drops expired ceremonies every minute until ctx is
// done. Called by the serve graft node.
func (s *Server) StartPasskeySweep(ctx context.Context, r jobs.Runner) {
	// A shared store is swept by its backend's cluster job.
	if s.passkeys == nil || s.passkeys.SweptByCluster() {
		return
	}
	r.Start(ctx, jobs.Job{
		Name:     "passkey-ceremony-sweep",
		Scope:    jobs.PerServer,
		Interval: time.Minute,
		Run: func(ctx context.Context) {
			if err := s.passkeys.Sweep(ctx); err != nil {
				log.WarnContext(ctx, "passkey ceremony sweep", "err", err)
			}
		},
	})
}

// passkeyMethod is the passkey sign-in method over this server's relying
// party; Usable is false without one.
func (s *Server) passkeyMethod() methods.PasskeyMethod {
	return methods.PasskeyMethod{Users: s.users, RP: s.passkeys, CeremonyKey: takePasskeyCookie}
}

// PasskeysUsable reports whether this server offers passkeys: its public
// URL is a domain on https (or localhost).
func (s *Server) PasskeysUsable() bool { return s.passkeys != nil }

// setPasskeyCookie hands the browser a ceremony's key.
func setPasskeyCookie(w http.ResponseWriter, r *http.Request, key string) {
	http.SetCookie(w, &http.Cookie{
		Name:     passkeyCookieName,
		Value:    key,
		Path:     passkeyCookiePath,
		MaxAge:   int(passkeys.CeremonyTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   isSecureRequest(r),
	})
}

// takePasskeyCookie reads the browser's ceremony key and expires the
// cookie: a key finishes one ceremony.
func takePasskeyCookie(w http.ResponseWriter, r *http.Request) string {
	key := ""
	if c, err := r.Cookie(passkeyCookieName); err == nil && len(c.Value) <= 64 {
		key = c.Value
	}
	http.SetCookie(w, &http.Cookie{
		Name:     passkeyCookieName,
		Value:    "",
		Path:     passkeyCookiePath,
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   isSecureRequest(r),
	})
	return key
}

// passkeyRequest is a ceremony POST's body. Credential is the browser's
// answer, on a finish; the other fields are each ceremony's own.
type passkeyRequest struct {
	Credential json.RawMessage `json:"credential"`
	// Next is where a sign-in or signup goes once it is done.
	Next string `json:"next"`
	// Handle is a signup's picked handle (begin).
	Handle string `json:"handle"`
	// Name is a new passkey's label (register finish).
	Name string `json:"name"`
	// Return is the settings page a stale session's re-authentication
	// comes back to (register begin).
	Return string `json:"return"`
}

// readPasskeyRequest decodes the body; ok false has answered the request.
func readPasskeyRequest(w http.ResponseWriter, r *http.Request) (passkeyRequest, bool) {
	var req passkeyRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxPasskeyBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", "")
		return passkeyRequest{}, false
	}
	return req, true
}

// passkeysReady answers passkey_unavailable on a server without a relying
// party, and reports whether it has one.
func (s *Server) passkeysReady(w http.ResponseWriter) bool {
	if s.passkeys == nil {
		writeErr(w, http.StatusNotFound, codePasskeyUnavailable, "Passkeys are not available on this server.")
		return false
	}
	return true
}

// passkeyInternal logs a failure the person cannot fix and answers 500.
func passkeyInternal(w http.ResponseWriter, r *http.Request, what string, err error) {
	log.ErrorContext(r.Context(), what, "err", err)
	if errors.Is(err, passkeys.ErrStoreUnavailable) {
		// The ceremony store did not answer; nothing was decided, so the
		// person tries again.
		w.Header().Set("Retry-After", "5")
		writeErr(w, http.StatusServiceUnavailable, "passkey_unavailable", "Couldn't reach the server's sign-in state. Try again in a moment.")
		return
	}
	writeErr(w, http.StatusInternalServerError, "internal", "")
}

// passkeyBusy answers a full ceremony store, which empties as ceremonies
// expire.
func passkeyBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "60")
	writeErr(w, http.StatusServiceUnavailable, codePasskeyBusy, "Too many passkey sign-ins are in progress. Try again in a minute.")
}

// passkeyLabel names a passkey in a message: its label in quotes, or
// "This passkey".
func passkeyLabel(name string) string {
	if name == "" {
		return "This passkey"
	}
	return "The passkey “" + name + "”"
}

// handlePasskeySignInBegin serves POST /auth/passkey/signin/begin: the
// options for a discoverable sign-in (any passkey the authenticator holds
// for this server), counted against the client's sign-in budget.
func (s *Server) handlePasskeySignInBegin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.passkeysReady(w) {
		return
	}
	opts, key, err := s.passkeys.BeginSignIn(r.Context(), clientip.RateKey(r))
	if errors.Is(err, passkeys.ErrBusy) {
		passkeyBusy(w)
		return
	}
	if err != nil {
		passkeyInternal(w, r, "passkey sign-in", err)
		return
	}
	setPasskeyCookie(w, r, key)
	writeJSON(w, http.StatusOK, opts)
}

// handlePasskeySignInFinish serves POST /auth/passkey/signin/finish: the
// passkey names its account (the identity keyed by this RP ID and the
// credential id), the library checks the signature, and the account is
// signed in. The answer is {"redirect": <where to go>}.
func (s *Server) handlePasskeySignInFinish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.passkeysReady(w) {
		return
	}
	key := takePasskeyCookie(w, r)
	req, ok := readPasskeyRequest(w, r)
	if !ok {
		return
	}
	next := nextpath.Safe(req.Next)
	pm := s.passkeyMethod()
	ctx := r.Context()
	var who *users.User
	var ident users.Identity
	lookup := func(credID, _ []byte) (passkeys.Account, error) {
		subject := passkeys.Subject(credID)
		u, found, err := s.users.ByIdentity(ctx, users.MethodPasskey, s.passkeys.ID(), subject)
		if err != nil {
			return passkeys.Account{}, err
		}
		if !found {
			return passkeys.Account{}, passkeys.ErrUnknownCredential
		}
		ids, err := s.users.Identities(ctx, u.ULID)
		if err != nil {
			return passkeys.Account{}, err
		}
		for _, id := range ids {
			if id.Is(users.MethodPasskey, s.passkeys.ID(), subject) {
				ident = id
			}
		}
		who = u
		return pm.AccountFrom(u, ids, true)
	}
	_, cred, err := s.passkeys.FinishSignIn(r.Context(), key, bytes.NewReader(req.Credential), lookup)
	switch {
	case errors.Is(err, passkeys.ErrUnknownCredential):
		writeErr(w, http.StatusUnauthorized, codePasskeyUnknown, "That passkey is not recognized here.")
		return
	case errors.Is(err, passkeys.ErrCloneWarning):
		s.passkeyLocked(w, r, who, ident, *cred)
		return
	case errors.Is(err, passkeys.ErrVerify), errors.Is(err, passkeys.ErrCeremonyUnknown):
		log.InfoContext(ctx, "passkey sign-in did not verify", "err", err, "ip", clientIP(r))
		writeErr(w, http.StatusBadRequest, methods.CodePasskeyFailed, "Passkey sign-in failed. Try again.")
		return
	case err != nil:
		passkeyInternal(w, r, "passkey sign-in", err)
		return
	}
	if err := pm.RecordUse(ctx, who.ULID, *cred); err != nil {
		log.ErrorContext(ctx, "passkey sign-in", "handle", who.Handle, "err", err)
	}
	method := "browser"
	if strings.HasPrefix(next, cliConfirmPath+"?") {
		method = "cli"
	}
	u, err := s.mintSession(w, r, sessionMint{User: who, Method: signInPasskey, Event: "login", Props: map[string]any{"method": method}})
	if errors.Is(err, errAccountDisabled) {
		writeErr(w, http.StatusForbidden, "account_disabled", "This account is disabled.")
		return
	}
	if err != nil {
		passkeyInternal(w, r, "passkey sign-in: mint session", err)
		return
	}
	if next == "/dashboard" {
		next = "/" + url.PathEscape(u.Handle)
	}
	writeJSON(w, http.StatusOK, map[string]string{"redirect": loginContinueURLHTTPAPI(next)})
}

// passkeyLocked answers a sign-in or re-authentication whose passkey's
// signature counter went backwards: the lock is stored (the passkey no
// longer counts as a working method, and Settings shows it locked), the
// event audited, and the person told to remove it.
func (s *Server) passkeyLocked(w http.ResponseWriter, r *http.Request, u *users.User, ident users.Identity, cred webauthn.Credential) {
	ctx := r.Context()
	if u != nil {
		if err := s.passkeyMethod().Lock(ctx, u.ULID, cred); err != nil {
			log.ErrorContext(ctx, "passkey clone warning: store the lock", "handle", u.Handle, "err", err)
		}
		log.WarnContext(ctx, "passkey clone warning: signature counter went backwards",
			"handle", u.Handle, "subject", ident.Subject, "ip", clientIP(r))
		s.auditAuth(ctx, u.ULID, "auth.passkey_locked", map[string]any{
			"method": ident.Method, "provider": ident.Provider, "subject": ident.Subject, "name": ident.Name,
		})
	}
	writeErr(w, http.StatusForbidden, methods.CodePasskeyLocked,
		passkeyLabel(ident.Name)+" is locked because it may have been copied. Sign in another way, then remove it in Settings.")
}

// recentSession is the browser's session for beginning to add a passkey,
// when its sign-in stays recent for as long as the ceremony may take: a
// sign-in that would go stale before the browser answers would leave the
// new passkey on the device and none on the account. ok false has
// answered: 401 with no session, 403 reauth_required (with the
// re-authentication page returning to back) otherwise.
func (s *Server) recentSession(w http.ResponseWriter, r *http.Request, back string) (*users.User, bool) {
	_, sess, u, ok := s.cookieSession(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "")
		return nil, false
	}
	if !sess.Recovery() && !sess.AuthedWithin(time.Now().Add(passkeys.CeremonyTTL), sessions.RecentAuth) {
		writeErrDetails(w, http.StatusForbidden, codeReauthRequired, "Sign in again to add a passkey.",
			map[string]any{"redirect": reauthPageURL(back, "")})
		return nil, false
	}
	return u, true
}

// passkeyReturn is where a stale session's re-authentication returns from
// Add passkey: the settings page the request names, else the section.
func passkeyReturn(back string) string {
	if back = nextpath.Safe(back); strings.HasPrefix(back, "/settings") {
		return back
	}
	return signInSettingsPath
}

// handlePasskeyRegisterBegin serves POST /auth/passkey/register/begin: the
// options for adding a passkey to the signed-in account, excluding the
// passkeys it has for this server.
func (s *Server) handlePasskeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.passkeysReady(w) {
		return
	}
	req, ok := readPasskeyRequest(w, r)
	if !ok {
		return
	}
	u, ok := s.recentSession(w, r, passkeyReturn(req.Return))
	if !ok {
		return
	}
	acct, err := s.passkeyMethod().Account(r.Context(), u, true)
	if err != nil {
		passkeyInternal(w, r, "passkey register", err)
		return
	}
	opts, key, err := s.passkeys.BeginRegistration(r.Context(), acct)
	if errors.Is(err, passkeys.ErrBusy) {
		passkeyBusy(w)
		return
	}
	if err != nil {
		passkeyInternal(w, r, "passkey register", err)
		return
	}
	setPasskeyCookie(w, r, key)
	writeJSON(w, http.StatusOK, opts)
}

// handlePasskeyRegisterFinish serves POST /auth/passkey/register/finish:
// the new passkey, labeled with the request's name, becomes one of the
// account's sign-in methods. Only a begin from a recently signed-in
// session starts a ceremony. The ceremony must be the session's own user's
// (reauth_wrong_account otherwise), and a credential id another identity
// holds is identity_taken.
func (s *Server) handlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.passkeysReady(w) {
		return
	}
	key := takePasskeyCookie(w, r)
	req, ok := readPasskeyRequest(w, r)
	if !ok {
		return
	}
	// The begin held the sign-in to stay recent through the ceremony, so
	// the finish needs only the session and, below, the ceremony's user.
	_, sess, u, ok := s.cookieSession(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}
	name, err := users.CleanIdentityName(req.Name)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_name", "Use a name of up to 64 characters.")
		return
	}
	ctx := r.Context()
	acct, err := s.passkeyMethod().Account(ctx, u, true)
	if err != nil {
		passkeyInternal(w, r, "passkey register", err)
		return
	}
	cred, err := s.passkeys.FinishRegistration(r.Context(), key, acct, bytes.NewReader(req.Credential))
	switch {
	case errors.Is(err, passkeys.ErrWrongUser):
		writeErr(w, http.StatusForbidden, "reauth_wrong_account", "This browser signed in to another account while the passkey was being made. Try again.")
		return
	case errors.Is(err, passkeys.ErrVerify), errors.Is(err, passkeys.ErrCeremonyUnknown):
		log.InfoContext(ctx, "passkey registration did not verify", "handle", u.Handle, "err", err)
		writeErr(w, http.StatusBadRequest, methods.CodePasskeyFailed, "The passkey could not be added. Try again.")
		return
	case err != nil:
		passkeyInternal(w, r, "passkey register", err)
		return
	}
	enc, err := passkeys.Encode(*cred)
	if err != nil {
		passkeyInternal(w, r, "passkey register", err)
		return
	}
	id := users.Identity{
		UserULID: u.ULID, Method: users.MethodPasskey, Provider: s.passkeys.ID(),
		Subject: passkeys.Subject(cred.ID), Name: name, Credential: enc,
	}
	switch err := s.users.AddIdentity(ctx, id); {
	case errors.Is(err, users.ErrIdentityTaken):
		writeErr(w, http.StatusConflict, codeIdentityTaken, "That passkey is already a sign-in method for an account.")
		return
	case err != nil:
		passkeyInternal(w, r, "passkey register", err)
		return
	}
	s.auditAuth(ctx, u.ULID, "auth.method_add", map[string]any{
		"method": id.Method, "provider": id.Provider, "subject": id.Subject, "name": name,
	})
	s.notices.SignInChanged(ctx, u, id, "", true)
	if sess.Recovery() {
		if err := s.completeRecovery(w, r, u, sess, id.Method); err != nil {
			passkeyInternal(w, r, "passkey register: complete the recovery", err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"redirect": signInSettingsPath})
}

// handlePasskeyReauthBegin serves POST /auth/passkey/reauth/begin: the
// options for re-authenticating the signed-in account with one of its own
// working passkeys. The browser's answer goes to /auth/reauth.
func (s *Server) handlePasskeyReauthBegin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.passkeysReady(w) {
		return
	}
	_, _, u, ok := s.cookieSession(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}
	acct, err := s.passkeyMethod().Account(r.Context(), u, false)
	if err != nil {
		passkeyInternal(w, r, "passkey re-authentication", err)
		return
	}
	opts, key, err := s.passkeys.BeginReauth(r.Context(), acct)
	switch {
	case errors.Is(err, passkeys.ErrUnknownCredential):
		writeErr(w, http.StatusBadRequest, "invalid_request", "This account has no passkey that works here.")
		return
	case errors.Is(err, passkeys.ErrBusy):
		passkeyBusy(w)
		return
	case err != nil:
		passkeyInternal(w, r, "passkey re-authentication", err)
		return
	}
	setPasskeyCookie(w, r, key)
	writeJSON(w, http.StatusOK, opts)
}

// passkeySignupOn reports whether this server takes passkey signups at
// all: a relying party, and GITSTACK_PASSKEY_SIGNUP.
func (s *Server) passkeySignupOn() bool { return s.passkeys != nil && s.passkeySignup }

// PasskeySignupAdmits reports whether the visitor could sign up with a
// passkey now, spending nothing: passkey signup is on and admission would
// admit them (open to passkeys, or their invite).
func (s *Server) PasskeySignupAdmits(r *http.Request) bool {
	return s.passkeySignupAdmitsToken(r.Context(), inviteTokenFromRequest(r))
}

// passkeySignupAdmitsToken is PasskeySignupAdmits for the invite token
// (the invite landing's, before its cookie is set).
func (s *Server) passkeySignupAdmitsToken(ctx context.Context, token string) bool {
	if !s.passkeySignupOn() {
		return false
	}
	return s.signupAdmission(ctx).Check(ctx, signup.Request{Method: signup.MethodPasskey}, token) == nil
}

// passkeySignupCode is why a passkey signup would be refused, as the login
// page's ?err= code; "" when it would be admitted or is off.
func (s *Server) passkeySignupCode(r *http.Request) string {
	if !s.passkeySignupOn() {
		return ""
	}
	return signupCheckCode(s.signupAdmission(r.Context()).Check(r.Context(), signup.Request{Method: signup.MethodPasskey}, inviteTokenFromRequest(r)))
}

// signupCheckCode is an admission Check's refusal as the login page's ?err=
// code; "" for none.
func signupCheckCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, signup.ErrNotAllowed):
		return "invite_required"
	case errors.Is(err, signup.ErrServerFull):
		return "server_full"
	case errors.Is(err, signup.ErrInviteInvalid):
		return "invite_invalid"
	default:
		return "signup_closed"
	}
}

// passkeySignupRefused answers an admission refusal as JSON, the codes
// the GitHub signup lands on /login with.
func (s *Server) passkeySignupRefused(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, signup.ErrNotAllowed):
		// The allowlist names GitHub logins, so only an invite admits a
		// passkey signup there.
		writeErr(w, http.StatusForbidden, "invite_required", "Creating an account with a passkey needs an invite.")
	case errors.Is(err, signup.ErrSignupClosed):
		writeErr(w, http.StatusForbidden, "signup_closed", "This server isn't accepting new accounts.")
	case errors.Is(err, signup.ErrServerFull):
		writeErr(w, http.StatusForbidden, "server_full", "This server is at capacity.")
	case errors.Is(err, signup.ErrInviteInvalid):
		writeErr(w, http.StatusForbidden, "invite_invalid", "This invite link is no longer valid.")
	case errors.Is(err, signup.ErrSignupThrottled):
		log.WarnContext(r.Context(), "signup throttled: account-creation velocity cap reached", "ip", clientIP(r))
		w.Header().Set("Retry-After", "300")
		writeErr(w, http.StatusTooManyRequests, "signup_throttled", "Too many new accounts are being created right now. Try again in a few minutes.")
	default:
		passkeyInternal(w, r, "passkey signup", err)
	}
}

// signupHandleRefused answers a handle the picker would refuse.
func signupHandleRefused(w http.ResponseWriter, h string, st signup.HandleState) {
	switch st {
	case signup.HandleTaken:
		writeErr(w, http.StatusConflict, "handle_taken", h+" is taken. Pick another handle.")
	case signup.HandleReserved:
		writeErr(w, http.StatusConflict, "handle_reserved", h+" is reserved. Pick another handle.")
	default:
		writeErr(w, http.StatusBadRequest, "handle_invalid", "Lowercase letters, numbers and single hyphens, up to 39 characters.")
	}
}

// handlePasskeySignupBegin serves POST /auth/passkey/signup/begin: check
// the handle and admission (spending nothing), then the options to make
// the new account's first passkey, for an account id minted now. The
// ceremony counts against the client's sign-in budget.
func (s *Server) handlePasskeySignupBegin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.passkeySignupOn() {
		writeErr(w, http.StatusNotFound, codePasskeyUnavailable, "Creating an account with a passkey is not available on this server.")
		return
	}
	req, ok := readPasskeyRequest(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	h := signup.NormalizeHandle(req.Handle)
	st, err := signup.CheckHandle(ctx, h, s.handleHeld)
	if err != nil {
		passkeyInternal(w, r, "passkey signup", err)
		return
	}
	if st != signup.HandleFree {
		signupHandleRefused(w, h, st)
		return
	}
	if err := s.signupAdmission(ctx).Check(ctx, signup.Request{Method: signup.MethodPasskey}, inviteTokenFromRequest(r)); err != nil {
		s.passkeySignupRefused(w, r, err)
		return
	}
	uid, err := ulid.New()
	if err != nil {
		passkeyInternal(w, r, "passkey signup", err)
		return
	}
	id, err := passkeys.UserID(uid)
	if err != nil {
		passkeyInternal(w, r, "passkey signup", err)
		return
	}
	opts, key, err := s.passkeys.BeginSignup(r.Context(), passkeys.Account{ID: id, Name: h}, clientip.RateKey(r))
	if errors.Is(err, passkeys.ErrBusy) {
		passkeyBusy(w)
		return
	}
	if err != nil {
		passkeyInternal(w, r, "passkey signup", err)
		return
	}
	setPasskeyCookie(w, r, key)
	writeJSON(w, http.StatusOK, opts)
}

// handlePasskeySignupFinish serves POST /auth/passkey/signup/finish: the
// passkey verifies, admission decides again and spends what it costs (an
// invite, a throttle slot), and the account, its handle and the passkey
// are created in one transaction (users.Store.Create) under the id the
// authenticator holds. A handle taken since the begin asks for another.
func (s *Server) handlePasskeySignupFinish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.passkeySignupOn() {
		writeErr(w, http.StatusNotFound, codePasskeyUnavailable, "Creating an account with a passkey is not available on this server.")
		return
	}
	key := takePasskeyCookie(w, r)
	req, ok := readPasskeyRequest(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	acct, cred, err := s.passkeys.FinishSignup(r.Context(), key, bytes.NewReader(req.Credential))
	switch {
	case errors.Is(err, passkeys.ErrVerify), errors.Is(err, passkeys.ErrCeremonyUnknown):
		log.InfoContext(ctx, "passkey signup did not verify", "err", err, "ip", clientIP(r))
		writeErr(w, http.StatusBadRequest, methods.CodePasskeyFailed, "The passkey could not be made. Try again.")
		return
	case err != nil:
		passkeyInternal(w, r, "passkey signup", err)
		return
	}
	uid, err := passkeys.UserULID(acct.ID)
	if err != nil {
		passkeyInternal(w, r, "passkey signup", err)
		return
	}
	enc, err := passkeys.Encode(*cred)
	if err != nil {
		passkeyInternal(w, r, "passkey signup", err)
		return
	}
	h := acct.Name
	if st, err := signup.CheckHandle(ctx, h, s.handleHeld); err == nil && st != signup.HandleFree {
		signupHandleRefused(w, h, st)
		return
	}
	token := inviteTokenFromRequest(r)
	adm, err := s.signupAdmission(ctx).Admit(ctx, signup.Request{Method: signup.MethodPasskey}, token)
	if err != nil {
		s.passkeySignupRefused(w, r, err)
		return
	}
	u, err := s.users.Create(ctx, users.NewUser{
		ULID: uid, Handle: h, InvitedBy: adm.InvitedBy,
		Identity: users.Identity{
			Method: users.MethodPasskey, Provider: s.passkeys.ID(),
			Subject: passkeys.Subject(cred.ID), Credential: enc,
		},
	})
	if err != nil {
		adm.Release(ctx)
		switch {
		case errors.Is(err, users.ErrHandleTaken):
			signupHandleRefused(w, h, signup.HandleTaken)
		case errors.Is(err, users.ErrIdentityTaken):
			writeErr(w, http.StatusConflict, codeIdentityTaken, "That passkey is already a sign-in method for an account.")
		default:
			passkeyInternal(w, r, "passkey signup", err)
		}
		return
	}
	adm.Complete(ctx, u.ULID)
	if token != "" {
		clearInviteCookie(w, r)
	}
	s.userCount.Invalidate()
	props := map[string]any{"method": "browser"}
	for k, v := range analytics.LandingUTM(r) {
		props[k] = v
	}
	if ref := analytics.LandingReferrer(r); ref != "" {
		props["landing_referring_domain"] = ref
	}
	_, sid, err := s.mintSessionID(w, r, sessionMint{User: u, Method: signInPasskey, Event: "signup", Props: props})
	if err != nil {
		passkeyInternal(w, r, "passkey signup: mint session", err)
		return
	}
	next := nextpath.Safe(req.Next)
	if next == "/dashboard" || next == "/" {
		next = "/" + url.PathEscape(u.Handle)
	}
	writeJSON(w, http.StatusOK, map[string]string{"redirect": s.signupRecoveryCodes(r, u, sid, next)})
}

// signupRecoveryCodes generates a passkey signup's first set of recovery
// codes and returns where the browser goes next: the page that shows them
// (held for it under the new session), which stores them when the person
// confirms they saved them and continues to next. A passkey-only account
// has no other way back in, so the set comes without asking. A failed
// generate is logged and the browser goes straight on; Settings offers one.
func (s *Server) signupRecoveryCodes(r *http.Request, u *users.User, sid, next string) string {
	cont := loginContinueURLHTTPAPI(next)
	if s.recoveryCodes == nil {
		return cont
	}
	codes, err := recoverycodes.Generate()
	if err != nil {
		log.ErrorContext(r.Context(), "passkey signup: generate recovery codes", "handle", u.Handle, "err", err)
		return cont
	}
	if err := s.recoveryCodes.Hold(r.Context(), sid, recoverycodes.Held{UserULID: u.ULID, Codes: codes, Signup: true}); err != nil {
		// Like a failed generate: the account is made, and Settings
		// offers a set.
		log.ErrorContext(r.Context(), "passkey signup: hold recovery codes", "handle", u.Handle, "err", err)
		return cont
	}
	return signupRecoveryCodesPath + "?next=" + url.QueryEscape(nextpath.Safe(next))
}
