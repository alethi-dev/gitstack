package contracttest

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/storagecore"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The contract under the cloud storage core
// (docs/design/2026-10-17-cloud-storage.md, Reads, as built), installed
// the way the flip installs it (storagecore.Install): every read runs in
// the repo's cache, synced to the truth; every write, pushes included,
// takes the repo's lease and commits through the commit step, served on
// the hook socket beside the push hooks.
//
// Creates and seeds make the repo in the truth: a seed is one write,
// whose refs go through the commit step. Its review data is in Postgres,
// as production's is, keyed by the repo's id alone
// (reviewdbtest.KeyByID).

// noJobs runs none of the core's jobs: the tests drive the core directly.
type noJobs struct{}

func (noJobs) Start(context.Context, jobs.Job) {}

var (
	coreRefsOnce sync.Once
	coreRefs     *refstore.Store
	coreRefsErr  error
)

// newCore is newLocalRoot with the storage core installed over a bucket
// folder of its own and the package's Postgres, for the test.
func newCore(t *testing.T, cb gitserver.Callbacks) Impl {
	t.Helper()
	impl, root, sock := newLocalRoot(t, cb)
	url := pgtest.URL(t)
	coreRefsOnce.Do(func() { coreRefs, coreRefsErr = refstore.Open(context.Background(), url) })
	if coreRefsErr != nil {
		t.Fatal(coreRefsErr)
	}
	objs, err := objstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	core, err := storagecore.Install(context.Background(), noJobs{}, storagecore.Options{
		Refs: coreRefs, Objects: objs, Root: t.TempDir(), HooksDir: t.TempDir(),
		Holder: "contracttest-" + ulid.Make().String(), HookSocket: sock,
		Config: &config.Config{RepoRoot: root}, Callbacks: cb, ReplayAfter: -time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(core.Uninstall)
	return impl
}

// TestLocalUnderTheStorageCore runs the whole contract suite against
// gitserver/local under the storage core.
func TestLocalUnderTheStorageCore(t *testing.T) {
	reviewdbtest.KeyByID(t)
	Run(t, newCore)
}

// Clone and fetch under the storage core with a real git client: the
// advertisement is the truth's refs with HEAD on its default branch, in
// both protocol versions; a partial clone fetches file contents on demand;
// a write the core committed reaches a fetch, and a partial clone's lazy
// fetch of its new file; and a deleted repo is not found.
func TestCloneAndFetchUnderTheStorageCore(t *testing.T) {
	reviewdbtest.KeyByID(t)
	ctx := context.Background()
	s := newSeeded(t, newCore)
	tr := s.impl.Transport
	url := serveGit(t, tr, s.repo)
	work := t.TempDir()

	if err := tr.RepoExists(ctx, s.repo); err != nil {
		t.Fatalf("RepoExists = %v", err)
	}
	wantErr(t, "RepoExists of a repo the truth never stored", tr.RepoExists(ctx, newRepoID(t, "acme", "missing")), gitserver.ErrRepoNotFound)

	clones := map[string]string{}
	for _, proto := range []string{"0", "2"} {
		dst := filepath.Join(work, "clone-v"+proto)
		mustClient(t, work, "-c", "protocol.version="+proto, "clone", "--quiet", url, dst)
		if got := mustClient(t, dst, "rev-parse", "HEAD", "origin/feature"); got != s.c[1]+"\n"+s.c[3] {
			t.Errorf("protocol v%s clone: HEAD, origin/feature = %q; want c1, c3", proto, got)
		}
		if got := mustClient(t, dst, "symbolic-ref", "HEAD"); got != "refs/heads/main" {
			t.Errorf("protocol v%s clone checked out %s, want main", proto, got)
		}
		clones[proto] = dst
	}
	ls := mustClient(t, work, "ls-remote", url)
	for _, want := range []string{s.c[1] + "\tHEAD", s.c[1] + "\trefs/heads/main", s.c[3] + "\trefs/heads/feature", s.c[4] + "\trefs/heads/topic"} {
		if !strings.Contains(ls, want) {
			t.Errorf("ls-remote lacks %q:\n%s", want, ls)
		}
	}
	partial := filepath.Join(work, "partial")
	mustClient(t, work, "clone", "--quiet", "--filter=blob:none", "--no-checkout", url, partial)
	if got := mustClient(t, partial, "show", s.c[0]+":src/foo.go"); got != "package foo" {
		t.Errorf("partial clone read %q", got)
	}

	// A write under the core: a commit through the API, which the truth
	// takes through the commit step.
	res, err := s.impl.Stacks.CommitFiles(ctx, gitserver.CommitFilesRequest{
		Repo: s.repo, Branch: "api", Base: s.c[1], Message: "api\n",
		Edits:  []gitserver.FileEdit{{Path: "api.txt", Content: []byte("api\n")}},
		Author: gitserver.CommitAuthor{Name: "Ada", Email: "ada@example.com"}, ActorULID: pusherULID, DefaultBranch: "main",
	})
	if err != nil {
		t.Fatalf("CommitFiles: %v", err)
	}
	for proto, dst := range clones {
		mustClient(t, dst, "-c", "protocol.version="+proto, "fetch", "--quiet", "origin")
		if got := mustClient(t, dst, "rev-parse", "origin/api"); got != res.Commit {
			t.Errorf("protocol v%s fetch: origin/api = %s, want %s", proto, got, res.Commit)
		}
	}
	mustClient(t, partial, "fetch", "--quiet", "--filter=blob:none", "origin")
	if got := mustClient(t, partial, "show", res.Commit+":api.txt"); got != "api" {
		t.Errorf("partial clone's lazy fetch of the new file read %q", got)
	}

	if err := s.impl.Lifecycle.DeleteRepo(ctx, s.repo); err != nil {
		t.Fatalf("DeleteRepo: %v", err)
	}
	// The app asks RepoExists before every advertise and exchange.
	wantErr(t, "RepoExists of a deleted repo", tr.RepoExists(ctx, s.repo), gitserver.ErrRepoNotFound)
	var w strings.Builder
	err = tr.AdvertiseRefs(ctx, gitserver.TransportRequest{Repo: s.repo, Service: "git-upload-pack"}, &w)
	if !errors.Is(err, gitserver.ErrRepoNotFound) || w.Len() != 0 {
		t.Errorf("AdvertiseRefs of a deleted repo = %v, wrote %q", err, w.String())
	}
	if _, err := s.impl.Reads.Refs(ctx, s.repo); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("Refs of a deleted repo = %v, want ErrRepoNotFound", err)
	}
}
