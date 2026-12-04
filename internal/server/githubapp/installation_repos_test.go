package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// The import listing reads an installation's repositories with the user's
// own token, so GitHub returns only the ones the user can see, each with
// the user's permissions in it.
func TestGitHubProvider_ListInstallationRepos(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/installations/7/repositories" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Path != "/user/installations/42/repositories" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		switch got := r.Header.Get("Authorization"); got {
		case "Bearer utoken":
		case "Bearer expired":
			w.WriteHeader(http.StatusUnauthorized)
			return
		default:
			t.Errorf("want user token auth, got %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-RateLimit-Remaining", "4990")
		w.Header().Set("X-RateLimit-Limit", "5000")
		if r.URL.Query().Get("page") == "2" {
			_, _ = w.Write([]byte(`{"total_count":2,"repositories":[
				{"id":2,"name":"old-site","private":false,"size":3000,"archived":true,"fork":true,"default_branch":"master","owner":{"login":"acme"},"permissions":{"admin":false,"push":true,"pull":true}}]}`))
			return
		}
		w.Header().Set("Link", fmt.Sprintf(`<%s/user/installations/42/repositories?per_page=100&page=2>; rel="next"`, srv.URL))
		_, _ = w.Write([]byte(`{"total_count":2,"repositories":[
			{"id":1,"name":"web","private":true,"size":12288,"default_branch":"main","pushed_at":"2026-10-01T12:00:00Z","owner":{"login":"acme","id":9,"avatar_url":"https://avatars.githubusercontent.com/u/9?v=4"},"permissions":{"admin":true,"push":true,"pull":true}}]}`))
	}))
	defer srv.Close()

	p := &gitHubProvider{cfg: config.GitHubAppConfig{APIBaseURL: srv.URL}, httpc: srv.Client()}
	got, err := p.ListInstallationRepos(context.Background(), "utoken", 42)
	if err != nil {
		t.Fatalf("ListInstallationRepos: %v", err)
	}
	// The user token spends the user's own budget, so its reading must not
	// land in the installation's bucket the reconcile poller backs off on.
	if snap := p.RateLimitSnapshot(42); snap.Seen {
		t.Errorf("installation 42 rate limit recorded from a user-token read: %+v", snap)
	}
	if _, err := p.ListInstallationRepos(context.Background(), "expired", 42); !errors.Is(err, ErrUserAuthorizationRequired) {
		t.Errorf("expired token: err = %v; want ErrUserAuthorizationRequired", err)
	}
	if _, err := p.ListInstallationRepos(context.Background(), "utoken", 7); !errors.Is(err, ErrInstallationRequired) {
		t.Errorf("installation the user can't see: err = %v; want ErrInstallationRequired", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d repos across two pages; want 2: %+v", len(got), got)
	}
	web, old := got[0], got[1]
	if web.Owner != "acme" || web.Name != "web" || web.RepoID != 1 || web.SizeKB != 12288 ||
		web.Visibility != registry.VisibilityPrivate || web.DefaultBranch != "main" || web.PushedAt.IsZero() ||
		web.OwnerAvatarURL != "https://avatars.githubusercontent.com/u/9?v=4" || web.OwnerID != 9 ||
		web.Permissions != (RepoPermissions{Admin: true, Push: true, Pull: true}) {
		t.Fatalf("web parsed as %+v", web)
	}
	if !old.Archived || !old.Fork || old.Visibility != registry.VisibilityPublic || !old.PushedAt.IsZero() ||
		old.Permissions.Admin || !old.Permissions.Push {
		t.Fatalf("old-site parsed as %+v", old)
	}
}

func TestGitHubProvider_ListUserInstallationsRepositorySelection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"installations":[
			{"id":1,"repository_selection":"all","account":{"login":"me","id":77,"type":"User","avatar_url":"https://avatars.githubusercontent.com/u/1?v=4"}},
			{"id":2,"repository_selection":"selected","account":{"login":"acme","type":"Organization"}}]}`))
	}))
	defer srv.Close()
	p := &gitHubProvider{cfg: config.GitHubAppConfig{APIBaseURL: srv.URL}, httpc: srv.Client()}
	got, err := p.ListUserInstallations(context.Background(), "utoken")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].AvatarURL != "https://avatars.githubusercontent.com/u/1?v=4" || got[0].AccountID != 77 {
		t.Fatalf("account avatar = %q", got[0].AvatarURL)
	}
	if got[0].RepositorySelection != RepositorySelectionAll || got[1].RepositorySelection != "selected" {
		t.Fatalf("repository_selection parsed as %q, %q", got[0].RepositorySelection, got[1].RepositorySelection)
	}
}

// An org that enforces SAML SSO answers the membership read with a 403 that
// names SAML; the answer must say SSO (with GitHub's authorize link) while
// still failing closed as unverifiable for every existing caller.
func TestGitHubProvider_ConfirmOrgMembershipSSO(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/memberships/orgs/sso-org":
			w.Header().Set("X-GitHub-SSO", "required; url=https://github.com/orgs/sso-org/sso?authorization_request=abc")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource protected by organization SAML enforcement. You must grant your Personal Access token access to this organization."}`))
		case "/user/memberships/orgs/saml-body-org":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource protected by organization SAML enforcement."}`))
		case "/user/memberships/orgs/no-perm-org":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
		}
	}))
	defer srv.Close()
	p := &gitHubProvider{cfg: config.GitHubAppConfig{APIBaseURL: srv.URL}, httpc: srv.Client()}
	ctx := context.Background()

	_, err := p.ConfirmOrgMembership(ctx, "utoken", "sso-org")
	var sso *OrgSSORequiredError
	if !errors.As(err, &sso) || !errors.Is(err, ErrOrgSSORequired) || !errors.Is(err, ErrOrgMembershipUnverifiable) {
		t.Fatalf("sso-org: err = %v; want an SSO refusal that is also unverifiable", err)
	}
	if sso.URL != "https://github.com/orgs/sso-org/sso?authorization_request=abc" {
		t.Fatalf("sso URL = %q", sso.URL)
	}
	if _, err := p.ConfirmOrgMembership(ctx, "utoken", "saml-body-org"); !errors.Is(err, ErrOrgSSORequired) {
		t.Fatalf("saml-body-org: err = %v; want SSO required", err)
	}
	_, err = p.ConfirmOrgMembership(ctx, "utoken", "no-perm-org")
	if !errors.Is(err, ErrOrgMembershipUnverifiable) || errors.Is(err, ErrOrgSSORequired) {
		t.Fatalf("no-perm-org: err = %v; want unverifiable, not SSO", err)
	}
}

func TestGitHubProvider_ListUserOrgs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/memberships/orgs" || r.URL.Query().Get("state") != "active" {
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = w.Write([]byte(`[{"state":"active","organization":{"login":"acme","id":5,"avatar_url":"https://avatars.githubusercontent.com/u/5?v=4"}},{"state":"pending","organization":{"login":"invited"}}]`))
	}))
	defer srv.Close()
	p := &gitHubProvider{cfg: config.GitHubAppConfig{APIBaseURL: srv.URL}, httpc: srv.Client()}
	got, err := p.ListUserOrgs(context.Background(), "utoken")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Login != "acme" || got[0].ID != 5 || got[0].AvatarURL != "https://avatars.githubusercontent.com/u/5?v=4" {
		t.Fatalf("orgs = %v; want [acme]", got)
	}
}

func TestLocalProvider_ListInstallationRepos(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"acme/web.git", "acme/api.git", "dev/upstream.git"} {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "init", "--bare", "--initial-branch=trunk", path).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
	}
	// Not a bare repo: skipped.
	if err := os.MkdirAll(filepath.Join(root, "acme", "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A repository hidden from the user is left out; one they only write
	// to is listed without admin.
	if err := os.WriteFile(filepath.Join(root, "dev", "upstream.permission"), []byte("none\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "acme", "web.permission"), []byte("write\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := &localProvider{root: root}
	got, err := p.ListInstallationRepos(context.Background(), "local", 1)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range got {
		names = append(names, r.Owner+"/"+r.Name)
	}
	if fmt.Sprint(names) != "[acme/api acme/web]" {
		t.Fatalf("repos = %v", names)
	}
	if !got[0].Permissions.Admin || got[1].Permissions.Admin || !got[1].Permissions.Push {
		t.Fatalf("permissions = %+v, %+v; want admin on api, write on web", got[0].Permissions, got[1].Permissions)
	}
	if got[0].SizeKB == 0 || got[0].DefaultBranch != "trunk" {
		t.Fatalf("acme/api = %+v; want a size and the trunk default branch", got[0])
	}
	if _, err := p.ListInstallationRepos(context.Background(), "local", 0); !errors.Is(err, ErrInstallationRequired) {
		t.Fatalf("installation 0: err = %v", err)
	}
}

// A repo's owner avatar and id ride along on RepoInfo, for the org an
// import creates.
func TestRepoInfoOwnerProfile(t *testing.T) {
	info, err := repoInfoFromGitHubJSON([]byte(`{"id":1,"name":"web","owner":{"login":"acme","id":5,"avatar_url":"https://avatars.githubusercontent.com/u/5?v=4"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if info.OwnerID != 5 || info.OwnerAvatarURL != "https://avatars.githubusercontent.com/u/5?v=4" {
		t.Fatalf("owner profile = %d %q", info.OwnerID, info.OwnerAvatarURL)
	}
}
