package httpapi

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/importbatch"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// seedUpstream creates the bare repo owner/name under the local provider's
// root, with one commit on trunk.
func seedUpstream(t *testing.T, root, owner, name string) {
	t.Helper()
	upstream := filepath.Join(root, owner, name+".git")
	if err := os.MkdirAll(filepath.Dir(upstream), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, exec.Command("git", "init", "--bare", "--initial-branch=trunk", upstream))
	seed := importTestCommit(t, upstream, "seed")
	must(t, exec.Command("git", "--git-dir", upstream, "update-ref", "refs/heads/trunk", seed))
	must(t, exec.Command("git", "--git-dir", upstream, "symbolic-ref", "HEAD", "refs/heads/trunk"))
}

// A batch runs every item through ImportGitHubRepo: with alice three short
// of Free's repo ceiling, the fourth personal repo is refused by the quota, a repo GitHub doesn't have is
// refused as not found, and the rest import, including an org's repo after
// the batch creates the org with the user as its owner.
func TestImportBatch_ThroughImportGitHubRepo(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, n := range []string{"a", "b", "c", "d"} {
		seedUpstream(t, root, "alice", n)
	}
	seedUpstream(t, root, "acme", "widget")
	// The fake GitHub's acme has the id the listing gave the batch's org
	// item: an org is matched by its GitHub id.
	if err := os.WriteFile(filepath.Join(root, "acme", ".github-id"), []byte("5"), 0o644); err != nil {
		t.Fatal(err)
	}

	alice := aliceUser()
	alice.GitHubInstallations = []int64{1}
	srv, _ := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	srv.cfg.GitHubApp.Mode = "local"
	local, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(membershipProvider{Provider: local, member: true}, githubapp.NewPendingStore(timeNow), nil)
	srv.WithOrgNamespaces(registry.NewOrgNamespacePostgresStore(srv.sqlDB))
	srv.WithOrgMembers(registry.NewOrgMemberPostgresStore(srv.sqlDB))
	enforcePlans(t, srv)
	for i := range plans.For(plans.TierFree).MaxRepos - 3 {
		name := fmt.Sprintf("pre%d", i)
		if err := srv.repos.Create(context.Background(), registry.Repo{ID: repotest.ID("alice", name), Namespace: "alice", Name: name,
			OwnerULID: alice.ULID, CreatedAt: "t", Visibility: registry.VisibilityPrivate}); err != nil {
			t.Fatal(err)
		}
	}

	store := importbatch.NewStore(srv.sqlDB, srv.sqlDB)
	ctx := context.Background()
	items := []importbatch.NewItem{{Kind: importbatch.KindOrg, Namespace: "acme", GitHubOwner: "acme", InstallationID: 1,
		OwnerAvatarURL: "https://avatars.githubusercontent.com/u/5?v=4", OwnerGitHubID: 5}}
	for _, n := range []string{"a", "b", "c", "d", "missing"} {
		items = append(items, importbatch.NewItem{Kind: importbatch.KindRepo, Namespace: "alice", GitHubOwner: "alice", GitHubRepo: n, InstallationID: 1})
	}
	items = append(items, importbatch.NewItem{Kind: importbatch.KindRepo, Namespace: "acme", GitHubOwner: "acme", GitHubRepo: "widget", InstallationID: 1})
	b, err := store.Create(ctx, alice.ULID, items, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	w := importbatch.NewWorker(store, srv.ImportBatchImporter())
	w.Concurrency = 1
	w.Drain(ctx)

	got, err := store.Get(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"org:acme":      importbatch.StatusDone,
		"alice/a":       importbatch.StatusDone,
		"alice/b":       importbatch.StatusDone,
		"alice/c":       importbatch.StatusDone,
		"alice/d":       importbatch.StatusFailed + " plan_required",
		"alice/missing": importbatch.StatusFailed + " github_repo_not_found",
		"acme/widget":   importbatch.StatusDone,
	}
	for _, it := range got.Items {
		key := it.GitHubOwner + "/" + it.GitHubRepo
		if it.Kind == importbatch.KindOrg {
			key = "org:" + it.GitHubOwner
		}
		state := it.Status
		if it.ErrorCode != "" {
			state += " " + it.ErrorCode
		}
		if state != want[key] {
			t.Errorf("%s: %s (%s); want %s", key, state, it.ErrorMessage, want[key])
		}
	}
	if _, ok := srv.repos.Get(ctx, "alice", "d"); ok {
		t.Error("the repo over Free's quota was imported")
	}
	m, ok := srv.orgMembers.Get(ctx, "acme", alice.ULID)
	if !ok || m.Role != registry.OrgRoleOwner {
		t.Fatalf("acme membership = %+v, %v; want alice as owner", m, ok)
	}
	if _, ok := srv.repos.Get(ctx, "acme", "widget"); !ok {
		t.Fatal("acme/widget not imported into the new org")
	}
	if org, _ := srv.orgNamespaces.ByHandle(ctx, "acme"); org.AvatarURL != "https://avatars.githubusercontent.com/u/5?v=4" || org.GitHubID != 5 {
		t.Fatalf("acme org = %+v; want GitHub's avatar and id recorded", org)
	}
}
