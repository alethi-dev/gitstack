package local

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// A stack that would land into a GitHub-managed branch is refused before
// anything moves: the branch follows GitHub, so a land here would be
// overwritten by the next pull and never mirrored out.
func TestLandIntoGitHubManagedBranchRefused(t *testing.T) {
	onCore(t)
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "site"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", "site")
	shas := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "base", Files: map[string]string{
			reviewpolicy.PolicyPath: "[mirror]\ngithub_managed = [\"production\"]\n",
		}},
		gittest.Commit{Ref: "refs/heads/production", Parent: ":1", Message: "prod", Files: map[string]string{"p.txt": "p\n"}},
		gittest.Commit{Ref: "refs/heads/hotfix", Parent: ":2", Message: "fix", Files: map[string]string{"f.txt": "f\n"}},
	)
	prod, tip := shas[1], shas[2]
	tree := gittest.Git(t, bare, "rev-parse", tip+"^{tree}")
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "acme/site", BranchName: "hotfix", BaseBranch: "production", PositionInStack: 1,
		AuthorULID: "01HAAAAAAAAAAAAAAAAAAAAAAA", Status: store.StatusOpen, DefaultMergeKind: store.MergeKindSquash,
		CreatedAt: "2026-05-27T00:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: tip, TipTreeSHA: tree, BaseSHA: prod,
			CommitSHAs: []string{tip}, CreatedAt: "2026-05-27T00:00:00Z"}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	storeOnCore(t, bare)
	_, err := NewStacks(root, StacksConfig{}, &fakeCallbacks{}).Land(context.Background(), gitserver.LandRequest{
		Repo: repotest.RepoID("acme", "site"), Branch: "hotfix", TargetReviewID: "R1",
		LanderULID: "01HBBBBBBBBBBBBBBBBBBBBBBB", DefaultBranch: "main",
	})
	var se *gitserver.StackError
	if !errors.As(err, &se) || se.Code != "base_github_managed" {
		t.Fatalf("land err = %v; want base_github_managed", err)
	}
	if got := gittest.Git(t, coreDir(t, bare), "rev-parse", "refs/heads/production"); got != prod {
		t.Fatalf("production moved to %s", got)
	}
}

// A GitHub-managed branch is GitHub's to keep or delete: prune keeps it even
// when it is merged, and a deletion on GitHub leaves the forge copy alone.
func TestGitHubManagedPruneAndFollowDelete(t *testing.T) {
	f := newMirrorFixture(t)
	ctx := context.Background()
	gittest.WriteCommits(t, f.bare, gittest.Commit{
		Ref: "refs/heads/main", Parent: "refs/heads/main",
		Files: map[string]string{reviewpolicy.PolicyPath: "[mirror]\ngithub_managed = [\"production\"]\n"}, Message: "policy",
	})
	gittest.Git(t, f.bare, "update-ref", "refs/heads/production", f.base)
	gittest.Git(t, f.bare, "push", f.gh, f.base+":refs/heads/production")
	sendToCore(t, f.bare, "refs/heads/main", "refs/heads/production")

	prune, err := f.srv.PruneMerged(ctx, gitserver.PruneRequest{Repo: devRepo, BaseBranch: "main", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range prune.Actions {
		if a.Branch == "production" && a.Action != "kept-policy" {
			t.Fatalf("production = %q; want kept-policy", a.Action)
		}
	}
	if len(prune.PolicyKeep) != 1 || prune.PolicyKeep[0] != "production" {
		t.Fatalf("policy keep = %v; want the managed glob", prune.PolicyKeep)
	}

	got, err := f.srv.FollowBranchDelete(ctx, gitserver.FollowBranchDeleteRequest{
		Repo: devRepo, Branch: "production", DeletedSHA: f.base, BaseBranch: "main",
	})
	if err != nil || got != gitserver.BranchDeleteKeptManaged {
		t.Fatalf("follow delete = %q, %v; want kept (managed)", got, err)
	}
	if tipOf(t, coreDir(t, f.bare), "refs/heads/production") != f.base {
		t.Fatal("forge production deleted")
	}
}

// A GitHub-managed branch can't be a stack's base: gs review create --base,
// a push naming it, and review rebase --onto all go through
// store.CheckStackBase, which refuses it before anything is carved.
func TestStackBaseRefusesGitHubManaged(t *testing.T) {
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "site"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", "site")
	gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "base", Files: map[string]string{
			reviewpolicy.PolicyPath: "[mirror]\ngithub_managed = [\"production\"]\n",
		}},
		gittest.Commit{Ref: "refs/heads/production", Parent: ":1", Message: "prod", Files: map[string]string{"p.txt": "p\n"}},
		gittest.Commit{Ref: "refs/heads/staging", Parent: ":1", Message: "staging", Files: map[string]string{"s.txt": "s\n"}},
	)
	ctx := context.Background()
	check := reviewpolicy.ManagedChecker(ctx, bare, "main")
	var be *store.BaseError
	if err := storetest.CheckStackBase(ctx, bare, "hotfix", "production", check); !errors.As(err, &be) || be.Code != store.BaseGitHubManaged {
		t.Fatalf("managed base = %v; want %s", err, store.BaseGitHubManaged)
	}
	if !strings.Contains(be.Msg, "open a PR from hotfix into production on GitHub") {
		t.Fatalf("message = %q", be.Msg)
	}
	if err := storetest.CheckStackBase(ctx, bare, "hotfix", "staging", check); err != nil {
		t.Fatalf("ordinary base refused: %v", err)
	}
}
