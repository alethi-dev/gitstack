package server_test

import (
	"io"
	"net/http"
	"net/url"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// TestSiteSignInLinksCarryLandingAttribution: every Sign up and Sign in
// link on a site page carries the landing visit's attribution to /signup
// or /login,
// since the site keeps no cookies: the utm_* tags when the visit has them,
// else ref=<the referring site's host>. An untagged direct visit or an
// internal navigation leaves them bare. Sign in links (not the Sign up
// CTAs) also carry next=<this page>, except on the homepage.
func TestSiteSignInLinksCarryLandingAttribution(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	get := func(path, referer string) htmltest.Node {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+path, nil)
		if referer != "" {
			req.Header.Set("Referer", referer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return htmltest.Parse(t, string(body))
	}
	cases := []struct {
		name, path, referer, want, wantNext string
	}{
		{"untagged from LinkedIn", "/", "https://www.linkedin.com/", "?ref=www.linkedin.com", ""},
		{"tagged", "/?utm_source=linkedin&utm_medium=social", "https://www.linkedin.com/", "?utm_medium=social&utm_source=linkedin", ""},
		{"docs page from another site", "/docs/getting-started", "https://News.YCombinator.com/item?id=1", "?ref=news.ycombinator.com", "/docs/getting-started"},
		{"direct", "/", "", "", ""},
		{"internal navigation", "/changelog", hs.URL + "/", "", "/changelog"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := get(tc.path, tc.referer)
			links := doc.All(`a[href^="/login"], a[href^="/signup"]`)
			if len(links) == 0 {
				t.Fatal("no sign-in links")
			}
			// Sign in links also carry next (the page to return to); Sign up
			// CTAs do not. The attribution is the same on every link.
			for _, a := range links {
				u, err := url.Parse(a.Attr("href"))
				if err != nil {
					t.Fatal(err)
				}
				q := u.Query()
				q.Del("next")
				got := ""
				if len(q) > 0 {
					got = "?" + q.Encode()
				}
				if got != tc.want {
					t.Errorf("link %q href = %q, want %s%q plus next", a.Text(), a.Attr("href"), u.Path, tc.want)
				}
			}
			for _, a := range doc.All(`[data-site-session], footer a[href^="/login"]`) {
				u, _ := url.Parse(a.Attr("href"))
				if got := u.Query().Get("next"); got != tc.wantNext {
					t.Errorf("Sign in %q next = %q, want %q", a.Attr("href"), got, tc.wantNext)
				}
			}
		})
	}
	// The homepage's every sign-up CTA, not just the bar's Sign in.
	doc := get("/", "https://www.linkedin.com/")
	doc.Assert(
		`[data-site-session][href="/login?ref=www.linkedin.com"]`,
		`a[data-ph-capture-attribute-cta="signup_hero"][href="/signup?ref=www.linkedin.com"]`,
		`a[data-ph-capture-attribute-cta="signup_cta"][href="/signup?ref=www.linkedin.com"]`,
		`a[data-ph-capture-attribute-cta="signup_pricing"][href="/signup?ref=www.linkedin.com"]`,
		`footer a[href="/login?ref=www.linkedin.com"]`,
	)
}
