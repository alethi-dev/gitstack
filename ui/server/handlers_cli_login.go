package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/clihandshake"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The gs login confirm page. `gs login` opens /login/cli?h=<handshake id>;
// the browser signs in first if it needs to, then the signed-in person
// sees what is asking (the name the device gave itself, when and from
// which address the login started) and approves or denies it. Signing in
// never approves a login by itself.
//
// Approve needs the user code gs printed in the terminal that started the
// login, typed into the page, so following a link alone approves nothing.
// It does not stop a lure that carries the attacker's code too ("enter
// BCDF-GHJK to verify your account", RFC 8628 section 5.4). Against that
// the page shows where the login started and, from another network, warns
// and makes Deny the primary button (cliLoginConfirm): keep that warning.
// The page never shows the code and never fills the field in, not even
// from the link: a link that carried the code could carry the attacker's
// code just as well, which would undo the check.
//
// Approve and Deny are POSTs bound to the browser's session: the session
// cookie names the account the token is minted for, and the session's CSRF
// token must ride in X-CSRF-Token (htmx sends it from the page's meta tag).
// A handshake approves or denies once (clihandshake refuses a second
// decision) and expires with the handshake's TTL. A GET never changes it.

// CLILogins is the gs login handshake as the confirm page drives it. The
// serve graft node wires it over clihandshake.Store and the devices store.
type CLILogins interface {
	// Lookup returns the live handshake, without its token. An error
	// (clihandshake.ErrStoreUnavailable) means the store could not say.
	Lookup(ctx context.Context, handshakeID string) (clihandshake.Pending, bool, error)
	// Approve checks code against the login's user code, then mints a
	// device token for user and attaches it to the handshake for the CLI
	// to claim, returning the new device's ULID. clihandshake.ErrWrongCode
	// is a wrong code, and clihandshake.ErrLocked the wrong code that
	// locked the login. clihandshake.ErrNotFound and
	// clihandshake.ErrNotPending report a handshake that expired or was
	// already decided. No device is left behind in any of these.
	Approve(ctx context.Context, handshakeID, code string, user *users.User) (string, error)
	// Deny cancels the handshake; the CLI's next claim learns it.
	Deny(ctx context.Context, handshakeID string) error
}

// cliLoginPath is the confirm page; gs's browser_url points here.
const cliLoginPath = "/login/cli"

// handleCLILogin serves GET /login/cli?h=<id>.
func (s *Server) handleCLILogin(w http.ResponseWriter, r *http.Request) {
	noFraming(w)
	if s.opts.CLILogins == nil {
		http.NotFound(w, r)
		return
	}
	id := r.URL.Query().Get("h")
	p, ok, err := s.opts.CLILogins.Lookup(r.Context(), id)
	if err != nil {
		s.serverError(w, r, "gs login lookup failed", err, "handshake", id)
		return
	}
	if !ok || p.Status != clihandshake.StatusPending {
		s.renderCLILogin(w, r, views.CLILoginData{State: views.CLILoginGone})
		return
	}
	user, sess, signedIn := s.currentSession(r)
	here := cliLoginPath + "?h=" + url.QueryEscape(id)
	if !signedIn {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(here), http.StatusFound)
		return
	}
	// Approving needs a recent sign-in, so a stolen or forgotten session
	// cannot hand out a device token by itself: sign in again first.
	if !sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		http.Redirect(w, r, reauthURL(here), http.StatusFound)
		return
	}
	s.renderCLILogin(w, r, cliLoginConfirmData(r, user, sess, id, p, ""))
}

// cliLoginConfirmData is the confirm page for login id, with codeError
// above the code field ("" for none).
func cliLoginConfirmData(r *http.Request, user *users.User, sess sessions.Session, id string, p clihandshake.Pending, codeError string) views.CLILoginData {
	return views.CLILoginData{
		State:        views.CLILoginConfirm,
		CSRF:         sess.CSRFToken,
		HandshakeID:  id,
		Handle:       user.Handle,
		DeviceName:   p.DeviceName,
		Started:      settingsAgo(p.StartedAt, time.Now()),
		StartIP:      p.StartIP,
		OtherNetwork: p.StartIP == "" || p.StartIP != requestIP(r),
		CodeError:    codeError,
		AskCode:      !p.CodeOptional,
		Agent:        p.Agent,
	}
}

// handleCLILoginApprove serves POST /login/cli/approve.
func (s *Server) handleCLILoginApprove(w http.ResponseWriter, r *http.Request) {
	s.decideCLILogin(w, r, true)
}

// handleCLILoginDeny serves POST /login/cli/deny.
func (s *Server) handleCLILoginDeny(w http.ResponseWriter, r *http.Request) {
	s.decideCLILogin(w, r, false)
}

// decideCLILogin approves or denies the handshake named by the form's h.
func (s *Server) decideCLILogin(w http.ResponseWriter, r *http.Request, approve bool) {
	noFraming(w)
	if s.opts.CLILogins == nil {
		http.NotFound(w, r)
		return
	}
	user, sess, signedIn := s.currentSession(r)
	if !signedIn {
		http.Error(w, "Sign in first.", http.StatusUnauthorized)
		return
	}
	csrf := sess.CSRFToken
	// The app's CSRF middleware checks this too; the check is repeated
	// here so a decision is never made without the session's own token,
	// whatever else the request carries.
	got := r.Header.Get("X-CSRF-Token")
	if csrf == "" || got == "" || subtle.ConstantTimeCompare([]byte(csrf), []byte(got)) != 1 {
		http.Error(w, "CSRF token missing or invalid.", http.StatusForbidden)
		return
	}
	id := r.PostFormValue("h")
	// The boosted form would leave the POST's URL in the address bar,
	// where a reload answers 405. Show the confirm page's URL instead; a
	// reload there says the login is spent.
	w.Header().Set("HX-Push-Url", cliLoginPath+"?h="+url.QueryEscape(id))
	p, ok, err := s.opts.CLILogins.Lookup(r.Context(), id)
	if err != nil {
		s.serverError(w, r, "gs login lookup failed", err, "handshake", id)
		return
	}
	if !ok || p.Status != clihandshake.StatusPending {
		s.renderCLILogin(w, r, views.CLILoginData{State: views.CLILoginGone})
		return
	}
	// Approve needs a recent sign-in as the page did (reauth_required):
	// a page left open past the window signs in again first. Deny never
	// does.
	if approve && !sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		log.InfoContext(r.Context(), "gs login approve needs a recent sign-in",
			"handle", user.Handle, "handshake", id, "code", "reauth_required")
		redirectTo(w, r, reauthURL(cliLoginPath+"?h="+url.QueryEscape(id)))
		return
	}
	ip := requestIP(r)
	fields := []any{
		"handle", user.Handle, "device_name", p.DeviceName,
		"ip", ip, "start_ip", p.StartIP, "handshake", id,
	}
	auditArgs := map[string]any{
		"device_name": p.DeviceName, "ip": ip, "start_ip": p.StartIP, "handshake": id,
	}
	if !approve {
		if err := s.opts.CLILogins.Deny(r.Context(), id); err != nil {
			if decidedOrGone(err) {
				s.renderCLILogin(w, r, views.CLILoginData{State: views.CLILoginGone})
				return
			}
			s.serverError(w, r, "gs login deny failed", err, "handshake", id)
			return
		}
		log.InfoContext(r.Context(), "gs login denied", fields...)
		s.auditCLILogin(r.Context(), user, "cli_login.deny", "cli_handshake", id, auditArgs)
		s.renderCLILogin(w, r, views.CLILoginData{State: views.CLILoginDenied, Handle: user.Handle})
		return
	}
	code := r.PostFormValue("code")
	if !p.CodeOptional && strings.TrimSpace(code) == "" {
		// Nothing typed counts against no one.
		s.renderCLILogin(w, r, cliLoginConfirmData(r, user, sess, id, p, "Enter the code from your terminal."))
		return
	}
	deviceULID, err := s.opts.CLILogins.Approve(r.Context(), id, code, user)
	if err != nil {
		switch {
		case errors.Is(err, clihandshake.ErrWrongCode):
			log.InfoContext(r.Context(), "gs login wrong code", fields...)
			s.renderCLILogin(w, r, cliLoginConfirmData(r, user, sess, id, p, "That code does not match."))
			return
		case errors.Is(err, clihandshake.ErrLocked):
			log.WarnContext(r.Context(), "gs login locked after too many wrong codes", fields...)
			s.renderCLILogin(w, r, views.CLILoginData{State: views.CLILoginLocked})
			return
		}
		if decidedOrGone(err) {
			s.renderCLILogin(w, r, views.CLILoginData{State: views.CLILoginGone})
			return
		}
		s.serverError(w, r, "gs login approve failed", err, "handshake", id)
		return
	}
	log.InfoContext(r.Context(), "gs login approved", append(fields, "device", deviceULID)...)
	s.auditCLILogin(r.Context(), user, "cli_login.approve", "device", deviceULID, auditArgs)
	s.renderCLILogin(w, r, views.CLILoginData{State: views.CLILoginApproved, Handle: user.Handle})
}

// redirectTo sends the browser to target: an htmx request by HX-Redirect,
// which makes it a full page load, anything else by a 303.
func redirectTo(w http.ResponseWriter, r *http.Request, target string) {
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// decidedOrGone reports a handshake that expired or was already approved
// or denied: the page says the link is spent rather than erroring.
func decidedOrGone(err error) bool {
	return errors.Is(err, clihandshake.ErrNotFound) || errors.Is(err, clihandshake.ErrNotPending)
}

// auditCLILogin records the decision in the audit log. Nil-safe.
func (s *Server) auditCLILogin(ctx context.Context, user *users.User, action, targetType, targetID string, args map[string]any) {
	if s.opts.Audit == nil {
		return
	}
	s.opts.Audit(ctx, user.ULID, action, targetType, targetID, args)
}

func (s *Server) renderCLILogin(w http.ResponseWriter, r *http.Request, d views.CLILoginData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = views.CLILoginPage(d).Render(r.Context(), w)
}

// noFraming keeps the page out of frames, so a page elsewhere cannot
// overlay it and steer a click onto Approve. The app's CSP already says
// frame-ancestors 'none'; X-Frame-Options covers browsers that predate it.
func noFraming(w http.ResponseWriter) {
	w.Header().Set("X-Frame-Options", "DENY")
}
