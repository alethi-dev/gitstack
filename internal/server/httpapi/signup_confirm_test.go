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
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// newSignupServer is an open-mode server whose GitHub returns profile.
func newSignupServer(t *testing.T, profile users.GitHubProfile) *testServer {
	t.Helper()
	srv := newTestServerWithSeed(t) // seeds the user "joel"
	srv.ghClient = &fakeOAuthClient{profile: profile}
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "open"
	return srv
}

// startSignup runs /auth/github/start?handle=typed and its callback, and
// returns the pending signup's key.
func startSignup(t *testing.T, srv *Server, typed string) string {
	t.Helper()
	start := httptest.NewRecorder()
	srv.Handler().ServeHTTP(start, httptest.NewRequest(http.MethodGet,
		"/auth/github/start?handle="+url.QueryEscape(typed), nil))
	loc, err := url.Parse(start.Header().Get("Location"))
	if err != nil || start.Code != http.StatusFound {
		t.Fatalf("start = %d %q", start.Code, start.Header().Get("Location"))
	}
	cb := httptest.NewRecorder()
	srv.Handler().ServeHTTP(cb, oauthCallbackRequest("code=c&state="+loc.Query().Get("state")))
	key, ok := cookieValue(cb.Result(), signupCookieName)
	if cb.Header().Get("Location") != "/signup/confirm" || !ok {
		t.Fatalf("callback = %d -> %q; want the picker", cb.Code, cb.Header().Get("Location"))
	}
	return key
}

// prefilled is the picker's handle field value for the browser holding key.
func prefilled(t *testing.T, srv *Server, key string) string {
	t.Helper()
	w := signupGet(t, srv, "/signup/confirm", &http.Cookie{Name: signupCookieName, Value: key})
	if w.Code != http.StatusOK {
		t.Fatalf("picker = %d; body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	i := strings.Index(body, `id="gs-signup-handle"`)
	j := strings.Index(body[i:], `value="`)
	rest := body[i+j+len(`value="`):]
	return rest[:strings.Index(rest, `"`)]
}

// The picker starts from the handle typed on /signup, else the GitHub
// login's, whichever is free first.
func TestSignupConfirmPrefill(t *testing.T) {
	t.Parallel()
	srv := newSignupServer(t, users.GitHubProfile{ID: 42, Login: "Octo-Cat"})
	if got := prefilled(t, srv.Server, startSignup(t, srv.Server, "octo")); got != "octo" {
		t.Errorf("typed free handle: prefill %q; want octo", got)
	}
	if got := prefilled(t, srv.Server, startSignup(t, srv.Server, "joel")); got != "octo-cat" {
		t.Errorf("typed taken handle: prefill %q; want the login's octo-cat", got)
	}
	if got := prefilled(t, srv.Server, startSignup(t, srv.Server, "")); got != "octo-cat" {
		t.Errorf("nothing typed: prefill %q; want octo-cat", got)
	}
}

func TestSignupConfirmExpiredAndSingleUse(t *testing.T) {
	t.Parallel()
	srv := newSignupServer(t, users.GitHubProfile{ID: 42, Login: "newbie"})
	if w := signupGet(t, srv.Server, "/signup/confirm"); w.Code != http.StatusGone ||
		!strings.Contains(w.Body.String(), `data-signup-confirm="expired"`) {
		t.Fatalf("picker without a signup = %d; want 410 expired", w.Code)
	}
	key := startSignup(t, srv.Server, "")
	if w := postSignupConfirm(srv.Server, key, "newbie"); w.Code != http.StatusFound {
		t.Fatalf("confirm = %d; body=%s", w.Code, w.Body.String())
	}
	// The same signup cannot be finished twice.
	if w := postSignupConfirm(srv.Server, key, "newbie-2"); w.Code != http.StatusGone {
		t.Fatalf("second confirm = %d; want 410", w.Code)
	}
	if u, _ := srv.users.ByHandle(context.Background(), "newbie-2"); u != nil {
		t.Error("a second account was made from one signup")
	}
}

// A cross-site POST is refused and the signup stays pending.
func TestSignupConfirmRefusesCrossOrigin(t *testing.T) {
	t.Parallel()
	srv := newSignupServer(t, users.GitHubProfile{ID: 42, Login: "newbie"})
	key := startSignup(t, srv.Server, "")
	req := httptest.NewRequest(http.MethodPost, "/signup/confirm", strings.NewReader("handle=newbie"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.AddCookie(&http.Cookie{Name: signupCookieName, Value: key})
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-site confirm = %d; want 403", w.Code)
	}
	if _, ok, _ := srv.users.ByGitHubID(context.Background(), 42); ok {
		t.Fatal("cross-site confirm created the account")
	}
	if w := postSignupConfirm(srv.Server, key, "newbie"); w.Code != http.StatusFound {
		t.Fatalf("same-site confirm after the refusal = %d", w.Code)
	}
}

// A browser that carries someone's session is not held to the session's
// CSRF token on the anonymous confirm form.
func TestSignupConfirmWithAnotherSessionCookie(t *testing.T) {
	t.Parallel()
	srv := newSignupServer(t, users.GitHubProfile{ID: 42, Login: "newbie"})
	srv.sessions.Put(context.Background(), "sid-joel", sessions.Session{
		UserULID: srv.testUserULID, CSRFToken: "c", ExpiresAt: time.Now().Add(time.Hour),
	})
	key := startSignup(t, srv.Server, "")
	req := httptest.NewRequest(http.MethodPost, "/signup/confirm", strings.NewReader("handle=newbie"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: signupCookieName, Value: key})
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "sid-joel"})
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("confirm with a session cookie = %d; body=%s", w.Code, w.Body.String())
	}
	if u, ok, _ := srv.users.ByGitHubID(context.Background(), 42); !ok || u.Handle != "newbie" {
		t.Fatalf("account = %+v", u)
	}
}

// A visitor in a pending signup gets handle answers even when signup is
// closed to everyone else (an invite admitted them).
func TestSignupHandleCheckAnswersPendingSignup(t *testing.T) {
	t.Parallel()
	ts := newInviteTestServer(t, users.GitHubProfile{ID: 42, Login: "newbie"}) // closed mode
	ts.ghStates.Put(context.Background(), "st", githuboauth.Pending{Next: "/", ExpiresAt: timeNow().Add(10 * time.Minute)})
	req := oauthCallbackRequest("code=c&state=st")
	req.AddCookie(&http.Cookie{Name: inviteCookieName, Value: ts.rawToken})
	cb := httptest.NewRecorder()
	ts.Handler().ServeHTTP(cb, req)
	key, ok := cookieValue(cb.Result(), signupCookieName)
	if !ok {
		t.Fatalf("invited callback = %d -> %q; want the picker", cb.Code, cb.Header().Get("Location"))
	}
	if code, st := handleCheck(t, ts.Server, "alice", &http.Cookie{Name: signupCookieName, Value: key}); code != http.StatusOK || st != "taken" {
		t.Errorf("pending visitor's check = %d %q; want 200 taken", code, st)
	}
	if code, _ := handleCheck(t, ts.Server, "alice"); code != http.StatusForbidden {
		t.Errorf("anonymous check in closed mode = %d; want 403", code)
	}
	// The picker shows who invited them.
	page := signupGet(t, ts.Server, "/signup/confirm", &http.Cookie{Name: signupCookieName, Value: key})
	if !strings.Contains(page.Body.String(), "data-signup-invited") {
		t.Error("picker does not say who invited them")
	}
}
