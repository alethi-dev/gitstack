package httpapi

import (
	"bytes"
	"errors"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/passkeys"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/setup"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The setup wizard's admin account (docs/design/2026-11-11-setup-wizard.md):
// the passkey signup ceremony for the first user of a server with none,
// admitted by the setup token instead of the signup gate. Both halves
// answer 404 once the server has a user, and to a browser without the
// token, so a claimed server shows no trace of them.

// WithSetup wires the setup wizard; nil (the hosted service) leaves its
// routes answering 404.
func (s *Server) WithSetup(st *setup.Setup) { s.setup = st }

// setupAllowed answers 404 unless the server is unclaimed and r carries
// the setup token, and reports whether it may go on.
func (s *Server) setupAllowed(w http.ResponseWriter, r *http.Request) bool {
	if !s.setup.Open(r.Context()) || !s.setup.Authorized(r) {
		writeErr(w, http.StatusNotFound, "not_found", "")
		return false
	}
	return true
}

// handleSetupAdminBegin serves POST /auth/passkey/setup/begin: the passkey
// creation options for the admin's handle.
func (s *Server) handleSetupAdminBegin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.setupAllowed(w, r) || !s.passkeysReady(w) {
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
		passkeyInternal(w, r, "setup admin", err)
		return
	}
	if st != signup.HandleFree {
		signupHandleRefused(w, h, st)
		return
	}
	uid, err := ulid.New()
	if err != nil {
		passkeyInternal(w, r, "setup admin", err)
		return
	}
	id, err := passkeys.UserID(uid)
	if err != nil {
		passkeyInternal(w, r, "setup admin", err)
		return
	}
	opts, key, err := s.passkeys.BeginSignup(r.Context(), passkeys.Account{ID: id, Name: h}, clientip.RateKey(r))
	if errors.Is(err, passkeys.ErrBusy) {
		passkeyBusy(w)
		return
	}
	if err != nil {
		passkeyInternal(w, r, "setup admin", err)
		return
	}
	setPasskeyCookie(w, r, key)
	writeJSON(w, http.StatusOK, opts)
}

// handleSetupAdminFinish serves POST /auth/passkey/setup/finish: the passkey
// verifies and the server's first user is made, an admin, in a
// transaction that fails if any user exists (users.NewUser.First). The
// session is minted fresh and the browser goes on to save its recovery
// codes, then to the rest of setup on /admin/server.
func (s *Server) handleSetupAdminFinish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.setupAllowed(w, r) || !s.passkeysReady(w) {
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
		log.InfoContext(ctx, "setup passkey did not verify", "err", err, "ip", clientIP(r))
		writeErr(w, http.StatusBadRequest, methods.CodePasskeyFailed, "The passkey could not be made. Try again.")
		return
	case err != nil:
		passkeyInternal(w, r, "setup admin", err)
		return
	}
	uid, err := passkeys.UserULID(acct.ID)
	if err != nil {
		passkeyInternal(w, r, "setup admin", err)
		return
	}
	enc, err := passkeys.Encode(*cred)
	if err != nil {
		passkeyInternal(w, r, "setup admin", err)
		return
	}
	u, err := s.users.Create(ctx, users.NewUser{
		ULID: uid, Handle: acct.Name, First: true,
		Identity: users.Identity{
			Method: users.MethodPasskey, Provider: s.passkeys.ID(),
			Subject: passkeys.Subject(cred.ID), Credential: enc,
		},
	})
	switch {
	case errors.Is(err, users.ErrNotFirst):
		s.setup.Claimed()
		writeErr(w, http.StatusNotFound, "not_found", "")
		return
	case errors.Is(err, users.ErrHandleTaken):
		signupHandleRefused(w, acct.Name, signup.HandleTaken)
		return
	case err != nil:
		passkeyInternal(w, r, "setup admin", err)
		return
	}
	s.setup.Claimed()
	s.userCount.Invalidate()
	setup.ClearCookie(w)
	s.auditAuth(ctx, u.ULID, "auth.setup_admin", map[string]any{"handle": u.Handle, "ip": clientIP(r)})
	_, sid, err := s.mintSessionID(w, r, sessionMint{User: u, Method: signInPasskey, Event: "signup", Props: map[string]any{"method": "setup"}})
	if err != nil {
		passkeyInternal(w, r, "setup admin: mint session", err)
		return
	}
	// After the codes, the rest of setup: who can sign up, GitHub, the
	// usage ping (the admin console's server page).
	writeJSON(w, http.StatusOK, map[string]string{"redirect": s.signupRecoveryCodes(r, u, sid, "/admin/server")})
}

// handleSetupPage serves GET /setup: the token step, or the admin step
// once the browser holds the token. 404 once the server has a user.
func (s *Server) handleSetupPage(w http.ResponseWriter, r *http.Request) {
	s.renderSetup(w, r, false)
}

// handleSetupToken serves POST /setup: a right token is kept in the
// browser (setup.SetCookie) and the page goes on to the admin step; a
// wrong one shows the token step again. The token the server makes is 160
// random bits and an operator's is at least setup.MinTokenLen characters,
// so guessing it is no way in.
func (s *Server) handleSetupToken(w http.ResponseWriter, r *http.Request) {
	if !s.setup.Open(r.Context()) {
		s.renderSetup(w, r, false)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	token := r.PostFormValue("token")
	if s.setup.Token.Refused != "" {
		log.ErrorContext(r.Context(), "setup refused: "+s.setup.Token.Refused, "ip", clientIP(r))
		s.renderSetup(w, r, true)
		return
	}
	if !s.setup.Token.Matches(token) {
		log.InfoContext(r.Context(), "setup token refused", "ip", clientIP(r))
		s.renderSetup(w, r, true)
		return
	}
	setup.SetCookie(w, r, strings.TrimSpace(token))
	http.Redirect(w, r, setup.Path, http.StatusSeeOther)
}

func (s *Server) renderSetup(w http.ResponseWriter, r *http.Request, badToken bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.setup.Open(r.Context()) {
		writeErr(w, http.StatusNotFound, "not_found", "")
		return
	}
	refused := s.setup.Token.Refused != ""
	d := views.SetupPageData{
		Authorized:   !badToken && !refused && s.setup.Authorized(r),
		BadToken:     badToken && !refused,
		TokenRefused: refused,
		PublicHost:   s.publicHost(r),
		PasskeysOff:  s.passkeys == nil,
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if badToken {
		w.WriteHeader(http.StatusUnauthorized)
	}
	_ = views.SetupPage(d).Render(r.Context(), w)
}

// SetupOpen reports whether the server is unclaimed, for the HTML pages
// that send every visitor to /setup until it is.
func (s *Server) SetupOpen(r *http.Request) bool { return s.setup.Open(r.Context()) }
