package githubapp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
)

// AuthenticatedUser reads the account behind a user token from GET /user,
// and refuses an answer it cannot trust instead of returning an empty
// account.
func TestGitHubProvider_AuthenticatedUser(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		want    UserAccount
		wantErr error // nil: any error is fine when want is zero
	}{
		{name: "ok", status: 200, body: `{"id":583231,"login":"octocat","avatar_url":"https://avatars.example/u/583231","email":"octo@example.com"}`,
			want: UserAccount{ID: 583231, Login: "octocat", AvatarURL: "https://avatars.example/u/583231", Email: "octo@example.com"}},
		{name: "revoked token", status: 401, body: `{"message":"Bad credentials"}`, wantErr: ErrUserAuthorizationRequired},
		{name: "server error", status: 502, body: `bad gateway`},
		{name: "no id", status: 200, body: `{"login":"octocat"}`},
		{name: "no login", status: 200, body: `{"id":583231}`},
		{name: "not json", status: 200, body: `<html>`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/user" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer utoken" {
					t.Errorf("want user token auth, got %q", got)
				}
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()

			p := &gitHubProvider{cfg: config.GitHubAppConfig{APIBaseURL: srv.URL}, httpc: srv.Client()}
			got, err := p.AuthenticatedUser(context.Background(), "utoken")
			if c.want != (UserAccount{}) {
				if err != nil || got != c.want {
					t.Fatalf("AuthenticatedUser = %+v, %v; want %+v", got, err, c.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("AuthenticatedUser = %+v; want an error", got)
			}
			if c.wantErr != nil && !errors.Is(err, c.wantErr) {
				t.Fatalf("AuthenticatedUser err = %v; want %v", err, c.wantErr)
			}
			if errors.Is(err, ErrNoUserAccount) {
				t.Fatalf("AuthenticatedUser err = %v; a real GitHub never answers ErrNoUserAccount", err)
			}
		})
	}

	p := &gitHubProvider{cfg: config.GitHubAppConfig{APIBaseURL: "http://127.0.0.1:0"}}
	if _, err := p.AuthenticatedUser(context.Background(), ""); !errors.Is(err, ErrUserAuthorizationRequired) {
		t.Fatalf("empty token err = %v; want ErrUserAuthorizationRequired", err)
	}
}

// Local mode's fake GitHub gives every user the same token, so it names no
// account: the connect callback records nothing for it.
func TestLocalProvider_AuthenticatedUser(t *testing.T) {
	p := &localProvider{root: t.TempDir()}
	if _, err := p.AuthenticatedUser(context.Background(), "local"); !errors.Is(err, ErrNoUserAccount) {
		t.Fatalf("local token err = %v; want ErrNoUserAccount", err)
	}
	if _, err := p.AuthenticatedUser(context.Background(), ""); !errors.Is(err, ErrUserAuthorizationRequired) {
		t.Fatalf("empty token err = %v; want ErrUserAuthorizationRequired", err)
	}
	if _, err := (disabledProvider{}).AuthenticatedUser(context.Background(), "x"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("disabled err = %v; want ErrDisabled", err)
	}
}

// UserEmails lists GET /user/emails with the user's token; a token GitHub
// refuses is ErrUserAuthorizationRequired, and a refusal for want of the
// Email addresses permission is an error, not an empty list.
func TestGitHubProvider_UserEmails(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		want    []UserEmail
		wantErr error
	}{
		{name: "ok", status: 200, body: `[{"email":"octo@example.com","primary":true,"verified":true},{"email":"old@example.com","primary":false,"verified":false},{"email":""}]`,
			want: []UserEmail{{Email: "octo@example.com", Primary: true, Verified: true}, {Email: "old@example.com"}}},
		{name: "revoked token", status: 401, body: `{"message":"Bad credentials"}`, wantErr: ErrUserAuthorizationRequired},
		{name: "no permission", status: 403, body: `{"message":"Resource not accessible by integration"}`},
		{name: "not json", status: 200, body: `<html>`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/user/emails" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer utoken" {
					t.Errorf("want user token auth, got %q", got)
				}
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()

			p := &gitHubProvider{cfg: config.GitHubAppConfig{APIBaseURL: srv.URL}, httpc: srv.Client()}
			got, err := p.UserEmails(context.Background(), "utoken")
			if c.want != nil {
				if err != nil || len(got) != len(c.want) {
					t.Fatalf("UserEmails = %+v, %v; want %+v", got, err, c.want)
				}
				for i := range got {
					if got[i] != c.want[i] {
						t.Fatalf("UserEmails = %+v; want %+v", got, c.want)
					}
				}
				return
			}
			if err == nil {
				t.Fatalf("UserEmails = %+v; want an error", got)
			}
			if c.wantErr != nil && !errors.Is(err, c.wantErr) {
				t.Fatalf("UserEmails err = %v; want %v", err, c.wantErr)
			}
		})
	}
	if _, err := (&localProvider{root: t.TempDir()}).UserEmails(context.Background(), "local"); !errors.Is(err, ErrNoUserAccount) {
		t.Fatalf("local UserEmails err = %v; want ErrNoUserAccount", err)
	}
}
