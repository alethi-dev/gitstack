package httpapi

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
)

// TestSetGitHubTurnsSignInOnAndOff: a GitHub App the setup wizard stores
// reaches a running server through SetGitHub, which turns GitHub sign-in
// on, then off again, with no restart.
func TestSetGitHubTurnsSignInOnAndOff(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	start := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/github/start", nil))
		return w
	}
	if w := start(); w.Code == http.StatusFound {
		t.Fatalf("start without GitHub = %d; want no redirect", w.Code)
	}

	srv.SetGitHub(GitHubLive{
		OAuth:       githuboauth.Config{ClientID: "Iv1.stored", ClientSecret: "s", CallbackURL: "https://gs.dev/auth/github/callback"},
		OAuthClient: &fakeOAuthClient{}, WebhookSecret: "hook", AppMode: "github", AppSlug: "my-gitstack",
	})
	w := start()
	loc, _ := url.Parse(w.Header().Get("Location"))
	if w.Code != http.StatusFound || loc.Query().Get("client_id") != "Iv1.stored" {
		t.Fatalf("start after SetGitHub = %d %s; want the stored client's authorize redirect", w.Code, loc)
	}
	if signIn, mode := srv.GitHubNow(); !signIn || mode != "github" || srv.appSlug() != "my-gitstack" || srv.webhookSecret() != "hook" {
		t.Errorf("GitHubNow = %v, %q; slug %q, webhook %q", signIn, mode, srv.appSlug(), srv.webhookSecret())
	}

	srv.SetGitHub(GitHubLive{})
	if w := start(); w.Code == http.StatusFound {
		t.Errorf("start after removal = %d; want no redirect", w.Code)
	}
	if signIn, mode := srv.GitHubNow(); signIn || mode != "" {
		t.Errorf("GitHubNow after removal = %v, %q", signIn, mode)
	}
}
