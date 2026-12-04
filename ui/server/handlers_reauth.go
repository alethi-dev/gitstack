package server

import (
	"context"
	"net/http"
	"net/url"

	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The re-authentication page. An action that needs a recent sign-in
// (sessions.RecentAuth: approving a gs login today; adding or removing a
// sign-in method and changing the commit email later) sends the browser
// here with ?next=<the page to return to>. It lists the account's own
// methods; each POSTs to /auth/reauth (internal/server/httpapi, reauth.go),
// which proves the person is the session's user and comes back to next
// with a fresh session, or here with ?err=<code>.

// reauthPath is the page; httpapi's reauth.go sends refusals back to it.
const reauthPath = "/login/reauth"

// ReauthMethods is the sign-in methods u can re-authenticate with on this
// server (httpapi.Server.ReauthMethods).
type ReauthMethods func(ctx context.Context, u *users.User) ([]methods.Method, error)

// reauthURL is the page returning to next.
func reauthURL(next string) string {
	return reauthPath + "?next=" + url.QueryEscape(safeNext(next))
}

// handleReauthPage serves GET /login/reauth?next=<path>[&err=<code>].
func (s *Server) handleReauthPage(w http.ResponseWriter, r *http.Request) {
	noFraming(w)
	w.Header().Set("Cache-Control", "no-store")
	next := safeNext(r.URL.Query().Get("next"))
	user, csrf, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(next), http.StatusFound)
		return
	}
	d := views.ReauthData{Handle: user.Handle, CSRF: csrf, Next: next}
	if code := r.URL.Query().Get("err"); code != "" {
		sso := ""
		if m, ok := s.signInMethods().Get(methods.OIDC); ok {
			sso = m.Label()
		}
		d.ErrCode, d.ErrMsg = code, oidcErrMessage(code, sso)
		if d.ErrMsg == "" {
			d.ErrMsg = reauthErrMessage(code)
		}
	}
	if s.opts.ReauthMethods != nil {
		ms, err := s.opts.ReauthMethods(r.Context(), user)
		if err != nil {
			s.serverError(w, r, "list sign-in methods", err)
			return
		}
		for _, m := range ms {
			if kind, ok := reauthKinds[m.Name()]; ok {
				// The first method listed is the page's primary button.
				d.Methods = append(d.Methods, views.ReauthMethod{Kind: kind, Name: m.Name(), Label: m.Label()})
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = views.ReauthPage(d).Render(r.Context(), w)
}

// reauthKinds is the form each method gets on the page; a method with
// none is not offered here yet.
var reauthKinds = map[string]views.ReauthKind{
	methods.Passkey: views.ReauthPasskey,
	methods.GitHub:  views.ReauthGitHub,
	methods.OIDC:    views.ReauthOIDC,
	methods.Dev:     views.ReauthDev,
}

// reauthErrMessage is the banner for a refused re-authentication.
func reauthErrMessage(code string) string {
	switch code {
	case "reauth_wrong_account":
		return "That sign-in was for another account."
	case "cancelled":
		return "Sign-in was cancelled."
	case "csrf_invalid":
		// A form from before the session rotated, often in another tab.
		return "This page was out of date. Try again."
	case "invalid_request":
		return "That sign-in method is not available for this account."
	case methods.CodePasskeyFailed:
		return "Passkey sign-in failed. Try again."
	case methods.CodePasskeyLocked:
		return "That passkey is locked because it may have been copied. Use another method, then remove it in Settings."
	default:
		return "Sign-in failed."
	}
}
