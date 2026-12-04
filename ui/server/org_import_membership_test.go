package server_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// membershipProvider is the local provider with GitHub's org membership
// answer replaced: member decides whether ConfirmOrgMembership confirms.
type membershipProvider struct {
	githubapp.Provider
	member bool
}

func (p membershipProvider) ConfirmOrgMembership(context.Context, string, string) (githubapp.OrgMembership, error) {
	if p.member {
		return githubapp.OrgMembership{Role: githubapp.OrgRoleAdmin}, nil
	}
	return githubapp.OrgMembership{}, githubapp.ErrNotOrgMember
}

// importOrgRepoFromHome boots a local-mode server where alice holds
// installation 1 (the one the local provider resolves acme/widget through),
// runs setup, then posts an import of acme/widget from alice's own home,
// which routes into the acme org namespace.
func importOrgRepoFromHome(t *testing.T, member bool, setup func(opts uiserver.Options, aliceULID string)) (uiserver.Options, string, string) {
	t.Helper()
	upstreamRoot := t.TempDir()
	upstream := filepath.Join(upstreamRoot, "acme", "widget.git")
	if err := os.MkdirAll(filepath.Dir(upstream), 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "git", "init", "--bare", "--initial-branch=trunk", upstream)
	seedBareGitRepo(t, upstream)
	local, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: upstreamRoot})
	if err != nil {
		t.Fatal(err)
	}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppMode = "local"
		opts.GitHubAppProvider = membershipProvider{Provider: local, member: member}
	})
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID: uid, Handle: "alice", DisplayName: "Alice", CreatedAt: "2026-05-22T00:00:00Z",
		GitHubID: 1, GitHubLogin: "alice", // connected; an installation alone connects first
		GitHubInstallations: []int64{1},
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	if setup != nil {
		setup(opts, uid)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour),
	})
	resp := postImport(t, hs.URL, sid, "alice", "acme/widget")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return opts, uid, string(body)
}

// An outside collaborator sees acme's installation but is not an acme
// member: importing from their home must not create the org with them as
// its owner.
func TestHandleNamespace_ImportFromHomeRejectsOutsideCollaborator(t *testing.T) {
	t.Parallel()
	opts, _, body := importOrgRepoFromHome(t, false, nil)
	if !strings.Contains(body, "GitHub does not confirm you are a member of this GitHub organization.") {
		t.Errorf("missing refusal\nbody:\n%s", body)
	}
	if _, ok := opts.OrgNamespaces.ByHandle(context.Background(), "acme"); ok {
		t.Fatal("an outside collaborator created the acme org namespace")
	}
	if _, ok := opts.Repos.Get(context.Background(), "acme", "widget"); ok {
		t.Fatal("repo imported for an outside collaborator")
	}
}

// A confirmed member an acme owner removed stays out: the import neither
// re-adds them nor lands a repo in the org.
func TestHandleNamespace_ImportFromHomeRespectsRemoval(t *testing.T) {
	t.Parallel()
	opts, uid, body := importOrgRepoFromHome(t, true, func(opts uiserver.Options, aliceULID string) {
		if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
			Handle: "acme", GitHubOwner: "acme", InstallationID: 1, CreatedByULID: "owner1", CreatedAt: "t",
		}); err != nil {
			t.Fatal(err)
		}
		if err := opts.OrgMembers.SeedOwner(context.Background(), "acme", "owner1", "t"); err != nil {
			t.Fatal(err)
		}
		if err := namespace.AddOrgMember(context.Background(), opts.OrgMembers, registry.OrgRoleOwner, "acme", aliceULID, registry.OrgRoleMember); err != nil {
			t.Fatal(err)
		}
		if err := namespace.RemoveOrgMember(context.Background(), opts.OrgMembers, registry.OrgRoleOwner, "acme", aliceULID); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(body, "You are not a member of the acme organization on GitStack.") {
		t.Errorf("missing refusal\nbody:\n%s", body)
	}
	if _, ok := opts.OrgMembers.Get(context.Background(), "acme", uid); ok {
		t.Fatal("the import re-added a removed member")
	}
	if _, ok := opts.Repos.Get(context.Background(), "acme", "widget"); ok {
		t.Fatal("a removed member imported into the org")
	}
}

// A confirmed member importing from a new org creates it as its owner.
func TestHandleNamespace_ImportFromHomeByConfirmedMember(t *testing.T) {
	t.Parallel()
	opts, uid, body := importOrgRepoFromHome(t, true, nil)
	if !strings.Contains(body, `data-imported="true"`) {
		t.Fatalf("import did not succeed\nbody:\n%s", body)
	}
	if m, ok := opts.OrgMembers.Get(context.Background(), "acme", uid); !ok || m.Role != registry.OrgRoleOwner {
		t.Fatalf("acme membership = %+v, %v; want owner", m, ok)
	}
	if _, ok := opts.Repos.Get(context.Background(), "acme", "widget"); !ok {
		t.Fatal("repo not imported into acme")
	}
}
