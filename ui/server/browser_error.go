package server

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/server/requestid"
	"github.com/alethi-dev/gitstack/ui/views"
)

// writeBrowserError is the page a browser's page load or native form post
// gets when the server's answer was a JSON error envelope (the HTTP
// server's browserErrors swaps it in): the 404 page, the 500 page for a
// 5xx, else the request error page in words keyed by status and the
// envelope's code. The envelope's message is never shown.
func (s *Server) writeBrowserError(w http.ResponseWriter, r *http.Request, status int, code string) {
	if status == http.StatusNotFound {
		s.renderNotFound(w, r)
		return
	}
	viewer, csrf, signedIn := s.currentUser(r)
	ctx := views.WithSignedIn(r.Context(), signedIn)
	d := browserErrorCopy(status, code)
	if d.Status == 0 {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_ = views.ServerError(views.ServerErrorData{
			Ref: requestid.From(r.Context()), Build: buildinfo.Version, Status: status,
		}, csrf).Render(ctx, w)
		return
	}
	d.BackURL = browserErrorBackURL(r, viewer != nil)
	d.SignIn = status == http.StatusUnauthorized && !signedIn
	ctx = s.withAdminNav(ctx, viewer, r.URL.Path)
	// Sign in comes back to the page that asked for it; a refused post
	// cannot be replayed, so it comes back to the page it was sent from.
	next := r.URL.RequestURI()
	if r.Method != http.MethodGet {
		next = d.BackURL
	}
	ctx = views.WithLoginNext(ctx, next)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = views.RequestError(d, csrf).Render(ctx, w)
}

// browserErrorCopy is the request error page's words for status and code.
// A 5xx that is not one of the named codes comes back with Status 0: the
// 500 page answers it.
func browserErrorCopy(status int, code string) views.RequestErrorData {
	d := views.RequestErrorData{Status: status, Label: strings.ToLower(http.StatusText(status))}
	if d.Label == "" {
		d.Label = "error"
	}
	switch {
	case code == "csrf_invalid":
		d.Heading = "This form has expired"
		d.Message = "Go back, reload the page, and send it again."
	case code == "oauth_state_invalid" || code == "github_app_state_invalid" || code == "github_app_user_code_missing":
		d.Heading = "This sign-in link has expired"
		d.Message = "Go back and start again from the page you came from."
	case code == "github_oauth_disabled" || code == "github_app_disabled" || code == "github_app_user_auth_disabled":
		d.Heading = "GitHub is not set up on this server"
		d.Message = "This server does not have GitHub sign-in or the GitHub App configured."
	case status == http.StatusBadGateway && strings.HasPrefix(code, "github"):
		d.Heading = "GitHub did not answer"
		d.Message = "GitStack could not finish talking to GitHub. Try again in a moment."
	case status >= http.StatusInternalServerError:
		return views.RequestErrorData{}
	case status == http.StatusUnauthorized:
		d.Heading = "Sign in to continue"
		d.Message = "This page needs you to be signed in."
	case status == http.StatusForbidden:
		d.Heading = "You can't do that here"
		d.Message = "Your account does not have access to this. If you think it should, ask the owner."
	case status == http.StatusTooManyRequests:
		d.Heading = "Too many requests"
		d.Message = "Wait a minute, then try again."
	case status == http.StatusPaymentRequired:
		d.Heading = "This needs a different plan"
		d.Message = "Your plan does not include this. Settings shows your plan and its limits."
	default:
		d.Heading = "That request did not go through"
		d.Message = "Go back and try again. If it keeps happening, send us feedback."
	}
	return d
}

// browserErrorBackURL is the "Go back" target: the page on this site the
// request came from (its Referer), unless that is the failing page
// itself, else the viewer's console or the homepage.
func browserErrorBackURL(r *http.Request, signedIn bool) string {
	fallback := "/"
	if signedIn {
		fallback = "/dashboard"
	}
	ref, err := url.Parse(r.Header.Get("Referer"))
	if err != nil || ref.Host == "" || !strings.EqualFold(ref.Host, r.Host) {
		return fallback
	}
	path := ref.EscapedPath()
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.HasPrefix(path, "/\\") {
		return fallback
	}
	if r.Method == http.MethodGet && path == r.URL.EscapedPath() && ref.RawQuery == r.URL.RawQuery {
		return fallback
	}
	if ref.RawQuery != "" {
		path += "?" + ref.RawQuery
	}
	return path
}
