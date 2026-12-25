package methods

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

func TestProofCheck(t *testing.T) {
	for _, tc := range []struct {
		name           string
		proved, holder string
		ok             bool
	}{
		{"the session's own user", "U1", "U1", true},
		{"another account", "U2", "U1", false},
		{"no account", "", "U1", false},
		{"no session user", "U1", "", false},
	} {
		err := Proof{Method: Dev, UserULID: tc.proved}.Check(tc.holder)
		if (err == nil) != tc.ok || (err != nil && !errors.Is(err, ErrWrongAccount)) {
			t.Errorf("%s: Check = %v; want ok %v", tc.name, err, tc.ok)
		}
	}
}

// store has octo, who signs in with GitHub, and devy, a dev user with no
// identity.
func store(t *testing.T) (users.Store, *users.User, *users.User) {
	t.Helper()
	us := users.NewPostgresStore(dbtest.Open(t))
	octo, err := us.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{ID: 4242, Login: "Octo"}, "octo", ""))
	if err != nil {
		t.Fatal(err)
	}
	devy := users.User{ULID: "01HZ" + strings.Repeat("D", 22), Handle: "devy"}
	if err := us.Add(context.Background(), devy); err != nil {
		t.Fatal(err)
	}
	return us, octo, &devy
}

// The set keeps the usable methods in order, and For lists the ones an
// account has: GitHub only for an account that signs in with it.
func TestSetFor(t *testing.T) {
	us, octo, devy := store(t)
	start := func(http.ResponseWriter, *http.Request, githuboauth.Pending, string) (string, error) { return "", nil }
	set := NewSet(GitHubMethod{Users: us, Start: start}, nil, DevMethod{Users: us})

	names := func(u *users.User) []string {
		ms, err := set.For(context.Background(), u)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range ms {
			out = append(out, m.Name())
		}
		return out
	}
	if got := names(octo); strings.Join(got, ",") != "github,dev" {
		t.Errorf("octo's methods = %v; want [github dev]", got)
	}
	if got := names(devy); strings.Join(got, ",") != "dev" {
		t.Errorf("devy's methods = %v; want [dev]", got)
	}
	if _, ok := set.Get(GitHub); !ok {
		t.Error("Get(github) missing")
	}

	// GitHub without its OAuth app is not offered at all.
	bare := NewSet(GitHubMethod{Users: us}, DevMethod{Users: us})
	if _, ok := bare.Get(GitHub); ok {
		t.Error("an unconfigured GitHub method is offered")
	}
}

// GitHub's re-authentication is the shared GitHub start, as a
// re-authentication of the user, suggesting their own login.
func TestGitHubBeginReauth(t *testing.T) {
	us, octo, _ := store(t)
	var gotPending githuboauth.Pending
	var gotLogin string
	m := GitHubMethod{Users: us, Start: func(_ http.ResponseWriter, _ *http.Request, p githuboauth.Pending, login string) (string, error) {
		gotPending, gotLogin = p, login
		return "https://github.com/login/oauth/authorize?state=s", nil
	}}
	step, err := m.BeginReauth(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/auth/reauth", nil), Reauth{User: octo, Next: "/settings"})
	if err != nil {
		t.Fatal(err)
	}
	if step.Redirect == "" || step.Proof != nil {
		t.Errorf("step = %+v; want a redirect", step)
	}
	if gotPending.ReauthUser != octo.ULID || gotPending.Next != "/settings" || gotLogin != "Octo" {
		t.Errorf("start got %+v, login %q; want octo's re-authentication back to /settings", gotPending, gotLogin)
	}
}

// Dev re-authentication proves the account the handle names, and never
// creates one.
func TestDevBeginReauth(t *testing.T) {
	us, octo, _ := store(t)
	m := DevMethod{Users: us}
	prove := func(handle string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/auth/reauth", strings.NewReader(url.Values{"handle": {handle}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		step, err := m.BeginReauth(httptest.NewRecorder(), req, Reauth{User: octo})
		if err != nil || step.Proof == nil || step.Proof.Method != Dev {
			t.Fatalf("%q: step %+v, err %v; want a dev proof", handle, step, err)
		}
		return step.Proof.UserULID
	}
	if got := prove(" Octo "); got != octo.ULID {
		t.Errorf("octo proved %q; want %q", got, octo.ULID)
	}
	if got := prove("devy"); got == octo.ULID || got == "" {
		t.Errorf("devy proved %q; want devy's ULID", got)
	}
	for _, h := range []string{"nobody", "", "Not A Handle"} {
		if got := prove(h); got != "" {
			t.Errorf("%q proved %q; want no account", h, got)
		}
	}
	if _, ok := us.ByHandle(context.Background(), "nobody"); ok {
		t.Error("dev re-authentication created an account")
	}
}

// Works holds an identity to the set's methods: a github identity works
// while GitHub is offered, and a method the set lacks (passkeys before
// their stack, GitHub without its OAuth app) works for no one. Dev login
// has no identities, so it never counts.
func TestSetWorks(t *testing.T) {
	us, _, _ := store(t)
	start := func(http.ResponseWriter, *http.Request, githuboauth.Pending, string) (string, error) { return "", nil }
	gh := users.GitHubIdentity(4242, "Octo")
	pk := users.Identity{Method: users.MethodPasskey, Provider: "gitstack.example", Subject: "cred"}

	set := NewSet(GitHubMethod{Users: us, Start: start}, DevMethod{Users: us})
	if !set.Works(gh) {
		t.Error("a github identity does not work with GitHub offered")
	}
	if set.Works(pk) {
		t.Error("a passkey works on a server with no passkey method")
	}
	bare := NewSet(GitHubMethod{Users: us}, DevMethod{Users: us})
	if bare.Works(gh) {
		t.Error("a github identity works without GitHub's OAuth app")
	}
	if (DevMethod{Users: us}).Works(gh) {
		t.Error("dev login counts an identity")
	}
}
