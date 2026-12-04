package server_test

import (
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

const wantCSP = "frame-ancestors 'self'"

// noRedirectClient is an HTTP client that does not follow redirects. We use
// this so that we can inspect the CSP header on a 302 response directly,
// without following to the /login redirect (which would not carry the header).
var noRedirectClient = &http.Client{
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// TestFrameAncestorsSelfOnBranchView verifies that GET /{ns}/{name}/branches/{branch}
// includes the frame-ancestors CSP header. The middleware sets it before the handler
// runs, so even a 302 (auth redirect to /login — no repo in test db) carries the header.
func TestFrameAncestorsSelfOnBranchView(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)

	resp, err := noRedirectClient.Get(hs.URL + "/acme/demo/branches/main")
	if err != nil {
		t.Fatalf("GET branch view: %v", err)
	}
	defer resp.Body.Close()

	assertCSP(t, "GET branch view", resp)
}

// TestFrameAncestorsSelfOnReviewView verifies that GET /{ns}/{name}/reviews/{id}/{patchset}
// includes the frame-ancestors CSP header. As with the branch view, the middleware sets
// the header before the handler, so even a 302 (auth redirect) carries it.
func TestFrameAncestorsSelfOnReviewView(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)

	resp, err := noRedirectClient.Get(hs.URL + "/acme/demo/reviews/nonexistent/1")
	if err != nil {
		t.Fatalf("GET review view: %v", err)
	}
	defer resp.Body.Close()

	assertCSP(t, "GET review view", resp)
}

// TestFrameAncestorsSelfNotOnLogin verifies that an unrelated page route
// (/login) does NOT receive the frame-ancestors CSP header — the header is
// scoped to the framed-page routes, not applied globally.
func TestFrameAncestorsSelfNotOnLogin(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)

	resp, err := noRedirectClient.Get(hs.URL + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	defer resp.Body.Close()

	got := resp.Header.Get("Content-Security-Policy")
	if got != "" {
		t.Fatalf("GET /login: unexpected Content-Security-Policy = %q; want absent", got)
	}
}

// assertCSP checks that resp carries Content-Security-Policy: frame-ancestors 'self'.
func assertCSP(t *testing.T, label string, resp *http.Response) {
	t.Helper()
	got := resp.Header.Get("Content-Security-Policy")
	if got == "" {
		t.Fatalf("%s: Content-Security-Policy header missing", label)
	}
	if got != wantCSP {
		t.Fatalf("%s: Content-Security-Policy = %q; want %q", label, got, wantCSP)
	}
}
