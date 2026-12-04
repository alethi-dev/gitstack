package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The signup's last step (/signup/confirm). After GitHub or the OIDC
// provider vouches for a new person, the callback keeps the signup pending
// in memory under a random key the browser holds in the gs_signup cookie,
// and sends them here to pick a handle. The account is created only when
// they confirm one.

// signupCookieName holds the pending signup's key.
const signupCookieName = "gs_signup"

// signupCookiePath limits the cookie to the signup routes: the confirm page
// and the handle check, which answers a visitor in a pending signup.
const signupCookiePath = "/signup"

// signupHandleParam is the handle typed on /signup, carried through
// /auth/github/start; "" when absent or too long to be one.
func signupHandleParam(r *http.Request) string {
	h := signup.NormalizeHandle(r.URL.Query().Get("handle"))
	if len(h) > 39 {
		return ""
	}
	return h
}

// startPendingSignup keeps p pending and sends the browser to pick a handle.
func (s *Server) startPendingSignup(w http.ResponseWriter, r *http.Request, p signup.Pending) {
	key, err := randomState()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "mint signup key")
		return
	}
	p.ExpiresAt = time.Now().Add(signup.PendingTTL)
	p.ClientKey = clientip.RateKey(r)
	if err := s.signups.Put(r.Context(), key, p); err != nil {
		if !errors.Is(err, signup.ErrStoreFull) {
			signupUnavailable(w, r, err)
			return
		}
		// At the cap (MaxPending). Entries expire, so this self-heals.
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, "oauth_overloaded",
			"too many sign-ins in progress; retry shortly")
		return
	}
	s.setSignupCookie(w, r, key, int(signup.PendingTTL.Seconds()))
	if p.Refused != "" {
		// No account can be made: the login page's refusal (its waitlist,
		// for some), which also offers the link.
		http.Redirect(w, r, loginRefusalWithLinkURL(p.Refused, p.Next), http.StatusFound)
		return
	}
	http.Redirect(w, r, "/signup/confirm", http.StatusFound)
}

// setSignupCookie sets (maxAge > 0) or expires (maxAge < 0) the cookie.
func (s *Server) setSignupCookie(w http.ResponseWriter, r *http.Request, key string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     signupCookieName,
		Value:    key,
		Path:     signupCookiePath,
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
	})
}

// signupKey is the pending signup key the browser holds, "" when none.
func signupKey(r *http.Request) string {
	c, err := r.Cookie(signupCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// pendingSignup is the browser's live pending signup. An error means the
// store could not say (signupUnavailable answers it).
func (s *Server) pendingSignup(r *http.Request) (signup.Pending, bool, error) {
	return s.signups.Get(r.Context(), signupKey(r))
}

// signupUnavailable answers a signup step whose pending store did not
// answer: a retryable 503, since the signup may still be pending.
func signupUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	log.ErrorContext(r.Context(), "pending signup store", "err", err)
	w.Header().Set("Retry-After", "5")
	writeErr(w, http.StatusServiceUnavailable, "signup_unavailable", "could not read the signup; retry shortly")
}

// StartSignupSweep drops expired pending signups every minute until ctx is
// done. Called by the serve graft node.
func (s *Server) StartSignupSweep(ctx context.Context, r jobs.Runner) {
	s.signups.StartSweep(ctx, r, time.Minute)
}

// handleSignupConfirmPage serves GET /signup/confirm: the handle picker,
// prefilled with the handle typed on /signup or else the one the GitHub
// login suggests, whichever is free first.
func (s *Server) handleSignupConfirmPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// Back at the choice (the link page's "Create a new account"): a link
	// chosen before is undone, so /signup/link needs the choice again. A
	// signup that may not make an account has no choice to go back to.
	// One step reads the signup too, so the page costs one store read.
	var p signup.Pending
	ok, err := s.signups.Update(r.Context(), signupKey(r), func(q *signup.Pending) {
		if q.Refused == "" {
			q.LinkChosen = false
		}
		p = *q
	})
	if err != nil {
		signupUnavailable(w, r, err)
		return
	}
	if !ok {
		s.renderSignupConfirm(w, r, http.StatusGone, views.SignupConfirmData{Expired: true})
		return
	}
	if p.Refused != "" {
		http.Redirect(w, r, signupLinkPath, http.StatusSeeOther)
		return
	}
	d := s.signupConfirmData(r, p)
	// The provider's username, else (Google sends none) the email's local
	// part.
	suggested, fromEmail := signup.SuggestHandle(p.GitHub.Login), false
	if a := p.OIDC; a != nil {
		suggested = signup.SuggestHandle(a.PreferredUsername)
		if suggested == "" {
			suggested, fromEmail = signup.SuggestHandleFromEmail(a.Email), true
		}
	}
	for _, h := range []string{p.Handle, suggested} {
		if h == "" {
			continue
		}
		st, err := signup.CheckHandle(r.Context(), h, s.handleHeld)
		if err == nil && st == signup.HandleFree {
			d.Handle, d.HandleState = h, string(st)
			break
		}
	}
	if d.Handle == "" && suggested != "" && !fromEmail {
		// The provider username's handle is not free: say why the field
		// is empty. A guess from the email the person never saw goes
		// unmentioned.
		if st, err := signup.CheckHandle(r.Context(), suggested, s.handleHeld); err == nil {
			d.Notice = handleNotice(suggested, st)
		}
	}
	s.renderSignupConfirm(w, r, http.StatusOK, d)
}

// handleSignupConfirm serves POST /signup/confirm: create the account with
// the picked handle and sign it in. A refused handle re-renders the picker
// with the signup still pending; an admission refusal ends the signup on the
// login page with its code.
func (s *Server) handleSignupConfirm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	key := signupKey(r)
	_ = r.ParseForm()
	if r.PostForm.Get("action") == signupActionLink {
		s.chooseSignupLink(w, r, key)
		return
	}
	// Take, not Get: one request finishes a given signup. A refusal that
	// lets the person try again puts it back.
	p, ok, err := s.signups.Take(r.Context(), key)
	if err != nil {
		signupUnavailable(w, r, err)
		return
	}
	if !ok {
		s.renderSignupConfirm(w, r, http.StatusGone, views.SignupConfirmData{Expired: true})
		return
	}
	if p.Refused != "" {
		// Admission refused this account; it can only be linked.
		_ = s.signups.Put(r.Context(), key, p)
		http.Redirect(w, r, signupLinkPath, http.StatusSeeOther)
		return
	}
	retry := func(d views.SignupConfirmData) {
		if err := s.signups.Put(r.Context(), key, p); err != nil {
			log.WarnContext(r.Context(), "signup confirm: keep pending", "err", err)
		}
		s.renderSignupConfirm(w, r, http.StatusUnprocessableEntity, d)
	}
	h := signup.NormalizeHandle(r.PostForm.Get("handle"))
	d := s.signupConfirmData(r, p)
	d.Handle = h
	st, err := signup.CheckHandle(r.Context(), h, s.handleHeld)
	if err != nil {
		_ = s.signups.Put(r.Context(), key, p) // best effort: the 503 asks for a retry
		s.signupRefused(w, r, fmt.Errorf("%w: %v", githuboauth.ErrUsersUnavailable, err), p.Next)
		return
	}
	if st != signup.HandleFree {
		d.HandleState = string(st)
		retry(d)
		return
	}

	var res githuboauth.SignupResult
	if p.OIDC != nil {
		res, err = s.completeOIDCSignup(r.Context(), p, h)
	} else {
		res, err = githuboauth.CompleteSignup(r.Context(), githuboauth.SignupInput{
			Pending:   p,
			Handle:    h,
			Users:     s.users,
			Admission: s.signupAdmission(r.Context()),
		})
	}
	switch {
	case errors.Is(err, signup.ErrHandleTaken):
		d.HandleState = string(signup.HandleTaken)
		retry(d)
		return
	case errors.Is(err, signup.ErrHandleReserved):
		d.HandleState = string(signup.HandleReserved)
		retry(d)
		return
	case errors.Is(err, signup.ErrHandleInvalid):
		d.HandleState = string(signup.HandleInvalid)
		retry(d)
		return
	case errors.Is(err, signup.ErrSignupThrottled):
		log.WarnContext(r.Context(), "signup throttled: account-creation velocity cap reached",
			"ip", clientIP(r))
		d.HandleState = string(signup.HandleFree)
		d.Throttled = true
		retry(d)
		return
	case errors.Is(err, githuboauth.ErrUsersUnavailable):
		_ = s.signups.Put(r.Context(), key, p) // best effort: the 503 asks for a retry
		s.signupRefused(w, r, err, p.Next)
		return
	case err != nil:
		s.setSignupCookie(w, r, "", -1)
		s.signupRefused(w, r, err, p.Next)
		return
	}
	s.setSignupCookie(w, r, "", -1)
	if p.OIDC != nil {
		s.recordOIDCUse(r.Context(), res.User.ULID, oidc.Identity{
			Issuer: p.OIDC.Issuer, Subject: p.OIDC.Subject, Email: p.OIDC.Email, EmailVerified: p.OIDC.EmailVerified,
		})
		s.finishSignInBy(w, r, signInOIDC, res.User, res.NewUser, p.Next, p.UTM, p.LandingReferrer)
		return
	}
	s.finishSignIn(w, r, res.User, res.NewUser, p.Next, p.UTM, p.LandingReferrer)
}

// signupConfirmData is the picker's view of p: who the provider vouched
// for, who invited them, and the host the handle is a path on.
func (s *Server) signupConfirmData(r *http.Request, p signup.Pending) views.SignupConfirmData {
	ctx := r.Context()
	d := views.SignupConfirmData{GitHubLogin: p.GitHub.Login, AvatarURL: p.GitHub.AvatarURL, PublicHost: s.publicHost(r), CanLink: s.signupCanLink(p)}
	if a := p.OIDC; a != nil {
		d.GitHubLogin, d.AvatarURL = "", ""
		d.OIDCProvider = s.OIDCLabel()
		d.OIDCAccount = oidcIdentity("", oidc.Identity{PreferredUsername: a.PreferredUsername, Email: a.Email, Name: a.Name}).Name
	}
	if p.InviteToken != "" && s.invites != nil {
		if inv, err := s.invites.Peek(ctx, p.InviteToken); err == nil {
			if u, ok := s.users.ByULID(ctx, inv.InviterULID); ok {
				d.InviterHandle = u.Handle
			}
		}
	}
	return d
}

// handleNotice says why the GitHub login's handle was not prefilled.
func handleNotice(h string, st signup.HandleState) string {
	switch st {
	case signup.HandleTaken:
		return h + " is taken. Pick another handle."
	case signup.HandleReserved:
		return h + " is reserved. Pick another handle."
	}
	return ""
}

func (s *Server) renderSignupConfirm(w http.ResponseWriter, r *http.Request, status int, d views.SignupConfirmData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = views.SignupConfirmPage(d).Render(r.Context(), w)
}
