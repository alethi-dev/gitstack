package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// Recovery codes (docs/design/2026-11-01-sign-in.md, "Stack 17 as built").
// The page /login/recovery-code (ui/server) asks for a handle and one of
// the account's codes and POSTs here. A good code is spent and signs in to
// the same restricted recovery session a recovery link opens
// (recovery.go), which reaches only the recovery page until the person
// adds a sign-in method; completing it is completeRecovery, the link's
// own. A code is not a sign-in method, so a session it opens never becomes
// an ordinary one without a method added.
//
// Attempts are limited per client IP and per handle, and every refusal
// that gets past the limits is audited. An unknown handle and a wrong code
// get one answer, code_invalid, so the page cannot be used to learn which
// handles exist or have codes.

const (
	// recoveryCodePagePath is the page that asks for a code, where
	// refusals land.
	recoveryCodePagePath = "/login/recovery-code"
	// codeRecoveryCodeInvalid is every refusal that names no account: an
	// unknown handle, a wrong or spent code, or a malformed one.
	codeRecoveryCodeInvalid = "code_invalid"
	// signInRecoveryCode is the sign_in_method of a code's session.
	signInRecoveryCode = "recovery_code"
	// signupRecoveryCodesPath is the page that shows a passkey signup's
	// codes (ui/server).
	signupRecoveryCodesPath = "/settings/recovery-codes"
)

// The recovery code limits. The codes carry 80 random bits, so the limits
// are not what keeps a guesser out; they bound the noise and the audit
// rows one client can cause. Per IP: a burst of 10, then one a minute.
// Per handle from one IP: a burst of 5, then one every two minutes. The
// handle bucket is keyed by the client too, so no one can lock a handle
// out of recovery by spending its budget from somewhere else. With shared
// state (WithSharedState) both buckets are shared by every server, so a
// second server does not double the budget; a use then costs a read and a
// write of each bucket.
const (
	recoveryCodeIPBurst         = 10
	recoveryCodeIPPerSecond     = 1.0 / 60
	recoveryCodeHandleBurst     = 5
	recoveryCodeHandlePerSecond = 1.0 / 120
)

// RecoveryCodes is the server's recovery code store, for the pages that
// make and show a set (ui/server); nil without an app database.
func (s *Server) RecoveryCodes() *recoverycodes.Store { return s.recoveryCodes }

// WithRecoveryCodes sets the store recovery codes are made and spent in.
// Without one every code is code_invalid and signup makes none.
func (s *Server) WithRecoveryCodes(rc *recoverycodes.Store) { s.recoveryCodes = rc }

// handleRecoveryCodeUse serves POST /auth/recovery-code, the recovery code
// page's form: handle and code. Anonymous (the person cannot sign in), so
// cross-origin protection stands in for a session's CSRF token.
func (s *Server) handleRecoveryCodeUse(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	ctx := r.Context()
	handle := signup.NormalizeHandle(r.PostFormValue("handle"))
	if len(handle) > 64 {
		handle = handle[:64]
	}
	// What the handle field held is logged, audited and carried back to
	// the page only when it could be a handle: someone who types a code
	// there must not find it in the logs.
	shown := recordableHandle(handle)
	ip := clientIP(r)
	key := clientip.RateKey(r)
	allowed, err := s.recoveryCodeIPLimiter.Allow(ctx, key)
	if err == nil && allowed {
		allowed, err = s.recoveryCodeHandleLimiter.Allow(ctx, handle+"\x00"+key)
	}
	if err != nil {
		// The limit guards guessing, so a limiter that cannot answer
		// refuses the attempt; the person tries again.
		log.WarnContext(ctx, "recovery code rate limiter unavailable", "err", err)
		recoveryCodeRefused(w, r, "unavailable", shown)
		return
	}
	if !allowed {
		log.InfoContext(ctx, "recovery code rate limited", "handle", shown, "ip", ip)
		recoveryCodeRefused(w, r, "rate_limited", shown)
		return
	}
	if s.recoveryCodes == nil {
		recoveryCodeRefused(w, r, codeRecoveryCodeInvalid, shown)
		return
	}
	code := r.PostFormValue("code")
	u, ok := s.users.ByHandle(ctx, handle)
	if !ok || handle == "" {
		s.recoveryCodeFailed(ctx, nil, shown, ip, "unknown_handle")
		recoveryCodeRefused(w, r, codeRecoveryCodeInvalid, shown)
		return
	}
	if u.Disabled {
		// Only someone holding one of its codes learns the account is
		// disabled; the code stays unspent for when it is enabled again.
		valid, err := s.recoveryCodes.Valid(ctx, u.ULID, code)
		if err != nil {
			writeInternalErr(r.Context(), w, "recovery_code", err)
			return
		}
		if !valid {
			s.recoveryCodeFailed(ctx, u, handle, ip, "wrong_code")
			recoveryCodeRefused(w, r, codeRecoveryCodeInvalid, handle)
			return
		}
		s.recoveryCodeFailed(ctx, u, handle, ip, "account_disabled")
		recoveryCodeRefused(w, r, "account_disabled", handle)
		return
	}
	left, err := s.recoveryCodes.Use(ctx, u.ULID, code)
	if errors.Is(err, recoverycodes.ErrInvalid) {
		s.recoveryCodeFailed(ctx, u, handle, ip, "wrong_code")
		recoveryCodeRefused(w, r, codeRecoveryCodeInvalid, handle)
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "recovery_code", err)
		return
	}
	_, err = s.mintSession(w, r, sessionMint{User: u, Method: signInRecoveryCode, Event: "login", Restricted: sessions.RestrictedRecovery})
	if errors.Is(err, errAccountDisabled) {
		// Disabled since the read above; the code is spent.
		recoveryCodeRefused(w, r, "account_disabled", handle)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "mint session")
		return
	}
	// The box starts ticked, as after a link.
	clearRecoveryDevicesCookie(w, r)
	log.InfoContext(ctx, "recovery code used", "handle", u.Handle, "left", left, "ip", ip)
	s.auditAuth(ctx, u.ULID, "auth.recovery_code_used", map[string]any{"left": left})
	s.notices.Security(ctx, u, email.Security{Kind: email.RecoveryCodeUsed, Left: left})
	http.Redirect(w, r, recoverPath, http.StatusSeeOther)
}

// notAHandle stands in for what the handle field held when it could not
// be a handle, in logs and audit rows.
const notAHandle = "(not a handle)"

// recordableHandle is the typed handle when it could be one: valid, not
// reserved, and not shaped like a recovery code. Anything else is
// notAHandle, so a code typed in the wrong field is never recorded.
func recordableHandle(h string) string {
	if h == "" {
		return ""
	}
	if signup.ValidateHandle(h) != signup.HandleFree {
		return notAHandle
	}
	if _, isCode := recoverycodes.Normalize(h); isCode {
		return notAHandle
	}
	return h
}

// recoveryCodeRefused sends the browser back to the code page with the
// refusal and the handle it typed, when that is recordableHandle's.
func recoveryCodeRefused(w http.ResponseWriter, r *http.Request, code, handle string) {
	q := url.Values{"err": {code}}
	if handle != "" && handle != notAHandle {
		q.Set("handle", handle)
	}
	http.Redirect(w, r, recoveryCodePagePath+"?"+q.Encode(), http.StatusSeeOther)
}

// recoveryCodeFailed audits a refused code as auth.recovery_code_failed,
// against the account when the handle names one. No one is signed in, so
// the row has no actor.
func (s *Server) recoveryCodeFailed(ctx context.Context, u *users.User, handle, ip, reason string) {
	log.InfoContext(ctx, "recovery code refused", "handle", handle, "reason", reason, "ip", ip)
	target := ""
	if u != nil {
		target = u.ULID
	}
	if err := s.auditWriter().Write(ctx, adminstate.AuditRecord{
		Action: "auth.recovery_code_failed", TargetType: "user", TargetID: target,
		Args: map[string]any{"handle": handle, "reason": reason, "ip": ip},
	}); err != nil {
		log.ErrorContext(ctx, "auth audit write failed", "action", "auth.recovery_code_failed", "err", err)
	}
}
