package views_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/ui/views"
)

// TestLoginHref: a Sign in link returns to the page it was clicked on,
// minus the page's utm_* tags, and keeps a site visit's attribution. The
// homepage and the login page get no next, so sign-in from there lands in
// the console.
func TestLoginHref(t *testing.T) {
	cases := []struct {
		name, requestURI, landing, want string
	}{
		{"unstamped", "", "", "/login"},
		{"homepage", "/", "", "/login"},
		{"tagged homepage", "/?utm_source=x", "utm_source=x", "/login?utm_source=x"},
		{"marketing homepage", "/marketing", "", "/login"},
		{"login page", "/login?err=cancelled", "", "/login"},
		{"repo page", "/acme/web", "", "/login?next=%2Facme%2Fweb"},
		{"keeps the query", "/acme/web/tree/main?ref=dev", "", "/login?next=%2Facme%2Fweb%2Ftree%2Fmain%3Fref%3Ddev"},
		{"drops utm tags", "/blog/post?utm_source=x&page=2", "utm_source=x", "/login?next=%2Fblog%2Fpost%3Fpage%3D2&utm_source=x"},
		{"with referrer", "/docs/getting-started", "ref=news.ycombinator.com", "/login?next=%2Fdocs%2Fgetting-started&ref=news.ycombinator.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.requestURI != "" {
				ctx = views.WithLoginNext(ctx, tc.requestURI)
			}
			if tc.landing != "" {
				ctx = views.WithSiteLanding(ctx, tc.landing)
			}
			if got := views.LoginHref(ctx); got != tc.want {
				t.Errorf("LoginHref = %q, want %q", got, tc.want)
			}
		})
	}
}
