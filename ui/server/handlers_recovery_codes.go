package server

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Recovery codes' pages (docs/design/2026-11-01-sign-in.md, "Stack 17 as
// built").
//
//   - /login/recovery-code takes a handle and a code; its form POSTs to
//     /auth/recovery-code (internal/server/httpapi, recovery_codes.go),
//     which opens the recovery session a recovery link opens.
//   - /settings/recovery-codes shows a new set once, or the current set's
//     status and Generate. A new set is held in memory for the browser's
//     session (recoverycodes.Store.Hold) and stored only when the person
//     ticks "I saved these codes" and continues, replacing the old set
//     then; a reload shows it again until then, and nothing shows it
//     after. A passkey signup generates the first set and comes here with
//     next; Settings generates one by Generate, which needs a recent
//     sign-in.
//
// Neither page loads analytics, and both ask not to be cached or named in
// a Referer.

const (
	recoveryCodePath  = "/login/recovery-code"
	recoveryCodesPath = "/settings/recovery-codes"
)

// recoveryCodeErrMessage is the code page's note for a refused code.
func recoveryCodeErrMessage(code string) string {
	switch code {
	case "rate_limited":
		return "Too many tries. Wait a few minutes, then try again."
	case "account_disabled":
		return "This account is disabled."
	case "unavailable":
		return "Couldn't check that code just now. Try again in a moment."
	default:
		// code_invalid: an unknown handle and a wrong code are one answer.
		return "That handle and code don't match an unused recovery code."
	}
}

// handleRecoveryCodePage serves GET /login/recovery-code[?err=&handle=].
// A signed-in browser has nothing to recover and goes on.
func (s *Server) handleRecoveryCodePage(w http.ResponseWriter, r *http.Request) {
	recoveryHeaders(w)
	if user, _, ok := s.currentUser(r); ok {
		http.Redirect(w, r, s.loginRedirectTarget(r, user, "/dashboard"), http.StatusFound)
		return
	}
	q := r.URL.Query()
	d := views.RecoveryCodeData{Handle: q.Get("handle")}
	if len(d.Handle) > 64 {
		d.Handle = ""
	}
	if code := q.Get("err"); code != "" {
		d.ErrCode, d.ErrMsg = code, recoveryCodeErrMessage(code)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = views.RecoveryCodePage(d).Render(r.Context(), w)
}

// sessionKey is the browser's session id, which a new set is held under.
func sessionKey(r *http.Request) string {
	c, err := r.Cookie(sessions.CookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// recoveryCodesBack is the codes page's own URL with next and a refusal
// carried.
func recoveryCodesBack(next, errCode string) string {
	q := url.Values{}
	if next != "" {
		q.Set("next", next)
	}
	if errCode != "" {
		q.Set("err", errCode)
	}
	if len(q) == 0 {
		return recoveryCodesPath
	}
	return recoveryCodesPath + "?" + q.Encode()
}

// recoveryCodesErrMessage is the codes page's note for a refusal.
func recoveryCodesErrMessage(code string) string {
	switch code {
	case "expired":
		return "Those codes expired before you saved them. Generate a new set."
	case "save_failed":
		return "Couldn't save your codes. Try again."
	case "unavailable":
		return "Couldn't read your new codes just now. Try again."
	}
	return ""
}

// heldFor is the set held for this browser, if it is user's. An error
// means the held sets could not be read.
func (s *Server) heldFor(r *http.Request, user *users.User) (recoverycodes.Held, bool, error) {
	h, ok, err := s.opts.RecoveryCodes.Held(r.Context(), sessionKey(r))
	if err != nil || !ok || h.UserULID != user.ULID {
		return recoverycodes.Held{}, false, err
	}
	return h, true, nil
}

// handleRecoveryCodesPage serves GET /settings/recovery-codes[?next=]: the
// set held for this browser, waiting for Continue, else the current set's
// status and Generate. Generate needs a recent sign-in, so a stale session
// goes to re-authenticate first and comes back here.
func (s *Server) handleRecoveryCodesPage(w http.ResponseWriter, r *http.Request) {
	recoveryHeaders(w)
	user, sess, ok := s.currentSession(r)
	if !ok {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(recoveryCodesPath), http.StatusFound)
		return
	}
	if s.opts.RecoveryCodes == nil {
		http.Redirect(w, r, "/settings#"+signInSection, http.StatusFound)
		return
	}
	q := r.URL.Query()
	next := q.Get("next")
	if next != "" {
		next = safeNext(next)
	}
	d := views.RecoveryCodesData{CSRF: sess.CSRFToken, Handle: user.Handle, Host: s.recoveryCodesHost(r), Next: next}
	d.ErrMsg = recoveryCodesErrMessage(q.Get("err"))
	held, ok, err := s.heldFor(r, user)
	if err != nil {
		// Generating again would replace a set the person may be
		// copying down, so the page says to retry instead.
		log.ErrorContext(r.Context(), "ui recovery codes held", "err", err)
		s.serverError(w, r, "read held recovery codes", err)
		return
	}
	if ok {
		d.Codes = held.Codes
		// The set it replaces works until Continue.
		if !held.Signup && s.recoveryCodesStatus(r.Context(), user, &d) {
			d.Replacing = d.HasSet
		}
	} else {
		if !sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
			http.Redirect(w, r, reauthURL(recoveryCodesPath), http.StatusFound)
			return
		}
		if !s.recoveryCodesStatus(r.Context(), user, &d) {
			d.ErrMsg = "Couldn't read your recovery codes. Try again."
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = views.RecoveryCodesPage(d).Render(r.Context(), w)
}

// recoveryCodesStatus fills d with user's set, false when it could not be
// read.
func (s *Server) recoveryCodesStatus(ctx context.Context, user *users.User, d *views.RecoveryCodesData) bool {
	st, err := s.opts.RecoveryCodes.Status(ctx, user.ULID)
	if err != nil {
		log.ErrorContext(ctx, "ui recovery codes status", "err", err)
		return false
	}
	d.HasSet, d.Left, d.Total = st.HasSet(), st.Left, st.Total
	if st.HasSet() {
		d.Made = settingsDate(st.CreatedAt, time.Now())
	}
	return true
}

// handleRecoveryCodesMake serves POST /settings/recovery-codes, Generate
// (htmx, the session's CSRF header): a new set is held for this browser
// and shown by the page. Nothing is stored yet, so the current set keeps
// working until Continue. A session that has not signed in recently goes
// to re-authenticate first.
func (s *Server) handleRecoveryCodesMake(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user, sess, ok := s.currentSession(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	if s.opts.RecoveryCodes == nil {
		redirectTo(w, r, "/settings#"+signInSection)
		return
	}
	if !sess.AuthedWithin(time.Now(), sessions.RecentAuth) {
		redirectTo(w, r, reauthURL(recoveryCodesPath))
		return
	}
	codes, err := recoverycodes.Generate()
	if err != nil {
		log.ErrorContext(r.Context(), "ui recovery codes generate", "err", err)
		s.serverError(w, r, "generate recovery codes", err)
		return
	}
	if err := s.opts.RecoveryCodes.Hold(r.Context(), sessionKey(r), recoverycodes.Held{UserULID: user.ULID, Codes: codes}); err != nil {
		log.ErrorContext(r.Context(), "ui recovery codes hold", "err", err)
		s.serverError(w, r, "hold recovery codes", err)
		return
	}
	redirectTo(w, r, recoveryCodesPath)
}

// handleRecoveryCodesDone serves POST /settings/recovery-codes/done, a new
// set's Continue (htmx, the session's CSRF header): with "I saved these
// codes" ticked, the held set becomes the account's, replacing the old
// one, and the browser goes on, to next after a signup, else to Settings.
// Until then nothing is stored, so a set nobody confirmed never counts.
func (s *Server) handleRecoveryCodesDone(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user, _, ok := s.currentSession(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	next := r.PostFormValue("next")
	if next != "" {
		next = safeNext(next)
	}
	if s.opts.RecoveryCodes == nil {
		redirectTo(w, r, "/settings#"+signInSection)
		return
	}
	if r.PostFormValue("saved") != "1" {
		redirectTo(w, r, recoveryCodesBack(next, ""))
		return
	}
	ctx := r.Context()
	key := sessionKey(r)
	// One step takes the set, so two Continues cannot both store it.
	held, ok, err := s.opts.RecoveryCodes.Take(ctx, key)
	if err != nil {
		log.ErrorContext(ctx, "ui recovery codes take", "err", err)
		redirectTo(w, r, recoveryCodesBack(next, "unavailable"))
		return
	}
	if !ok || held.UserULID != user.ULID {
		// Expired, or another Continue took it first.
		redirectTo(w, r, recoveryCodesBack(next, "expired"))
		return
	}
	before, err := s.opts.RecoveryCodes.Status(ctx, user.ULID)
	if err != nil {
		log.ErrorContext(ctx, "ui recovery codes status before saving", "err", err)
	}
	if err := s.opts.RecoveryCodes.Replace(ctx, user.ULID, held.Codes); err != nil {
		log.ErrorContext(ctx, "ui recovery codes save", "err", err)
		if herr := s.opts.RecoveryCodes.Hold(ctx, key, held); herr != nil {
			log.ErrorContext(ctx, "ui recovery codes hold again", "err", herr)
		}
		redirectTo(w, r, recoveryCodesBack(next, "save_failed"))
		return
	}
	if s.opts.Audit != nil {
		s.opts.Audit(ctx, user.ULID, "auth.recovery_codes_made", "user", user.ULID, map[string]any{
			"signup": held.Signup, "replaced": before.HasSet(), "replaced_left": before.Left,
		})
	}
	if !held.Signup {
		// A signup's first set is part of making the account: nothing to
		// warn about.
		s.opts.Notices.Security(ctx, user, email.Security{Kind: email.RecoveryCodesMade})
	}
	if next != "" {
		redirectTo(w, r, "/login/continue?next="+url.QueryEscape(next))
		return
	}
	redirectTo(w, r, "/settings#"+signInSection)
}

// recoveryCodesHost names the server in a downloaded set: the public URL's
// host, else the request's.
func (s *Server) recoveryCodesHost(r *http.Request) string {
	if u, err := url.Parse(s.opts.PublicURL); err == nil && u.Host != "" {
		return u.Host
	}
	return r.Host
}

// recoveryCodesRow is the Settings row for user's set, and its warning:
// two or fewer left, or none for an account whose only way in is a
// passkey; a reminder for an account with no set and one method. ok false
// leaves the row off (no store, or a failed read).
func (s *Server) recoveryCodesRow(ctx context.Context, user *users.User, working []views.SettingsSignInRow, now time.Time) (views.SettingsRecoveryCodes, bool) {
	if s.opts.RecoveryCodes == nil {
		return views.SettingsRecoveryCodes{}, false
	}
	st, err := s.opts.RecoveryCodes.Status(ctx, user.ULID)
	if err != nil {
		log.ErrorContext(ctx, "ui settings recovery codes", "err", err)
		return views.SettingsRecoveryCodes{}, false
	}
	row := views.SettingsRecoveryCodes{HasSet: st.HasSet(), Left: st.Left, Total: st.Total}
	if st.HasSet() {
		row.Made = settingsDate(st.CreatedAt, now)
	}
	passkeyOnly := len(working) > 0
	for _, w := range working {
		if w.Method != users.MethodPasskey {
			passkeyOnly = false
		}
	}
	switch {
	case st.HasSet() && st.Left == 0:
		row.Note, row.Tone = "Every code is used. Generate a new set.", views.ToneAmber
	case st.HasSet() && st.Left <= 2:
		row.Note, row.Tone = "Running low. Generate a new set.", views.ToneAmber
	case !st.HasSet() && passkeyOnly:
		row.Note, row.Tone = "Without codes, losing your passkeys locks you out.", views.ToneAmber
	case !st.HasSet() && len(working) == 1:
		row.Note, row.Tone = "Codes get you back in if you lose your only sign-in method.", views.ToneGray
	}
	return row, true
}
