package gitcallbacks

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// MirrorCredentials mints the linked repo's remote through the provider,
// answers Enabled false for a repo with no link, and refuses an unknown
// repo or a missing provider.
func TestMirrorCredentials(t *testing.T) {
	ctx := context.Background()
	store := registry.NewPostgresStore(dbtest.Open(t))
	for _, rec := range []registry.Repo{
		{ID: repotest.ID("dev", "linked"), Namespace: "dev", Name: "linked", OwnerULID: "01J000000000000000000000A0", CreatedAt: "2026-07-14T00:00:00Z",
			Visibility: registry.VisibilityPrivate,
			GitHubLink: registry.GitHubLink{Owner: "dev", Repo: "upstream", InstallationID: 1, MirrorEnabled: true}},
		{ID: repotest.ID("dev", "plain"), Namespace: "dev", Name: "plain", OwnerULID: "01J000000000000000000000A0", CreatedAt: "2026-07-14T00:00:00Z",
			Visibility: registry.VisibilityPrivate},
	} {
		if err := store.Create(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	want, err := provider.RemoteURL(ctx, registry.GitHubLink{Owner: "dev", Repo: "upstream", InstallationID: 1})
	if err != nil {
		t.Fatal(err)
	}
	c := New(&config.Config{}, Deps{Repos: store, Provider: provider})

	got, err := c.MirrorCredentials(ctx, repotest.RepoID("dev", "linked"))
	if err != nil || !got.Enabled || got.URL != want {
		t.Fatalf("linked = %+v, %v; want enabled %s", got, err, want)
	}
	if got, err := c.MirrorCredentials(ctx, repotest.RepoID("dev", "plain")); err != nil || got.Enabled {
		t.Fatalf("unlinked = %+v, %v; want not enabled", got, err)
	}
	if _, err := c.MirrorCredentials(ctx, repotest.RepoID("dev", "gone")); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Fatalf("unknown repo err = %v; want ErrRepoNotFound", err)
	}
	noProvider := New(&config.Config{}, Deps{Repos: store})
	if _, err := noProvider.MirrorCredentials(ctx, repotest.RepoID("dev", "linked")); !errors.Is(err, githubapp.ErrDisabled) {
		t.Fatalf("no provider err = %v; want ErrDisabled", err)
	}
}

// LandMirror hands a land the remote and the tip GitStack last confirmed
// on GitHub, says why the fetch gate refused when it does, and answers
// nothing for a repo that pushes nothing to GitHub.
func TestLandMirror(t *testing.T) {
	ctx := context.Background()
	store := registry.NewPostgresStore(dbtest.Open(t))
	link := registry.GitHubLink{Owner: "dev", Repo: "upstream", InstallationID: 1, MirrorEnabled: true}
	if err := store.Create(ctx, registry.Repo{ID: repotest.ID("dev", "repo"), Namespace: "dev", Name: "repo",
		OwnerULID: "01J000000000000000000000A0", CreatedAt: "2026-07-14T00:00:00Z",
		Visibility: registry.VisibilityPrivate, GitHubLink: link}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetGitHubMirrorRefStatus(ctx, "dev", "repo", "refs/heads/main", "abc", "2026-07-14T02:00:00Z", ""); err != nil {
		t.Fatal(err)
	}
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	want, err := provider.RemoteURL(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	repo := repotest.RepoID("dev", "repo")
	var refuse error
	deps := Deps{Repos: store, Provider: provider, Mirror: &githubapp.Mirror{Repos: store},
		AdmitFetch: func(context.Context, gitserver.RepoID) error { return refuse }}
	c := New(&config.Config{}, deps)

	got, err := c.LandMirror(ctx, repo, "main")
	if err != nil || got != (gitserver.LandMirror{Remote: want, Known: "abc"}) {
		t.Fatalf("main = %+v, %v; want remote %s known abc", got, err, want)
	}
	if got, _ := c.LandMirror(ctx, repo, "release"); got.Known != "" || got.Remote != want {
		t.Errorf("release = %+v; want the remote and no known tip", got)
	}
	refuse = errors.New("repository dev/repo is at its size cap")
	if got, _ := c.LandMirror(ctx, repo, "main"); got != (gitserver.LandMirror{FetchRefused: refuse.Error()}) {
		t.Errorf("refused fetch = %+v; want only the reason", got)
	}
	refuse = nil

	deps.Mirror = nil
	if got, _ := New(&config.Config{}, deps).LandMirror(ctx, repo, "main"); got != (gitserver.LandMirror{}) {
		t.Errorf("no mirror wired = %+v; want nothing", got)
	}
	off := link
	off.MirrorEnabled = false
	if err := store.SetGitHubLink(ctx, "dev", "repo", off); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.LandMirror(ctx, repo, "main"); got != (gitserver.LandMirror{}) {
		t.Errorf("mirroring off = %+v; want nothing", got)
	}
}

// A move's lease, the tip the git side saw on GitHub, becomes the mirror
// push's lease.
func TestMirrorUpdatesCarryTheLease(t *testing.T) {
	got := mirrorUpdates([]gitserver.BranchMove{
		{Branch: "main", Old: "a", New: "b", Lease: "b"},
		{Branch: "feat", Old: "c", New: "d"},
	})
	want := []githubapp.RefUpdate{
		{Old: "a", New: "b", Ref: "refs/heads/main", Expect: "b"},
		{Old: "c", New: "d", Ref: "refs/heads/feat"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("updates = %+v; want %+v", got, want)
	}
}

// A push's tags reach the mirror queue as refs/tags/* updates: a create
// leased on absence, a delete on the object GitStack had.
func TestTagMirrorUpdates(t *testing.T) {
	got := tagMirrorUpdates([]gitserver.TagMove{{Name: "v1", New: "aa"}, {Name: "v0", Old: "bb"}})
	want := []githubapp.RefUpdate{
		{Old: githubapp.ZeroSHA, New: "aa", Ref: "refs/tags/v1"},
		{Old: "bb", New: githubapp.ZeroSHA, Ref: "refs/tags/v0"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("updates = %+v; want %+v", got, want)
	}
}

// A RepoID made before a rename (a queued mirror push) names the repo by
// its id: after the old name is taken by a new repo, it still gets the
// renamed repo's remote, never the new repo's.
func TestMirrorCredentialsFollowRenameNotReuse(t *testing.T) {
	ctx := context.Background()
	store := registry.NewPostgresStore(dbtest.Open(t))
	oldLink := registry.GitHubLink{Owner: "dev", Repo: "archive-upstream", RepoID: 11, InstallationID: 1, MirrorEnabled: true}
	newLink := registry.GitHubLink{Owner: "dev", Repo: "fresh-upstream", RepoID: 12, InstallationID: 1, MirrorEnabled: true}
	if err := store.Create(ctx, registry.Repo{ID: repotest.ID("dev", "web"), Namespace: "dev", Name: "web",
		OwnerULID: "01J000000000000000000000A0", CreatedAt: "t", Visibility: registry.VisibilityPrivate, GitHubLink: oldLink}); err != nil {
		t.Fatal(err)
	}
	stale := repotest.RepoID("dev", "web") // made before the rename
	if err := store.Rename(ctx, stale.ID, "web-archive", "t"); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(ctx, registry.Repo{ID: repotest.ID("dev", "web-new"), Namespace: "dev", Name: "web",
		OwnerULID: "01J000000000000000000000A0", CreatedAt: "t", Visibility: registry.VisibilityPrivate, GitHubLink: newLink}); err != nil {
		t.Fatal(err)
	}
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	want, err := provider.RemoteURL(ctx, oldLink)
	if err != nil {
		t.Fatal(err)
	}
	c := New(&config.Config{}, Deps{Repos: store, Provider: provider})
	got, err := c.MirrorCredentials(ctx, stale)
	if err != nil || got.URL != want {
		t.Fatalf("stale RepoID's remote = %+v, %v; want the renamed repo's %s", got, err, want)
	}
	if ns, name, ok := c.repoName(ctx, stale); !ok || ns+"/"+name != "dev/web-archive" {
		t.Fatalf("repoName(stale) = %s/%s, %v; want dev/web-archive", ns, name, ok)
	}
}
