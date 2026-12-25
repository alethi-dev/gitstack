package server_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// TestNavSearch_SignedOutOnTheDemo: the homepage's live demo types into the
// bar's search on the demo repo, so a signed-out visitor may search the
// demo's repos, and only those: the results cover the demo repo alone (no
// Everywhere, no repos group), a repo outside the demo namespace still
// answers 401, and the bar shows the
// search on the demo's code browser with the scope fixed to this repo.
func TestNavSearch_SignedOutOnTheDemo(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	mustSeedDemo(t, opts.RepoRoot, opts.Users.(*users.PostgresStore), opts.Repos.(*registry.PostgresStore))

	status, body := navGet(t, searchURL(hs.URL, url.Values{"q": {"checkpass"}, "repo": {"demo/acme-pay"}, "rev": {"add-auth"}, "scope": {"all"}}), "")
	if status != http.StatusOK {
		t.Fatalf("signed-out demo search = %d; want 200\n%s", status, body)
	}
	for _, want := range []string{"auth/hash.go:16", "/demo/acme-pay/blob/add-auth/auth/hash.go#L16"} {
		if !strings.Contains(body, want) {
			t.Errorf("demo search missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Repositories") {
		t.Errorf("signed-out demo search lists repos:\n%s", body)
	}
	for _, q := range []url.Values{
		{"q": {"x"}},
		{"q": {"x"}, "repo": {"alice/other"}},
	} {
		if status, _ := navGet(t, searchURL(hs.URL, q), ""); status != http.StatusUnauthorized {
			t.Errorf("signed-out search %v = %d; want 401", q, status)
		}
	}
	codeURL := hs.URL + "/-/nav/code?" + url.Values{"q": {"checkpass"}, "repo": {"demo/acme-pay"}, "rev": {"add-auth"}}.Encode()
	if status, _ := navGet(t, codeURL, ""); status != http.StatusOK {
		t.Errorf("signed-out demo code view = %d; want 200", status)
	}

	_, page := getBody(t, http.DefaultClient, hs.URL+"/demo/acme-pay/blob/add-auth/auth/hash.go")
	doc := htmltest.Parse(t, page)
	doc.Assert(`[data-global-search] input[name="scope"][value="repo"]`)
	doc.AssertNone(`[data-search-scope]`)
}

// TestNavSearch_SignedOutIsRateLimited: one signed-out visitor gets a
// burst of searches and then 429s; a signed-in viewer's searches are not
// counted against anything.
func TestNavSearch_SignedOutIsRateLimited(t *testing.T) {
	t.Parallel()
	base, sid, _ := searchFixture(t)
	demo := searchURL(base, url.Values{"q": {"x"}, "repo": {"demo/acme-pay"}})
	limited := false
	for range 40 {
		if status, _ := navGet(t, demo, ""); status == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("40 signed-out searches in a row were never rate limited")
	}
	for range 40 {
		if status, _ := navGet(t, searchURL(base, url.Values{"q": {"sse"}, "repo": {"alice/app"}}), sid); status != http.StatusOK {
			t.Fatalf("signed-in search = %d; want 200 (no signed-out budget)", status)
		}
	}
}
