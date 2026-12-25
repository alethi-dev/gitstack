package proposal

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

const (
	aliceULID = "01J000000000000000000000A0"
	bobULID   = "01J000000000000000000000B0"
	carolULID = "01J000000000000000000000C0"
)

// gitFor is the git side over the root that holds bare, which tests place
// at <root>/alice/site.git (fixtureRepo's ID).
func gitFor(bare string) gitserver.Settings {
	return local.New(filepath.Dir(filepath.Dir(filepath.Dir(bare))))
}

// pendingReview returns the open proposal review on the reserved branch, if
// any.
func pendingReview(ctx context.Context, git gitserver.Settings, rec *registry.Repo, branch string) (*store.Review, bool, error) {
	p, err := git.PendingProposal(ctx, repoID(rec), branch, rec.BaseBranch())
	if err != nil {
		return nil, false, err
	}
	return p.Review, p.Review != nil, nil
}

// seedPath is a file the generic engine tests seed main with.
const seedPath = ".gitstack/seed.toml"

// listPath is the file appendLine edits.
const listPath = ".gitstack/list.toml"

// appendLine is a build function that adds line to listPath as it reads at
// the source, the way a real settings edit rewrites its file from where the
// edit starts, so edits on one pending proposal accumulate.
func appendLine(ctx context.Context, t *testing.T, bare, line string) buildFunc {
	return func(sourceRev, _ string) ([]FileChange, string, error) {
		files, err := gitFor(bare).ReadConfig(ctx, repotest.RepoID("alice", "site"), sourceRev, []string{listPath})
		if err != nil {
			return nil, "", err
		}
		return []FileChange{{Path: listPath, Body: append(files[listPath], []byte(line+"\n")...)}}, "test: add " + line, nil
	}
}

func fixtureRepo() *registry.Repo {
	return &registry.Repo{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: aliceULID, DefaultBranch: "main"}
}

func mustRun(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
}

// gitOut runs git in the repo's cache (coreDir), where the operations
// wrote.
func gitOut(t *testing.T, bare string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir", coreDir(t, bare)}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// The engine writes several paths and deletes others in one commit, starts
// an update from the pending tip, and treats a change set that leaves every
// path as the source has it as no change.
func TestProposeWritesAndDeletesPaths(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{seedPath: "seed = 1\n"})
	const branch = "settings/test"
	var sources []string
	build := func(changes ...FileChange) buildFunc {
		return func(sourceRev, _ string) ([]FileChange, string, error) {
			sources = append(sources, sourceRev)
			return changes, "test: edit\n\nbody", nil
		}
	}

	res, err := propose(ctx, gitFor(bare), fixtureRepo(), branch, true, build(
		FileChange{Path: ".gitstack/a.toml", Body: []byte("a = 1\n")},
		FileChange{Path: seedPath, Delete: true},
	))
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	if !res.Created || res.Branch != branch {
		t.Fatalf("result = %+v", res)
	}
	files := gitOut(t, bare, "ls-tree", "-r", "--name-only", "refs/heads/"+branch)
	if files != ".gitstack/a.toml\nREADME.md" {
		t.Fatalf("tree = %q; want .gitstack/a.toml beside the README", files)
	}
	mainTip := gitOut(t, bare, "rev-parse", "refs/heads/main")
	if sources[0] != mainTip {
		t.Fatalf("first source = %s; want main %s", sources[0], mainTip)
	}

	// Same content again: the pending tip already has it.
	if _, err := propose(ctx, gitFor(bare), fixtureRepo(), branch, true, build(
		FileChange{Path: ".gitstack/a.toml", Body: []byte("a = 1\n")},
		FileChange{Path: seedPath, Delete: true},
	)); !errors.Is(err, ErrNoChange) {
		t.Fatalf("repeat = %v; want ErrNoChange", err)
	}
	if sources[1] != res.NewBranchTip {
		t.Fatalf("update source = %s; want the pending tip %s", sources[1], res.NewBranchTip)
	}

	second, err := propose(ctx, gitFor(bare), fixtureRepo(), branch, true, build(
		FileChange{Path: ".gitstack/a.toml", Body: []byte("a = 2\n")},
	))
	if err != nil || second.Created || second.ReviewID != res.ReviewID {
		t.Fatalf("second = %+v, %v; want an update of %s", second, err, res.ReviewID)
	}
	// Built on main, so the seed file is back: the update only carries the
	// changes the builder returned.
	if body := gitOut(t, bare, "cat-file", "-p", "refs/heads/"+branch+":.gitstack/a.toml"); body != "a = 2" {
		t.Fatalf("a.toml = %q", body)
	}
	pending, ok, err := pendingReview(ctx, gitFor(bare), fixtureRepo(), branch)
	if err != nil || !ok || len(pending.Patchsets) != 2 || pending.Title != "test: edit" || pending.BranchName != branch {
		t.Fatalf("pending = %+v, %v, %v", pending, ok, err)
	}
	if _, ok, _ := pendingReview(ctx, gitFor(bare), fixtureRepo(), VouchBranch("dev")); ok {
		t.Fatal("a settings/test proposal shows up as a vouch proposal")
	}
}
