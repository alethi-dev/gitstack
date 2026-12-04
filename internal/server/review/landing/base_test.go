package landing

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestBuildPlanRefusesStackedBase pins the land-time backstop: a stack whose
// base carries open reviews of its own must not land, because landing moves
// the base's ref out from under those reviews.
func TestBuildPlanRefusesStackedBase(t *testing.T) {
	bare := t.TempDir() + "/" + repotest.ID("acme", "land") + ".git" // named for a repo id: its records are on Postgres (reviewdbtest)
	if err := exec.Command("git", "--git-dir", bare, "init", "--bare").Run(); err != nil {
		t.Fatalf("git init: %v", err)
	}
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
		cmd.Env = append(cmd.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	emptyTree := git("hash-object", "-w", "-t", "tree", "/dev/null")
	c1 := git("commit-tree", emptyTree, "-m", "c1")
	c2 := git("commit-tree", emptyTree, "-p", c1, "-m", "c2")
	git("update-ref", "refs/heads/release", c1)
	git("update-ref", "refs/heads/feat", c2)

	ctx := context.Background()
	save := func(id, branch, base string, tip string) {
		t.Helper()
		rec := &store.Review{
			ReviewID: id, BranchName: branch, BaseBranch: base,
			PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
			CreatedAt: "2026-05-17T10:00:00Z",
			Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: tip, CommitSHAs: []string{tip}}},
		}
		if _, err := storetest.SaveReview(ctx, bare, rec, ""); err != nil {
			t.Fatal(err)
		}
	}
	save("R1", "feat", "release", c2)

	if _, lerr := BuildPlan(ctx, storetest.MustOpen(t, bare), bare, "", "feat", "R1"); lerr != nil {
		t.Fatalf("plan into a plain release branch refused: %+v", lerr)
	}

	save("R2", "release", "main", c1)
	_, lerr := BuildPlan(ctx, storetest.MustOpen(t, bare), bare, "", "feat", "R1")
	if lerr == nil || lerr.Code != "bad_base" {
		t.Fatalf("plan into a stack branch = %+v; want bad_base", lerr)
	}
}
