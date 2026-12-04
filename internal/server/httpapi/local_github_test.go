package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth/fakegithub"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
)

// A server without the stand-in has no page under its path: the router
// answers it as any unknown path.
func TestLocalGitHubOffByDefault(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, fakegithub.Path+"/login/oauth/authorize?client_id=x", nil))
	if w.Code == http.StatusOK || strings.Contains(w.Body.String(), "Local GitHub") {
		t.Fatalf("the stand-in answered on a server without it: %d\n%s", w.Code, w.Body.String())
	}
}

// With the stand-in, "Sign in with GitHub" goes to its page on this
// server, and the account picked there signs in through the real OAuth
// client, the code exchange and the API answered in-process.
func TestLocalGitHubSignsIn(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	const cb = "https://gs.dev/auth/github/callback"
	srv.testAuth().SignupMode = "open"
	gh, err := srv.UseLocalGitHubOAuth(githuboauth.Config{CallbackURL: cb}, nil, githuboauth.NewPendingStore(time.Now))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	start := httptest.NewRecorder()
	h.ServeHTTP(start, httptest.NewRequest(http.MethodGet, "/auth/github/start?next=%2Fsettings", nil))
	auth := start.Header().Get("Location")
	if start.Code != http.StatusFound || !strings.HasPrefix(auth, fakegithub.Path+"/login/oauth/authorize?") {
		t.Fatalf("start = %d -> %q; want the stand-in's authorize page", start.Code, auth)
	}
	page := httptest.NewRecorder()
	h.ServeHTTP(page, httptest.NewRequest(http.MethodGet, auth, nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Local GitHub") || strings.Contains(page.Body.String(), `role="alert"`) {
		t.Fatalf("authorize page = %d\n%s", page.Code, page.Body.String())
	}

	back, err := gh.Approve(auth, fakegithub.Account{ID: 31337, Login: "local-octo", Emails: []string{"octo@local.example"}})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(back)
	call := oauthCallbackRequest(u.RawQuery)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, call)
	if loc := w.Header().Get("Location"); w.Code != http.StatusFound || loc != "/signup/confirm" {
		t.Fatalf("callback = %d -> %q; want the handle picker", w.Code, loc)
	}
	done := confirmSignup(t, srv.Server, w, "local-octo")
	if done.Code != http.StatusFound {
		t.Fatalf("confirm = %d %s", done.Code, done.Body.String())
	}
	got, ok, err := srv.users.ByGitHubID(context.Background(), 31337)
	if err != nil || !ok || got.Handle != "local-octo" || got.GitHubLogin != "local-octo" {
		t.Fatalf("account = %+v, %v, %v", got, ok, err)
	}
	if _, ok := cookieValue(done.Result(), sessions.CookieName); !ok {
		t.Error("no session after the signup")
	}
}
