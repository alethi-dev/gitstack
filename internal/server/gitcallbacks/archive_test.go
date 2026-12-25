package gitcallbacks

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// An archived repo takes no push, stack operation or land from anyone,
// the server's own included, and the policy the git side reads says so.
func TestArchivedRepoRefusesEveryWrite(t *testing.T) {
	ctx := context.Background()
	store := registry.NewPostgresStore(dbtest.Open(t))
	rec := registry.Repo{ID: repotest.ID("dev", "web"), Namespace: "dev", Name: "web",
		OwnerULID: "01J000000000000000000000A0", CreatedAt: "t", Visibility: registry.VisibilityPublic}
	if err := store.Create(ctx, rec); err != nil {
		t.Fatal(err)
	}
	c := New(&config.Config{}, Deps{Repos: store})
	if err := c.CommitArchive(ctx, rec.RepoID(), true, rec.OwnerULID); err != nil {
		t.Fatal(err)
	}
	push, err := c.AuthorizePush(ctx, gitserver.PushAuthorization{Repo: rec.RepoID(), PusherULID: rec.OwnerULID, Refs: []string{"refs/heads/main"}})
	if err != nil || push.Allow || push.Code != gitserver.RepoArchivedCode || !strings.HasPrefix(push.Message, gitserver.RepoArchivedTag) {
		t.Fatalf("push = %+v, %v", push, err)
	}
	stack, err := c.AuthorizeStack(ctx, rec.RepoID(), "", "main")
	if err != nil || stack.Allow || stack.Code != gitserver.RepoArchivedCode {
		t.Fatalf("server's stack operation = %+v, %v", stack, err)
	}
	land, err := c.ApproveLand(ctx, gitserver.LandPlan{Repo: rec.RepoID(), Stage: gitserver.LandStarting})
	if err != nil || land.Allow || land.Code != gitserver.RepoArchivedCode || land.Status != 409 {
		t.Fatalf("land = %+v, %v", land, err)
	}
	if p, err := c.RepoPolicy(ctx, rec.RepoID()); err != nil || !p.Archived {
		t.Fatalf("policy = %+v, %v", p, err)
	}

	if err := c.CommitArchive(ctx, rec.RepoID(), false, rec.OwnerULID); err != nil {
		t.Fatal(err)
	}
	if push, _ := c.AuthorizePush(ctx, gitserver.PushAuthorization{Repo: rec.RepoID(), Refs: []string{"refs/heads/main"}}); !push.Allow {
		t.Fatalf("push after unarchive = %+v", push)
	}
}

// A repo created at a renamed repo's old name refuses a push of history
// unrelated to its own, naming where the renamed repo went, until an owner
// turns the check off; an ordinary repo never runs the check.
func TestUnrelatedHistoryRefusedOnATakenName(t *testing.T) {
	ctx := context.Background()
	store := registry.NewPostgresStore(dbtest.Open(t))
	old := registry.Repo{ID: repotest.ID("dev", "web"), Namespace: "dev", Name: "web",
		OwnerULID: "01J000000000000000000000A0", CreatedAt: "t", Visibility: registry.VisibilityPrivate}
	if err := store.Create(ctx, old); err != nil {
		t.Fatal(err)
	}
	c := New(&config.Config{PublicURL: "https://gitstack.example"}, Deps{Repos: store})
	if p, _ := c.RepoPolicy(ctx, old.RepoID()); p.UnrelatedHistoryCheck {
		t.Fatal("an ordinary repo runs the check")
	}
	if err := store.Rename(ctx, old.ID, "web-archive", "t"); err != nil {
		t.Fatal(err)
	}
	fresh := old
	fresh.ID = repotest.ID("dev", "web-new")
	if err := store.Create(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if p, _ := c.RepoPolicy(ctx, fresh.RepoID()); !p.UnrelatedHistoryCheck {
		t.Fatal("the repo that took the name runs no check")
	}
	push := gitserver.PushAuthorization{Repo: fresh.RepoID(), Refs: []string{"refs/heads/feature"}, UnrelatedBranches: []string{"feature"}}
	v, err := c.AuthorizePush(ctx, push)
	if err != nil || v.Allow || v.Code != "unrelated_history" ||
		!strings.Contains(v.Message, "dev/web-archive") || !strings.Contains(v.Message, "https://gitstack.example/dev/web-archive.git") {
		t.Fatalf("push = %+v, %v", v, err)
	}
	if _, err := store.ReleaseTakenOver(ctx, fresh.ID); err != nil {
		t.Fatal(err)
	}
	if v, _ := c.AuthorizePush(ctx, push); !v.Allow {
		t.Fatalf("push after the check was turned off = %+v", v)
	}
}
