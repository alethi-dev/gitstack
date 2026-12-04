package fakegithub_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth/fakegithub"
)

const callbackURL = "https://gitstack.example/auth/github/callback"

// newGitHub is a stand-in for the test's callback URL.
func newGitHub(t *testing.T, accounts []fakegithub.Account) *fakegithub.GitHub {
	t.Helper()
	gh, err := fakegithub.New(fakegithub.Options{CallbackURL: callbackURL, Accounts: accounts})
	if err != nil {
		t.Fatal(err)
	}
	return gh
}

// newClient is githuboauth's real client pointed at the stand-in.
func newClient(gh *fakegithub.GitHub) (githuboauth.Config, githuboauth.Client) {
	cfg := githuboauth.Config{
		ClientID: gh.ClientID(), ClientSecret: gh.ClientSecret(), CallbackURL: callbackURL,
		Endpoints: gh.Endpoints(),
	}
	return cfg, githuboauth.NewClient(cfg)
}

// authorizeURL is the URL a sign-in sends the browser to.
func authorizeURL(cfg githuboauth.Config, state, login string) string {
	q := url.Values{"client_id": {cfg.ClientID}, "redirect_uri": {cfg.CallbackURL}, "state": {state}, "scope": {"read:user user:email"}}
	if login != "" {
		q.Set("login", login)
	}
	return cfg.AuthorizeURL() + "?" + q.Encode()
}

// code is the code in a callback URL, after checking its state.
func code(t *testing.T, cb, state string) string {
	t.Helper()
	u, err := url.Parse(cb)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cb, callbackURL+"?") || u.Query().Get("state") != state {
		t.Fatalf("callback %q", cb)
	}
	return u.Query().Get("code")
}

// A sign-in round-trips through githuboauth's real client: the code
// exchange, then /user and /user/emails for the account approved, with
// only its verified emails.
func TestRoundTrip(t *testing.T) {
	gh := newGitHub(t, nil)
	cfg, client := newClient(gh)
	cb, err := gh.Approve(authorizeURL(cfg, "st-1", ""), fakegithub.Account{
		ID: 4242, Login: "Octo-Cat", Name: "Octo Cat",
		Emails: []string{"octo@work.example", "octo@home.example"}, Unverified: []string{"typo@work.example"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tok, err := client.Exchange(ctx, code(t, cb, "st-1"))
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	p, err := client.GetUser(ctx, tok)
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if p.ID != 4242 || p.Login != "Octo-Cat" || p.DisplayName != "Octo Cat" || p.Email != "octo@work.example" {
		t.Errorf("profile = %+v", p)
	}
	if want := []string{"octo@work.example", "octo@home.example"}; !slices.Equal(p.VerifiedEmails, want) {
		t.Errorf("VerifiedEmails = %v; want %v", p.VerifiedEmails, want)
	}

	// A code is good once.
	if _, err := client.Exchange(ctx, code(t, cb, "st-1")); err == nil {
		t.Error("a spent code exchanged again")
	}
	// Another login with no id is another account; the same login again
	// keeps its id.
	cb, err = gh.Approve(authorizeURL(cfg, "st-2", ""), fakegithub.Account{Login: "second"})
	if err != nil {
		t.Fatal(err)
	}
	tok, _ = client.Exchange(ctx, code(t, cb, "st-2"))
	second, err := client.GetUser(ctx, tok)
	if err != nil || second.ID == 4242 || second.ID == 0 || second.Email != "" || len(second.VerifiedEmails) != 0 {
		t.Fatalf("second account = %+v, %v", second, err)
	}
	cb, _ = gh.Approve(authorizeURL(cfg, "st-3", ""), fakegithub.Account{Login: "SECOND"})
	tok, _ = client.Exchange(ctx, code(t, cb, "st-3"))
	if again, err := client.GetUser(ctx, tok); err != nil || again.ID != second.ID {
		t.Errorf("the same login again = %+v, %v; want id %d", again, err, second.ID)
	}
	if n := len(gh.Accounts()); n != 2 {
		t.Errorf("the page offers %d accounts; want 2", n)
	}
}

// The stand-in holds a request to its app and callback, as GitHub does,
// and a wrong secret or token gets nothing.
func TestRefusals(t *testing.T) {
	// No callback URL would let the page redirect anywhere.
	for _, cb := range []string{"", "/auth/github/callback"} {
		if _, err := fakegithub.New(fakegithub.Options{CallbackURL: cb}); err == nil {
			t.Errorf("New with the callback URL %q", cb)
		}
	}
	gh := newGitHub(t, nil)
	cfg, _ := newClient(gh)
	other := cfg
	other.ClientID = "someone-else"
	if _, err := gh.Approve(authorizeURL(other, "s", ""), fakegithub.Account{Login: "a"}); err == nil {
		t.Error("another app's request was approved")
	}
	other = cfg
	other.CallbackURL = "https://evil.example/cb"
	if _, err := gh.Approve(authorizeURL(other, "s", ""), fakegithub.Account{Login: "a"}); err == nil {
		t.Error("another callback was approved")
	}
	cb, err := gh.Deny(authorizeURL(cfg, "s", ""))
	if err != nil || !strings.Contains(cb, "error=access_denied") || !strings.Contains(cb, "state=s") {
		t.Errorf("deny = %q, %v", cb, err)
	}

	cb, _ = gh.Approve(authorizeURL(cfg, "s", ""), fakegithub.Account{Login: "a"})
	wrong := cfg
	wrong.ClientSecret = "nope"
	if _, err := githuboauth.NewClient(wrong).Exchange(context.Background(), code(t, cb, "s")); err == nil {
		t.Error("a wrong secret exchanged a code")
	}
	_, client := newClient(gh)
	if _, err := client.GetUser(context.Background(), "gho_unknown"); err == nil {
		t.Error("an unknown token read /user")
	}
}

// The page offers the known accounts and a form for another, prefilled
// from GitStack's login hint; its forms answer with a code or a cancel.
func TestAuthorizePage(t *testing.T) {
	gh := newGitHub(t, fakegithub.DefaultAccounts)
	cfg, client := newClient(gh)
	h := gh.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, authorizeURL(cfg, "st", "octo-dev"), nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("page: %d\n%s", rec.Code, body)
	}
	for _, want := range []string{`aria-label="Continue as @octo-dev"`, `aria-label="Continue as @octo-reviewer"`, `GitStack suggested @octo-dev.`, `id="login_as" name="login_as" type="text" value="octo-dev"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %s", want)
		}
	}

	post := func(form url.Values) *httptest.ResponseRecorder {
		for k, v := range map[string]string{"client_id": cfg.ClientID, "redirect_uri": callbackURL, "state": "st"} {
			form.Set(k, v)
		}
		req := httptest.NewRequest(http.MethodPost, fakegithub.Path+"/login/oauth/authorize", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	signedIn := func(rec *httptest.ResponseRecorder) int64 {
		t.Helper()
		if rec.Code != http.StatusFound {
			t.Fatalf("answer: %d %s", rec.Code, rec.Body)
		}
		tok, err := client.Exchange(context.Background(), code(t, rec.Header().Get("Location"), "st"))
		if err != nil {
			t.Fatal(err)
		}
		p, err := client.GetUser(context.Background(), tok)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	if id := signedIn(post(url.Values{"answer": {"account"}, "account": {"1002"}})); id != 1002 {
		t.Errorf("a known account signed in as %d", id)
	}
	if id := signedIn(post(url.Values{"answer": {"new"}, "login_as": {"typed"}, "id": {"777"}, "emails": {"t@x.example, t2@x.example"}})); id != 777 {
		t.Errorf("a typed account signed in as %d", id)
	}
	if rec := post(url.Values{"answer": {"new"}, "login_as": {"typed"}, "id": {"-3"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("a negative id: %d", rec.Code)
	}
	if rec := post(url.Values{"answer": {"cancel"}}); rec.Code != http.StatusFound || !strings.Contains(rec.Header().Get("Location"), "error=access_denied") {
		t.Errorf("cancel: %d %s", rec.Code, rec.Header().Get("Location"))
	}
}
