package local

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/oklog/ulid/v2"
)

// newCoreRepo is a repo id of its own (the truth's rows outlive the
// test's bucket) and a Server over a fresh volume root, with a storage
// core as repolock's backend for the test.
func newCoreRepo(t *testing.T, name string) (*Server, gitserver.RepoID, *repocachetest.Core) {
	t.Helper()
	core := repocachetest.New(t, repocachetest.Options{})
	quietSizes(t)
	core.Use(t)
	return New(t.TempDir()), gitserver.RepoIDFor(ulid.Make().String(), "dev", name), core
}

// noVolumeFolder fails the test when repo has a folder on s's volume.
func noVolumeFolder(t *testing.T, s *Server, repo gitserver.RepoID) {
	t.Helper()
	p, err := s.path(repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("the volume has a folder for %s: %v", repo, err)
	}
}

// cacheHead is the branch HEAD names in repo's cache, synced for a read.
func cacheHead(t *testing.T, core *repocachetest.Core, repo gitserver.RepoID) string {
	t.Helper()
	h, err := core.Manager.Open(context.Background(), repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	out, err := exec.Command("git", "--git-dir", h.Dir(), "symbolic-ref", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// CreateRepo under the storage core makes the repo in the truth, not on
// the volume: its row with the default branch, and the seed commit's
// branch through the commit step with its objects in the bucket. The
// repo then takes writes, reads through the core with HEAD on its
// default branch, refuses a second create, and deletes through the
// backend (no ErrNotKept, so no volume folder needed).
func TestCreateRepoUnderTheStorageCore(t *testing.T) {
	s, repo, core := newCoreRepo(t, "made")
	ctx := context.Background()
	if err := s.CreateRepo(ctx, gitserver.CreateRepoRequest{Repo: repo, DefaultBranch: "trunk", Seed: true}); err != nil {
		t.Fatalf("CreateRepo: %v", err)
	}
	noVolumeFolder(t, s, repo)
	st, err := core.Refs.State(ctx, repo.ID)
	if err != nil || st.DefaultBranch != "trunk" || st.Deleted {
		t.Fatalf("state = %+v, %v; want a live repo on trunk", st, err)
	}
	seed := core.Truth(t, repo.ID)["refs/heads/main"]
	if seed == "" {
		t.Fatalf("the truth has no seed commit: %v", core.Truth(t, repo.ID))
	}
	core.Whole(t, repo.ID)
	if head := cacheHead(t, core, repo); head != "refs/heads/trunk" {
		t.Errorf("the cache's HEAD = %q, want refs/heads/trunk", head)
	}

	if err := s.CreateRepo(ctx, gitserver.CreateRepoRequest{Repo: repo}); !errors.Is(err, gitserver.ErrRepoExists) {
		t.Fatalf("a second create = %v, want ErrRepoExists", err)
	}

	wl, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := gitcmd.Command(wl.Context(ctx), gitcmd.Options{GitDir: wl.Dir()}, "update-ref", "refs/heads/topic", seed).CombinedOutput(); err != nil {
		t.Fatalf("a write on the new repo: %v\n%s", err, out)
	}
	if err := wl.End(ctx); err != nil {
		t.Fatal(err)
	}
	if got := core.Truth(t, repo.ID)["refs/heads/topic"]; got != seed {
		t.Fatalf("the truth's topic = %q, want %s", got, seed)
	}

	if err := s.DeleteRepo(ctx, repo); err != nil {
		t.Fatalf("DeleteRepo: %v", err)
	}
	if st, err := core.Refs.State(ctx, repo.ID); err != nil || !st.Deleted {
		t.Fatalf("state after the delete = %+v, %v; want deleted", st, err)
	}
	if _, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID}); !errors.Is(err, repolock.ErrRepoGone) {
		t.Fatalf("a write after the delete: %v, want ErrRepoGone", err)
	}
}

// An empty repo (no seed) is a row with no refs.
func TestCreateEmptyRepoUnderTheStorageCore(t *testing.T) {
	s, repo, core := newCoreRepo(t, "empty")
	ctx := context.Background()
	if err := s.CreateRepo(ctx, gitserver.CreateRepoRequest{Repo: repo}); err != nil {
		t.Fatalf("CreateRepo: %v", err)
	}
	noVolumeFolder(t, s, repo)
	if st, err := core.Refs.State(ctx, repo.ID); err != nil || st.DefaultBranch != "main" {
		t.Fatalf("state = %+v, %v; want a repo on main", st, err)
	}
	if truth := core.Truth(t, repo.ID); len(truth) != 0 {
		t.Fatalf("the truth of an empty repo = %v", truth)
	}
}

// ImportRepo under the storage core stores the mirror clone in the
// truth: the source's branches and tags with every object they reach,
// its other refs pruned, the default branch as asked, and no folder on
// the volume. An import over an existing repo is refused, and one past
// the size cap leaves no repo in the truth.
func TestImportRepoUnderTheStorageCore(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=trunk", src).CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	tip := gittest.WriteCommits(t, src, gittest.Commit{Ref: "refs/heads/trunk", Files: map[string]string{"big": strings.Repeat("x", 64<<10)}, Message: "seed"})[0]
	gittest.Git(t, src, "update-ref", "refs/gitstack/reviews/R1/meta", tip)
	gittest.Git(t, src, "update-ref", "refs/tags/v1", tip)

	s, repo, core := newCoreRepo(t, "imported")
	ctx := context.Background()
	res, err := s.ImportRepo(ctx, gitserver.ImportRepoRequest{Repo: repo, Remote: gitserver.Remote{URL: src, Enabled: true}, DefaultBranch: "trunk"})
	if err != nil {
		t.Fatalf("ImportRepo: %v", err)
	}
	if res.PrunedRefs != 1 {
		t.Errorf("pruned %d refs, want the review ref", res.PrunedRefs)
	}
	noVolumeFolder(t, s, repo)
	truth := core.Truth(t, repo.ID)
	if len(truth) != 2 || truth["refs/heads/trunk"] != tip || truth["refs/tags/v1"] != tip {
		t.Fatalf("the truth = %v, want trunk and v1 at %s", truth, tip)
	}
	if st, err := core.Refs.State(ctx, repo.ID); err != nil || st.DefaultBranch != "trunk" {
		t.Fatalf("state = %+v, %v; want trunk", st, err)
	}
	core.Whole(t, repo.ID)
	if head := cacheHead(t, core, repo); head != "refs/heads/trunk" {
		t.Errorf("the cache's HEAD = %q, want refs/heads/trunk", head)
	}

	if _, err := s.ImportRepo(ctx, gitserver.ImportRepoRequest{Repo: repo, Remote: gitserver.Remote{URL: src}}); !errors.Is(err, gitserver.ErrRepoExists) {
		t.Fatalf("an import over an existing repo = %v, want ErrRepoExists", err)
	}

	small := gitserver.RepoIDFor(ulid.Make().String(), "dev", "small")
	_, err = s.ImportRepo(ctx, gitserver.ImportRepoRequest{Repo: small, Remote: gitserver.Remote{URL: src}, MaxBytes: 1024})
	var tooLarge *gitserver.RepoTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("an import over the cap = %v, want RepoTooLargeError", err)
	}
	if _, err := core.Refs.State(ctx, small.ID); !errors.Is(err, refstore.ErrRepoNotFound) {
		t.Fatalf("a refused import left a row: %v", err)
	}
}

// A create whose seed commit fails leaves no live repo behind: the row it
// made is marked deleted, so no repo with a row and none of its refs is
// ever served.
func TestCreateRepoUnderTheStorageCoreWhoseSeedFails(t *testing.T) {
	_, repo, core := newCoreRepo(t, "unseeded")
	// commit-tree fails: its signing program is false.
	s := New(t.TempDir(), WithCommitConfig(config.CommitConfig{
		Signing: gitcmd.Signing{Enabled: true, Key: "key", Format: "ssh", Program: "false"}}))
	ctx := context.Background()
	if err := s.CreateRepo(ctx, gitserver.CreateRepoRequest{Repo: repo, Seed: true}); err == nil {
		t.Fatal("CreateRepo with a failing seed succeeded")
	}
	st, err := core.Refs.State(ctx, repo.ID)
	if err != nil || !st.Deleted {
		t.Fatalf("state = %+v, %v; want the half-made repo deleted", st, err)
	}
	if _, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID}); !errors.Is(err, repolock.ErrRepoGone) {
		t.Fatalf("a write on the half-made repo: %v, want ErrRepoGone", err)
	}
	noVolumeFolder(t, s, repo)
}

// An import under the core clones on the server's own disk, never the
// volume (whose root is read-only here), and the size it reports, like
// MeasureRepo and a remeasure, is the truth's: the bytes of the repo's
// live packs, not a folder's.
func TestImportUnderTheStorageCoreSizesFromTheTruth(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", src).CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	gittest.WriteCommits(t, src, gittest.Commit{Ref: "refs/heads/main", Files: map[string]string{"big": strings.Repeat("y", 32<<10)}, Message: "seed"})

	core := repocachetest.New(t, repocachetest.Options{})
	quietSizes(t)
	core.Use(t)
	volume := t.TempDir()
	if err := os.Chmod(volume, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(volume, 0o755) })
	pub := &sizeEvents{}
	s := New(volume, WithPublisher(pub))
	repo := gitserver.RepoIDFor(ulid.Make().String(), "dev", "sized")
	ctx := context.Background()
	if _, err := s.ImportRepo(ctx, gitserver.ImportRepoRequest{Repo: repo, Remote: gitserver.Remote{URL: src, Enabled: true}}); err != nil {
		t.Fatalf("ImportRepo with a read-only volume: %v", err)
	}
	if entries, _ := os.ReadDir(volume); len(entries) != 0 {
		t.Errorf("the import wrote to the volume: %v", entries)
	}
	want, err := core.Refs.PackBytes(ctx, repo.ID)
	if err != nil || want == 0 {
		t.Fatalf("PackBytes = %d, %v", want, err)
	}
	pub.mu.Lock()
	events := append([]gitserver.RepoSize(nil), pub.events...)
	pub.mu.Unlock()
	if len(events) == 0 || events[len(events)-1].Bytes != want {
		t.Fatalf("size reports %+v, want the last at the truth's %d bytes", events, want)
	}
	if got, err := s.MeasureRepo(ctx, gitserver.MeasureRequest{Repo: repo}); err != nil || got != want {
		t.Errorf("MeasureRepo = %d, %v; want %d", got, err, want)
	}
	if rep, err := s.Repair(ctx, gitserver.RepairRequest{Repo: repo, Kind: gitserver.RepairRemeasure}); err != nil || rep.Bytes != want {
		t.Errorf("remeasure = %+v, %v; want %d", rep, err, want)
	}
	if entries, err := os.ReadDir(core.Root()); err != nil {
		t.Fatal(err)
	} else {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".work-") {
				t.Errorf("the import left its work folder %s", e.Name())
			}
		}
	}
	if err := s.DeleteRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MeasureRepo(ctx, gitserver.MeasureRequest{Repo: repo}); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("MeasureRepo of a deleted repo = %v, want ErrRepoNotFound", err)
	}
}
