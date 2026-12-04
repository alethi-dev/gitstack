package views

import (
	"context"
	"net/url"
	"strings"
)

type signedInCtxKey struct{}

// WithSignedIn returns a ctx carrying whether the current request has an
// authenticated session. ui/server's page wrapper stamps this on every
// full-page render so templates can gate signed-in-only chrome (e.g. the
// feedback launcher) without threading the flag through every page.
//
// This is deliberately independent of the CSRF token: several views render
// ConsoleLayout with an empty token, so csrf != "" is not a reliable
// "is signed in" signal.
func WithSignedIn(ctx context.Context, signedIn bool) context.Context {
	return context.WithValue(ctx, signedInCtxKey{}, signedIn)
}

// SignedIn reports whether WithSignedIn marked this request authenticated.
// Defaults to false when unset (e.g. a direct template render in a test).
func SignedIn(ctx context.Context) bool {
	v, _ := ctx.Value(signedInCtxKey{}).(bool)
	return v
}

type loginNextCtxKey struct{}

// WithLoginNext returns a ctx carrying the request URI (path and query) a
// Sign in link should bring the visitor back to. The page wrappers stamp it
// so every Sign in button returns to the page it was clicked on rather than
// the dashboard.
func WithLoginNext(ctx context.Context, requestURI string) context.Context {
	return context.WithValue(ctx, loginNextCtxKey{}, requestURI)
}

// LoginHref is the target of a Sign in link: /login with next=<this page>
// so the visitor comes back to it, plus a site page's landing attribution
// (see siteSignupHref). The homepage and the login page itself get no next:
// the login handler's default, the viewer's console, is the right place
// from there. The handler still runs next through safeNext.
func LoginHref(ctx context.Context) string {
	q, _ := url.ParseQuery(siteLandingFrom(ctx))
	if next := loginNext(ctx); next != "" {
		q.Set("next", next)
	}
	if len(q) == 0 {
		return "/login"
	}
	return "/login?" + q.Encode()
}

// loginNext is the stamped request URI a sign-in should return to, minus
// its utm_* tags (the landing attribution already carries them), or "" when
// it should not return there.
func loginNext(ctx context.Context) string {
	requestURI, _ := ctx.Value(loginNextCtxKey{}).(string)
	u, err := url.Parse(requestURI)
	if err != nil {
		return ""
	}
	switch {
	case u.Path == "", u.Path == "/", u.Path == "/marketing", u.Path == "/login":
		return ""
	case strings.HasPrefix(u.Path, "/login/"):
		return ""
	}
	q := u.Query()
	for k := range q {
		if strings.HasPrefix(k, "utm_") {
			q.Del(k)
		}
	}
	u.RawQuery = q.Encode()
	return u.RequestURI()
}
