package githubapp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
)

// UserRepo reads the repository with the user's own token. Every way the
// user can fail to reach it (missing, hidden, app not installed, a 403 that
// is not SSO) is the same ErrRepoNotFound, so an import can refuse them all
// alike; SSO keeps its own answer, which names the step that fixes it.
func TestGitHubProvider_UserRepo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer utoken" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/repos/acme/web":
			_, _ = w.Write([]byte(`{"id":5,"name":"web","owner":{"login":"acme","id":9},"permissions":{"admin":true,"push":true,"pull":true}}`))
		case "/repos/acme/docs":
			_, _ = w.Write([]byte(`{"id":6,"name":"docs","owner":{"login":"acme","id":9},"permissions":{"admin":false,"push":true,"pull":true}}`))
		case "/repos/acme/bare":
			_, _ = w.Write([]byte(`{"id":7,"name":"bare","owner":{"login":"acme","id":9}}`))
		case "/repos/acme/denied":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
		case "/repos/sso-org/web":
			w.Header().Set("X-GitHub-SSO", "required; url=https://github.com/orgs/sso-org/sso?authorization_request=abc")
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	p := &gitHubProvider{cfg: config.GitHubAppConfig{APIBaseURL: srv.URL}, httpc: srv.Client()}
	ctx := context.Background()

	web, err := p.UserRepo(ctx, "utoken", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}
	if web.Owner != "acme" || web.OwnerID != 9 || web.Name != "web" || web.RepoID != 5 || !web.Permissions.Admin {
		t.Fatalf("web = %+v", web)
	}
	docs, err := p.UserRepo(ctx, "utoken", "acme", "docs")
	if err != nil || docs.Permissions.Admin || !docs.Permissions.Push {
		t.Fatalf("docs = %+v, %v; want push without admin", docs, err)
	}
	bare, err := p.UserRepo(ctx, "utoken", "acme", "bare")
	if err != nil || bare.Permissions != (RepoPermissions{}) {
		t.Fatalf("bare = %+v, %v; want no permissions", bare, err)
	}
	for _, name := range []string{"missing", "denied"} {
		if _, err := p.UserRepo(ctx, "utoken", "acme", name); !errors.Is(err, ErrRepoNotFound) {
			t.Errorf("%s: err = %v; want ErrRepoNotFound", name, err)
		}
	}
	var sso *OrgSSORequiredError
	if _, err := p.UserRepo(ctx, "utoken", "sso-org", "web"); !errors.As(err, &sso) || sso.URL == "" {
		t.Errorf("sso-org: err = %v; want an SSO refusal with its URL", err)
	}
	if _, err := p.UserRepo(ctx, "other", "acme", "web"); !errors.Is(err, ErrUserAuthorizationRequired) {
		t.Errorf("rejected token: err = %v; want ErrUserAuthorizationRequired", err)
	}
	if _, err := p.UserRepo(ctx, "", "acme", "web"); !errors.Is(err, ErrUserAuthorizationRequired) {
		t.Errorf("no token: err = %v; want ErrUserAuthorizationRequired", err)
	}
}

// The local provider reads its per-user answers from files beside the bare
// repos: a repository permission, an org role and an account id.
func TestLocalProvider_UserRepoAndOrgRole(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"acme/web.git", "acme/docs.git", "acme/secret.git"} {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "init", "--bare", path).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
	}
	write := func(rel, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := &localProvider{root: root}
	ctx := context.Background()

	web, err := p.UserRepo(ctx, "local", "acme", "web")
	if err != nil || !web.Permissions.Admin || web.OwnerID != 0 || web.RepoID != localRepoID("acme", "web") {
		t.Fatalf("web by default = %+v, %v; want admin and no owner id", web, err)
	}
	m, err := p.ConfirmOrgMembership(ctx, "local", "acme")
	if err != nil || !m.Admin() || m.OrgID != 0 {
		t.Fatalf("acme by default = %+v, %v; want admin", m, err)
	}

	write("acme/docs.permission", "write\n")
	write("acme/secret.permission", "none\n")
	write("acme/.org-role", "member\n")
	write("acme/.github-id", "4242\n")
	docs, err := p.UserRepo(ctx, "local", "acme", "docs")
	if err != nil || docs.Permissions.Admin || !docs.Permissions.Push || docs.OwnerID != 4242 {
		t.Fatalf("docs = %+v, %v; want write and owner id 4242", docs, err)
	}
	for _, name := range []string{"secret", "missing"} {
		if _, err := p.UserRepo(ctx, "local", "acme", name); !errors.Is(err, ErrRepoNotFound) {
			t.Errorf("%s: err = %v; want ErrRepoNotFound", name, err)
		}
	}
	m, err = p.ConfirmOrgMembership(ctx, "local", "acme")
	if err != nil || m.Admin() || m.Role != OrgRoleMember || m.OrgID != 4242 {
		t.Fatalf("acme as member = %+v, %v", m, err)
	}
	info, err := p.FindRepo(ctx, nil, "acme", "web")
	if err != nil || info.OwnerID != 4242 {
		t.Fatalf("FindRepo = %+v, %v; want owner id 4242", info, err)
	}
	write("acme/.org-role", "none\n")
	if _, err := p.ConfirmOrgMembership(ctx, "local", "acme"); !errors.Is(err, ErrNotOrgMember) {
		t.Fatalf("acme as non-member: err = %v; want ErrNotOrgMember", err)
	}
}
