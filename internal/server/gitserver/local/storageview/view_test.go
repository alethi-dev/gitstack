package storageview_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/storageview"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// TestMain gives the package a Postgres of its own.
func TestMain(m *testing.M) { pgtest.Main(m) }

// coreHolder is the lease holder the view's server writes as.
const coreHolder = "core-view-test"

// world is one test's storage: a truth on a fresh database and bucket,
// this server's caches over it, the repos the app lists, and the view.
// A repo's fixture is a plain bare repo in a folder of its own, copied
// into the truth (Manager.Copy) after each change, as an import does.
type world struct {
	t     *testing.T
	dbURL string
	objs  *objstore.Faulty
	refs  *refstore.Store
	m     *repocache.Manager
	sh    *storageview.View

	mu    sync.Mutex
	repos []gitserver.RepoID
	bares map[string]string
	// scratchFree is the scratch disk's free bytes.
	scratchFree uint64
	scratch     string
	// hintEnv is the view's HintEnv; deletesOff opens it with the
	// deployment's deletes off (on is the tests' default).
	hintEnv    string
	deletesOff bool
	// healthTimeout is the view's HealthTimeout (zero: its default).
	healthTimeout time.Duration
}

func newWorld(t *testing.T) *world {
	t.Helper()
	bucket, err := objstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &world{t: t, dbURL: pgtest.Fresh(t), objs: objstore.NewFaulty(bucket), bares: map[string]string{},
		scratchFree: 1 << 40, scratch: t.TempDir()}
}

// start opens the view over the world on the database at dbURL (the
// world's own, or a proxy to it), as the storage node does.
func (w *world) start(dbURL string) {
	w.t.Helper()
	ctx := context.Background()
	refs, err := refstore.Open(ctx, dbURL)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(refs.Close)
	m, err := repocache.New(ctx, repocache.Options{Root: w.t.TempDir(), Refs: refs, Objects: w.objs, Holder: coreHolder, Budget: 1 << 30})
	if err != nil {
		w.t.Fatal(err)
	}
	sh, err := storageview.Open(storageview.Config{Refs: refs, Objects: w.objs, Manager: m, Holder: coreHolder,
		Checks: filepath.Join(w.scratch, "checks"), DeleteAge: time.Millisecond, Deletes: !w.deletesOff,
		ReplayAfter: time.Millisecond, FreeSpace: w.freeSpace, HintEnv: w.hintEnv, HealthTimeout: w.healthTimeout})
	if err != nil {
		w.t.Fatal(err)
	}
	w.refs, w.m, w.sh = refs, m, sh
}

// bind links the world's bucket to its database through the view, as
// gsadmin storage bind does, so the deleting jobs run.
func (w *world) bind() gitserver.StorageBinding {
	w.t.Helper()
	b, err := w.sh.StorageBind(context.Background(), gitserver.StorageBindRequest{})
	if err != nil {
		w.t.Fatal(err)
	}
	return b
}

func (w *world) registered() []gitserver.RepoID {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.repos)
}

func (w *world) freeSpace(path string) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.scratchFree, nil
}

// create makes a repo with one commit on main and stores it in the truth.
func (w *world) create(name string) gitserver.RepoID {
	w.t.Helper()
	repo := gitserver.RepoIDFor(ulid.Make().String(), "dev", name)
	bare := filepath.Join(w.t.TempDir(), repo.ID+".git")
	gitIn(w.t, "", "init", "--quiet", "--bare", "--initial-branch=main", bare)
	w.mu.Lock()
	w.bares[repo.ID] = bare
	w.repos = append(w.repos, repo)
	w.mu.Unlock()
	w.commit(repo, "refs/heads/main", name)
	return repo
}

// write moves a ref: one commit on a fresh branch, stored in the truth.
func (w *world) write(repo gitserver.RepoID, text string) {
	w.t.Helper()
	w.commit(repo, "refs/heads/w-"+strings.ToLower(ulid.Make().String()), text)
}

// commit adds a commit holding text to ref in repo's folder, then copies
// the folder into the truth.
func (w *world) commit(repo gitserver.RepoID, ref, text string) {
	w.t.Helper()
	bare := w.bare(repo)
	blob := gitInStdin(w.t, bare, text, "hash-object", "-w", "--stdin")
	tree := gitInStdin(w.t, bare, "100644 blob "+blob+"\tw.txt\n", "mktree")
	args := []string{"commit-tree", tree, "-m", text}
	if parent, err := gitOut(bare, "rev-parse", "--verify", "--quiet", ref); err == nil && parent != "" {
		args = append(args, "-p", parent)
	}
	c := gitIn(w.t, bare, args...)
	gitIn(w.t, bare, "update-ref", ref, c)
	w.store(repo)
}

// store copies repo's folder into the truth.
func (w *world) store(repo gitserver.RepoID) {
	w.t.Helper()
	ctx := context.Background()
	v, err := repocache.ReadFolder(ctx, w.bare(repo))
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.m.Copy(ctx, repo.ID, w.bare(repo), v, repocache.CopyOptions{}); err != nil {
		w.t.Fatal(err)
	}
}

// remove deletes repo as the app does: off the app's list, and marked
// deleted in the truth.
func (w *world) remove(repo gitserver.RepoID) {
	w.t.Helper()
	w.mu.Lock()
	w.repos = slices.DeleteFunc(w.repos, func(r gitserver.RepoID) bool { return r.ID == repo.ID })
	w.mu.Unlock()
	if err := w.refs.MarkDeleted(context.Background(), repo.ID); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) bare(repo gitserver.RepoID) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.bares[repo.ID]
}

// truth opens the world's storage as an operator would.
func (w *world) truth() *refstore.Store {
	w.t.Helper()
	s, err := refstore.Connect(context.Background(), w.dbURL)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(s.Close)
	return s
}

func gitOut(dir string, args ...string) (string, error) {
	if dir != "" {
		args = append([]string{"--git-dir", dir}, args...)
	}
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=w", "GIT_AUTHOR_EMAIL=w@x", "GIT_COMMITTER_NAME=w", "GIT_COMMITTER_EMAIL=w@x")
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return gitInStdin(t, dir, "", args...)
}

func gitInStdin(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	if dir != "" {
		args = append([]string{"--git-dir", dir}, args...)
	}
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=w", "GIT_AUTHOR_EMAIL=w@x", "GIT_COMMITTER_NAME=w", "GIT_COMMITTER_EMAIL=w@x")
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func hasProblem(ps []gitserver.StorageProblem, code string) bool {
	for _, p := range ps {
		if p.Code == code {
			return true
		}
	}
	return false
}

// Deletes are off unless the deployment turns them on: a deleted repo past
// its age is not purged, the jobs only report it, and the status and the
// doctor say deletes are off.
func TestDeletesOffPurgesNothing(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.deletesOff = true
	w.start(w.dbURL)
	repo := w.create("site")
	w.bind()
	w.remove(repo)
	time.Sleep(5 * time.Millisecond) // past the delete age
	if err := w.sh.StorageMaintain(ctx); err != nil {
		t.Fatal(err)
	}
	if purged, err := w.truth().IsPurged(ctx, repo.ID); err != nil || purged {
		t.Fatalf("purged with deletes off: %v %v", purged, err)
	}
	rep, err := w.sh.StorageStatus(ctx, nil)
	if err != nil || rep.DeletesOn {
		t.Fatalf("status: deletes on %v, %v", rep.DeletesOn, err)
	}
	d, err := w.sh.StorageDoctor(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range d.Checks {
		found = found || (c.Name == "deletes on (this deployment)" && strings.HasPrefix(c.Detail, "deletes off (this deployment)"))
	}
	if !found {
		t.Fatalf("the doctor does not say deletes are off: %+v", d.Checks)
	}
}
