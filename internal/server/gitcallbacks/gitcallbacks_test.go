package gitcallbacks

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// A nil reason (resolver error, or a refusal recorded before the limit was
// identified) still produces the generic sentence, and the machine tag stays
// intact: internal/gs/push/diagnose.go parses that exact first token.
func TestRejectPlanReadOnlyFormat(t *testing.T) {
	got := rejectPlanReadOnly(nil)
	for _, want := range []string{
		"gs-plan-readonly: this namespace is over its plan limits and is read-only.\n",
		"email dev@alethi.dev to raise the limit, or export or delete repos to get under it\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rejectPlanReadOnly output %q missing %q", got, want)
		}
	}
}

// The push refusal has to be able to SAY what it caught: the limit by name
// and the overage in numbers, alongside an unchanged machine tag.
func TestRejectPlanReadOnlyNamesTheLimit(t *testing.T) {
	got := rejectPlanReadOnly(&billing.ReadOnlyReason{
		Limit: billing.LimitStorage, Used: 3 << 30, Max: 2 << 30,
	})
	if !strings.HasPrefix(got, "gs-plan-readonly: ") {
		t.Errorf("output %q must start with the exact machine tag diagnose.go parses", got)
	}
	for _, want := range []string{
		"gs-plan-readonly: this namespace is over its plan storage quota and is read-only.\n",
		"Storage used: 3.0 GiB of 2.0 GiB (1.0 GiB over).\n",
		"email dev@alethi.dev to raise the limit, or export or delete repos to get under it\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rejectPlanReadOnly output %q missing %q", got, want)
		}
	}
}

// MirrorFailures reports only refs whose last push failed, and only for a
// repo with an enabled mirror when a mirror is wired at all.
func TestMirrorFailures(t *testing.T) {
	ctx := context.Background()
	store := registry.NewPostgresStore(dbtest.Open(t))
	rec := registry.Repo{
		ID:        repotest.ID("dev", "repo"),
		Namespace: "dev", Name: "repo", OwnerULID: "01J000000000000000000000A0",
		CreatedAt: "2026-07-14T00:00:00Z", Visibility: registry.VisibilityPrivate,
		GitHubLink: registry.GitHubLink{Owner: "dev", Repo: "upstream", InstallationID: 1, MirrorEnabled: true},
	}
	if err := store.Create(ctx, rec); err != nil {
		t.Fatal(err)
	}
	repo := repotest.RepoID("dev", "repo")
	c := New(&config.Config{}, Deps{Repos: store, Mirror: &githubapp.Mirror{}})

	if got, err := c.MirrorFailures(ctx, repo); err != nil || len(got) != 0 {
		t.Fatalf("no statuses: got %v, %v; want none", got, err)
	}
	if err := store.SetGitHubMirrorRefStatus(ctx, "dev", "repo", "refs/heads/main", "abc", "2026-07-14T02:00:00Z", "rejected"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetGitHubMirrorRefStatus(ctx, "dev", "repo", "refs/heads/ok", "def", "2026-07-14T02:01:00Z", ""); err != nil {
		t.Fatal(err)
	}
	// A pull request's branch is never mirrored: a failure left from
	// before that rule would warn on every push and never clear.
	if err := store.SetGitHubMirrorRefStatus(ctx, "dev", "repo", "refs/heads/gh-pr/7", "fed", "2026-07-14T02:02:00Z", "rejected"); err != nil {
		t.Fatal(err)
	}
	got, err := c.MirrorFailures(ctx, repo)
	want := []gitserver.MirrorFailure{{Ref: "refs/heads/main", At: "2026-07-14T02:00:00Z", Error: "rejected"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %v, %v; want %v", got, err, want)
	}

	// No mirror wired: silent.
	if got, _ := New(&config.Config{}, Deps{Repos: store}).MirrorFailures(ctx, repo); len(got) != 0 {
		t.Errorf("no mirror: got %v; want none", got)
	}
	// Mirror disabled for the repo: silent even with failures on record.
	off := rec.GitHubLink
	off.MirrorEnabled = false
	if err := store.SetGitHubLink(ctx, "dev", "repo", off); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.MirrorFailures(ctx, repo); len(got) != 0 {
		t.Errorf("disabled mirror: got %v; want none", got)
	}
}

// RepoPolicy answers the registry's base branch, and "main" for a repo the
// registry does not know or when there is no registry.
func TestRepoPolicyBaseBranch(t *testing.T) {
	ctx := context.Background()
	store := registry.NewPostgresStore(dbtest.Open(t))
	if err := store.Create(ctx, registry.Repo{
		ID:        repotest.ID("dev", "repo"),
		Namespace: "dev", Name: "repo", OwnerULID: "o", CreatedAt: "t",
		Visibility: registry.VisibilityPrivate, DefaultBranch: "trunk",
	}); err != nil {
		t.Fatal(err)
	}
	c := New(&config.Config{}, Deps{Repos: store})
	for id, want := range map[gitserver.RepoID]string{
		repotest.RepoID("dev", "repo"):  "trunk",
		repotest.RepoID("dev", "other"): "main",
	} {
		got, err := c.RepoPolicy(ctx, id)
		if err != nil || got.BaseBranch != want {
			t.Errorf("%s: got %+v, %v; want base %q", id, got, err, want)
		}
	}
	if got, err := New(nil, Deps{}).RepoPolicy(ctx, repotest.RepoID("dev", "repo")); err != nil || got.BaseBranch != "main" {
		t.Errorf("no registry: got %+v, %v; want main", got, err)
	}
}
