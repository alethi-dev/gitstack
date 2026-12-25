package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// An account with no GitHub here at all (a passkey signup: no GitHub
// login, no App authorization, no installation) is bob in these tests.
// Every GitHub import or create asks it to connect GitHub, in the API that
// gs uses and on the web cards, and works once it has.

// noGitHubServer is a server in the local GitHub App's mode with alice (a
// GitHub signup) and bob (no GitHub), and upstream repos under root.
func noGitHubServer(t *testing.T, root string) (*Server, *httptest.Server) {
	t.Helper()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser(), bobUser()}, nil)
	srv.cfg.GitHubApp.Mode = "local"
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	srv.WithOrgNamespaces(registry.NewOrgNamespacePostgresStore(srv.sqlDB))
	srv.WithOrgMembers(registry.NewOrgMemberPostgresStore(srv.sqlDB))
	return srv, ts
}

// connectBob records a GitHub account and an App authorization on bob, as
// Connect GitHub does.
func connectBob(t *testing.T, srv *Server, login string) {
	t.Helper()
	bob, _ := srv.users.ByHandle(context.Background(), "bob")
	if _, err := srv.users.SetGitHubAccount(context.Background(), bob.ULID, users.GitHubAccount{ID: 4242, Login: login}); err != nil {
		t.Fatal(err)
	}
}

func TestNoGitHubImportAsksToConnect(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	seedUpstream(t, root, "bob-gh", "tools")
	srv, ts := noGitHubServer(t, root)

	// gs repo import: Connect, with where to do it, not a membership
	// refusal for the account's own repository.
	res := doAuthPOST(t, ts, "/api/v1/repos/import/github", `{"github_owner":"bob-gh","github_repo":"tools"}`, bobToken)
	b := decodeAPIErr(t, res)
	if res.StatusCode != http.StatusForbidden || b.Error.Code != "github_app_user_auth_required" ||
		!strings.HasPrefix(b.Error.Message, "Connect GitHub") || b.Error.Details["auth_url"] != "/github/app/user/start?next=%2Fbob" {
		t.Fatalf("import with no GitHub = %d %+v", res.StatusCode, b.Error)
	}
	assertNotImported(t, srv, "bob", "tools")

	// The dashboard's import card: the same, as its connect step.
	web := mountWebForms(t, srv, ts, "bob")
	code, body := web.importRepo("bob", "bob-gh/tools")
	if code != http.StatusOK || !strings.Contains(body, "connect your GitHub account") ||
		!strings.Contains(body, `data-waiting-install="true"`) || strings.Contains(body, "organization membership") ||
		strings.Contains(body, "not a member") {
		t.Errorf("import card with no GitHub: %d\n%s", code, body)
	}
	assertNotImported(t, srv, "bob", "tools")

	// Connected later: the account's own repository imports.
	connectBob(t, srv, "bob-gh")
	res = doAuthPOST(t, ts, "/api/v1/repos/import/github", `{"github_owner":"bob-gh","github_repo":"tools"}`, bobToken)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("import after connecting = %d %+v", res.StatusCode, decodeAPIErr(t, res).Error)
	}
	res.Body.Close()
	if _, ok := srv.repos.Get(context.Background(), "bob", "tools"); !ok {
		t.Error("import after connecting registered no bob/tools")
	}
}

func TestNoGitHubCreateAsksToConnect(t *testing.T) {
	t.Parallel()
	srv, ts := noGitHubServer(t, t.TempDir())

	// gs repo create --github with no --github-owner: Connect, with where
	// to do it, rather than a 400 about a JSON field.
	res := doAuthPOST(t, ts, "/api/v1/repos/create/github", `{"namespace":"bob","name":"widget"}`, bobToken)
	b := decodeAPIErr(t, res)
	if res.StatusCode != http.StatusForbidden || b.Error.Code != "github_app_user_auth_required" ||
		b.Error.Message != "Connect GitHub to create repositories on it, then retry." || b.Error.Details["auth_url"] != "/github/app/user/start?next=%2Fbob" {
		t.Fatalf("create with no GitHub = %d %+v", res.StatusCode, b.Error)
	}
	if _, ok := srv.repos.Get(context.Background(), "bob", "widget"); ok {
		t.Error("the refused create registered bob/widget")
	}

	// Connected later: the owner defaults to the connected login.
	connectBob(t, srv, "bob-gh")
	res = doAuthPOST(t, ts, "/api/v1/repos/create/github", `{"namespace":"bob","name":"widget"}`, bobToken)
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		t.Fatalf("create after connecting = %d %+v", res.StatusCode, decodeAPIErr(t, res).Error)
	}
	body := readJSON(t, res)
	if m, _ := body["github_mirror"].(map[string]any); m == nil || m["owner"] != "bob-gh" {
		t.Errorf("create after connecting mirrored to %v; want bob-gh", body["github_mirror"])
	}
}
