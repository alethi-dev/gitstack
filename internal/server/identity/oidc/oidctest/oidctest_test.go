package oidctest_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/oidc"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc/oidctest"
)

func discover(t *testing.T, iss *oidctest.Issuer) *oidc.Provider {
	t.Helper()
	p, err := oidc.Discover(context.Background(), oidc.Config{
		Issuer: iss.URL(), ClientID: iss.ClientID(), ClientSecret: iss.ClientSecret(),
		PublicURL: "https://gitstack.example",
	}, oidc.Options{HTTPClient: iss.Client()})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	return p
}

// finish answers the callback URL the provider redirected to.
func finish(t *testing.T, p *oidc.Provider, store *oidc.PendingStore, state, callback string) (oidc.Result, error) {
	t.Helper()
	u, err := url.Parse(callback)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := oidc.CallbackFromQuery(u.Query())
	if err != nil {
		t.Fatal(err)
	}
	return p.Finish(context.Background(), store, state, cb)
}

// The provider round-trips through identity/oidc: a sign-in, then a
// re-authentication that needs a recent auth_time.
func TestRoundTrip(t *testing.T) {
	iss, err := oidctest.New(oidctest.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer iss.Close()
	p := discover(t, iss)
	store := oidc.NewPendingStore(nil)

	authURL, state, err := p.Begin(context.Background(), store, oidc.Start{Purpose: oidc.PurposeSignIn, ClientKey: "c", Next: "/x"})
	if err != nil {
		t.Fatal(err)
	}
	cb, err := iss.Approve(authURL, oidctest.Account{Subject: "u-1", PreferredUsername: "Ann", Email: "ann@example.com", EmailVerified: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cb, "https://gitstack.example/auth/oidc/callback?") {
		t.Fatalf("callback %q", cb)
	}
	res, err := finish(t, p, store, state, cb)
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if res.Subject != "u-1" || res.Issuer != iss.URL() || res.PreferredUsername != "Ann" || !res.EmailVerified || res.Next != "/x" {
		t.Errorf("result = %+v", res)
	}

	// Re-authentication: prompt=login, and a stale auth_time is refused.
	authURL, state, err = p.Begin(context.Background(), store, oidc.Start{Purpose: oidc.PurposeReauth, UserULID: "01JBX7T2N9Q4S8V6W3Y5Z0A1B2"})
	if err != nil {
		t.Fatal(err)
	}
	cb, err = iss.Approve(authURL, oidctest.Account{Subject: "u-1", AuthTime: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if iss.LastAuthorization().Get("prompt") != "login" {
		t.Error("re-authentication did not ask for prompt=login")
	}
	if _, err := finish(t, p, store, state, cb); !errors.Is(err, oidc.ErrReauthStale) {
		t.Errorf("stale auth_time: %v; want ErrReauthStale", err)
	}
}

// The authorization page's form approves as the account typed, and Deny
// answers access_denied.
func TestAuthorizationPage(t *testing.T) {
	iss, err := oidctest.New(oidctest.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer iss.Close()
	p := discover(t, iss)
	store := oidc.NewPendingStore(nil)
	authURL, state, err := p.Begin(context.Background(), store, oidc.Start{Purpose: oidc.PurposeSignIn, ClientKey: "c"})
	if err != nil {
		t.Fatal(err)
	}
	page, err := iss.Client().Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	page.Body.Close()
	if page.StatusCode != http.StatusOK {
		t.Fatalf("authorization page: %s", page.Status)
	}
	form := url.Values{"answer": {"approve"}, "sub": {"typed"}}
	for k, v := range iss.LastAuthorization() {
		form[k] = v
	}
	noFollow := *iss.Client()
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := noFollow.PostForm(iss.URL()+"/authorize", form)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	got, err := finish(t, p, store, state, res.Header.Get("Location"))
	if err != nil || got.Subject != "typed" {
		t.Fatalf("approve by form: %+v, %v", got, err)
	}

	authURL, state, err = p.Begin(context.Background(), store, oidc.Start{Purpose: oidc.PurposeSignIn, ClientKey: "c"})
	if err != nil {
		t.Fatal(err)
	}
	cb, err := iss.Deny(authURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := finish(t, p, store, state, cb); !errors.Is(err, oidc.ErrCancelled) {
		t.Errorf("deny: %v; want ErrCancelled", err)
	}
}
