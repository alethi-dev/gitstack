package repocachetest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// A storage core per test, for the packages whose tests build whole
// servers (httpapi.New) in parallel and name their repos by fixed ids
// (repotest.ID): Core.Use swaps one core in for the whole process, which
// a parallel test cannot share, and one database cannot hold two tests'
// repos of the same id.
//
// Route, from the package's TestMain, makes a template database with the
// storage core's tables once, and installs a router as repolock's
// backend for the whole run. Root makes a test's repo root (the server's
// RepoRoot) with a core of its own: a database copied from the template
// (CREATE DATABASE ... TEMPLATE, dropped when the test ends), a bucket
// folder, a cache root and a commit step. The router sends every call for
// a repo under that root to that core, so each test's repos live in its
// own truth, as a server's live in production's.
//
// The test's fixtures keep building repos with plain git in the repo's
// folder under the root (repotest.Path), which this calls the workbench,
// and the core and the workbench are kept the same both ways:
//
//   - In: before each call for a repo, a workbench whose refs or objects
//     changed since the router last looked (a fixture made the repo or
//     committed to it) is copied into the truth (Manager.Copy, forced):
//     its refs, deletes included, and the objects they reach, and the new
//     objects no ref reaches (a commit only a review record names), which
//     the volume could read too.
//   - Out: when a write ends, the repo's refs in its cache are copied over
//     the workbench's, which borrows the cache's objects (an alternates
//     file), so a test that reads the folder sees what the server wrote,
//     as it did on the volume. A repo the server made gets a workbench
//     at its first write; a repo the server deletes loses it.
//
// The review data a fixture writes by the workbench's folder and the
// server writes by the cache's are one repo's (reviewdbtest.SameRepo).
//
// A fixture must not change a workbench while the server writes the repo:
// the copy in would wait for the server's write, and the write's copy out
// for the copy in. A volume test doing that raced the server anyway.
//
// A test's core runs the commit step's reference-transaction hook but
// not receive-pack's pre-receive and post-receive: a push runs no
// GitStack hooks, as a test server's pushes never did (its repos had
// none, and it serves no hook socket).

// installed is the router Route installed; nil outside Route.
var installed atomic.Pointer[router]

// templateDB is the name of the database Route migrated, which Root copies.
var templateDB atomic.Pointer[string]

// writeWait bounds how long a test's end waits for its core's uses.
const writeWait = 30 * time.Second

// testPoolConns bounds each test's refstore pool: many tests run at once
// against one Postgres, beside the app's and the review data's pools.
const testPoolConns = 2

// Route runs run with a storage core per test available (Root): it makes
// the template database, installs the router as repolock's backend, and
// drops the template when run returns. It returns run's exit code; 1,
// with the reason on stderr, when the template cannot be made. Call it
// from TestMain, inside reviewdbtest.Run when the package has one.
func Route(run func() int) int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	tmplURL, drop, err := pgtest.Create(ctx, "")
	if err != nil {
		cancel()
		fmt.Fprintf(os.Stderr, "repocachetest: %v\n", err)
		return 1
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := drop(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "repocachetest: %v\n", err)
		}
	}()
	refs, err := refstore.Open(ctx, tmplURL)
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "repocachetest: migrate the template database: %v\n", err)
		return 1
	}
	refs.Close()
	u, err := url.Parse(tmplURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "repocachetest: %v\n", err)
		return 1
	}
	name := strings.TrimPrefix(u.Path, "/")
	templateDB.Store(&name)
	defer templateDB.Store(nil)
	r := &router{}
	installed.Store(r)
	defer installed.Store(nil)
	defer repolock.Use(r)()
	return run()
}

// Root makes a repo root for t whose repos live on a storage core of t's
// own (see the package's notes above Route), and returns it. The core
// starts when the test's server first touches a repo under the root, so a
// test that never does pays for no database.
func Root(t testing.TB) string {
	t.Helper()
	return newRouted(t).root
}

func newRouted(t testing.TB) *routed {
	t.Helper()
	r, tmpl := installed.Load(), templateDB.Load()
	if r == nil || tmpl == nil {
		t.Fatal("repocachetest: no router; call repocachetest.Route from the package's TestMain")
	}
	root := t.TempDir()
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	rt := &routed{root: root, real: real, dir: t.TempDir(), template: *tmpl, benches: map[string]*bench{}}
	r.add(rt)
	t.Cleanup(func() {
		r.remove(rt)
		for _, err := range rt.stop() {
			t.Errorf("repocachetest: %v", err)
		}
	})
	reviewdbtest.SameRepo(t, rt.workbenchOf)
	return rt
}

// get is the test's core, started on the first call: a database copied
// from the template, its refstore and the core over it, with its folders
// under rt.dir.
func (rt *routed) get() (*Core, error) {
	rt.once.Do(func() {
		c, err := rt.startCore()
		rt.coreErr = err
		if err == nil {
			rt.core.Store(c)
		}
	})
	return rt.core.Load(), rt.coreErr
}

func (rt *routed) startCore() (*Core, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dbURL, drop, err := pgtest.Create(ctx, rt.template)
	if err != nil {
		return nil, fmt.Errorf("repocachetest: %w", err)
	}
	rt.onStop(func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return drop(ctx)
	})
	u, err := url.Parse(dbURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("pool_max_conns", fmt.Sprint(testPoolConns))
	u.RawQuery = q.Encode()
	refs, err := refstore.Open(ctx, u.String())
	if err != nil {
		return nil, fmt.Errorf("repocachetest: open the test's truth: %w", err)
	}
	rt.onStop(func() error { refs.Close(); return nil })
	core, stop, err := start(refs, Options{}, rt.dir)
	if err != nil {
		return nil, err
	}
	rt.onStop(func() error { stop(); return nil })
	for _, hook := range []string{"pre-receive", "post-receive"} {
		if err := os.Remove(filepath.Join(core.HooksDir, hook)); err != nil {
			return nil, err
		}
	}
	return core, nil
}

// onStop adds f to what the test's end runs, last added first.
func (rt *routed) onStop(f func() error) {
	rt.mu.Lock()
	rt.stops = append(rt.stops, f)
	rt.mu.Unlock()
}

// stop closes the test's core, last started first, and returns its
// errors and those its syncs out kept.
func (rt *routed) stop() []error {
	// A use the server began before the test ended (a background job's
	// write, a request that outlived its deadline) still writes the cache
	// and the workbench, so the folders go only once it has ended.
	rt.mu.Lock()
	rt.ended = true
	rt.mu.Unlock()
	var left int
	for deadline := time.Now().Add(writeWait); ; time.Sleep(10 * time.Millisecond) {
		rt.mu.Lock()
		left = rt.busy
		rt.mu.Unlock()
		if left == 0 || time.Now().After(deadline) {
			break
		}
	}
	rt.mu.Lock()
	stops, errs := rt.stops, rt.errs
	if left > 0 {
		errs = append(errs, fmt.Errorf("%d uses of the test's core (writes, reads) did not end within %s of the test", left, writeWait))
	}
	rt.stops = nil
	rt.mu.Unlock()
	for i := len(stops) - 1; i >= 0; i-- {
		if err := stops[i](); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// started is the test's core when it has started; nil otherwise.
func (rt *routed) started() *Core { return rt.core.Load() }

// router is repolock's backend under Route: each call goes to the core of
// the test whose root holds the repo's folder (Repo.Bare).
type router struct {
	mu    sync.RWMutex
	roots []*routed
}

var (
	_ repolock.HookLocker = (*router)(nil)
	_ repolock.Maker      = (*router)(nil)
	_ repolock.Keeper     = (*router)(nil)
	_ repolock.Reader     = (*router)(nil)
	_ repolock.Versioned  = (*router)(nil)
	_ repolock.Recent     = (*router)(nil)
	_ repolock.Primer     = (*router)(nil)
)

func (r *router) add(rt *routed) {
	r.mu.Lock()
	r.roots = append(r.roots, rt)
	r.mu.Unlock()
}

func (r *router) remove(rt *routed) {
	r.mu.Lock()
	r.roots = slices.DeleteFunc(r.roots, func(x *routed) bool { return x == rt })
	r.mu.Unlock()
}

// find is the test whose root holds repo's folder, and its core, which
// it starts if need be. The folder may be the repo's workbench or its
// cache in that core (a caller inside a write names the write's folder);
// the repo find returns names the workbench either way.
//
// It counts a use of the test's core, which the caller ends (rt.done)
// when the call does, or for a write or a read view when it ends: the
// test's end waits for its uses before it removes the core's folders.
func (r *router) find(repo repolock.Repo) (*routed, *Core, repolock.Repo, error) {
	rt, repo, err := r.root(repo)
	if err != nil {
		return nil, nil, repo, err
	}
	if !rt.use() {
		return nil, nil, repo, fmt.Errorf("repocachetest: %s: its test has ended", repo.Bare)
	}
	c, err := rt.get()
	if err != nil {
		rt.done()
		return nil, nil, repo, err
	}
	return rt, c, repo, nil
}

// use counts one more use of the core; false once the test has ended.
func (rt *routed) use() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.ended {
		return false
	}
	rt.busy++
	return true
}

// done ends a use.
func (rt *routed) done() {
	rt.mu.Lock()
	rt.busy--
	rt.mu.Unlock()
}

// root is the test whose root, or whose core's cache root, holds repo's
// folder, and repo with its workbench as the folder.
func (r *router) root(repo repolock.Repo) (*routed, repolock.Repo, error) {
	if repo.Bare == "" {
		return nil, repo, fmt.Errorf("repocachetest: repo %s: a call to a test's core names the repo's folder (repolock.Repo.Bare)", repo.ID)
	}
	dir, err := filepath.Abs(repo.Bare)
	if err != nil {
		return nil, repo, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, rt := range r.roots {
		if under(dir, rt.root) || under(dir, rt.real) {
			return rt, repo, nil
		}
		if bench, ok := rt.workbenchOf(dir); ok {
			repo.Bare = bench
			return rt, repo, nil
		}
	}
	return nil, repo, fmt.Errorf("repocachetest: no test's core keeps %s: make the test's repo root with repocachetest.Root", repo.Bare)
}

// under reports whether dir is inside root.
func under(dir, root string) bool {
	return strings.HasPrefix(dir, root+string(filepath.Separator))
}

func (r *router) Acquire(ctx context.Context, repo repolock.Repo) (repolock.Write, error) {
	rt, c, repo, err := r.find(repo)
	if err != nil {
		return nil, err
	}
	if err := rt.syncIn(ctx, c, repo); err != nil {
		rt.done()
		return nil, err
	}
	w, err := c.Locker.Acquire(ctx, repo)
	if err != nil {
		rt.done()
		return nil, err
	}
	return &routedWrite{Write: w, rt: rt, repo: repo}, nil
}

// ForHook finds the write among every test's core: a token is one
// write's, whichever core made it.
func (r *router) ForHook(token, gitDir string) (repolock.Write, error) {
	r.mu.RLock()
	roots := slices.Clone(r.roots)
	r.mu.RUnlock()
	for _, rt := range roots {
		c := rt.started()
		if c == nil {
			continue
		}
		w, err := c.Locker.ForHook(token, gitDir)
		if !errors.Is(err, repolock.ErrNoWrite) {
			return w, err
		}
	}
	return nil, repolock.ErrNoWrite
}

func (r *router) OpenRead(ctx context.Context, repo repolock.Repo) (repolock.View, error) {
	rt, c, repo, err := r.find(repo)
	if err != nil {
		return nil, err
	}
	if err := rt.syncIn(ctx, c, repo); err != nil {
		rt.done()
		return nil, err
	}
	v, err := c.Locker.OpenRead(ctx, repo)
	if err != nil {
		rt.done()
		return nil, err
	}
	return &routedView{View: v, rt: rt}, nil
}

// Prime primes each test's repos on that test's core, after copying in
// the workbenches that changed, as the reads that follow will: a state
// read before a copy in would be older than the cache it checks. A repo
// no test keeps, or whose workbench cannot be copied in, is left to its
// read, which reports it.
func (r *router) Prime(ctx context.Context, repos []repolock.Repo) error {
	type group struct {
		c     *Core
		repos []repolock.Repo
	}
	groups := map[*routed]*group{}
	for _, repo := range repos {
		rt, c, repo, err := r.find(repo)
		if err != nil {
			continue
		}
		defer rt.done()
		if rt.syncIn(ctx, c, repo) != nil {
			continue
		}
		g := groups[rt]
		if g == nil {
			g = &group{c: c}
			groups[rt] = g
		}
		g.repos = append(g.repos, repo)
	}
	var errs []error
	for _, g := range groups {
		errs = append(errs, g.c.Locker.Prime(ctx, g.repos))
	}
	return errors.Join(errs...)
}

// routedView is a read view on a test's core, a use of it until Close.
type routedView struct {
	repolock.View
	rt   *routed
	once sync.Once
}

func (v *routedView) Close() {
	v.View.Close()
	v.once.Do(v.rt.done)
}

func (r *router) Exists(ctx context.Context, repo repolock.Repo) error {
	rt, c, repo, err := r.find(repo)
	if err != nil {
		return err
	}
	defer rt.done()
	if err := rt.syncIn(ctx, c, repo); err != nil {
		return err
	}
	return c.Locker.Exists(ctx, repo)
}

func (r *router) Bytes(ctx context.Context, repo repolock.Repo) (int64, error) {
	rt, c, repo, err := r.find(repo)
	if err != nil {
		return 0, err
	}
	defer rt.done()
	if err := rt.syncIn(ctx, c, repo); err != nil {
		return 0, err
	}
	n, err := c.Locker.Bytes(ctx, repo)
	if err != nil {
		return 0, err
	}
	return n + rt.padding(repo.ID), nil
}

// AddBytes makes the repo whose workbench is bare (under a Root) n bytes
// bigger in its test's truth, as its stored size is read
// (repolock.Bytes), without storing them: what a sparse file in the
// repo's folder did to the volume's measurement, for a test of the size
// gates that needs a repo of gigabytes.
func AddBytes(t testing.TB, bare string, n int64) {
	t.Helper()
	r := installed.Load()
	if r == nil {
		t.Fatal("repocachetest: no router; call repocachetest.Route from the package's TestMain")
	}
	rt, _, err := r.root(repolock.Repo{Bare: bare})
	if err != nil {
		t.Fatal(err)
	}
	id, ok := strings.CutSuffix(filepath.Base(bare), ".git")
	if !ok {
		t.Fatalf("repocachetest: %s is no repo's folder", bare)
	}
	rt.mu.Lock()
	if rt.pads == nil {
		rt.pads = map[string]int64{}
	}
	rt.pads[id] += n
	rt.mu.Unlock()
}

// Keeps reports whether the folder bare is under a test's Root, so its
// repo lives on that test's core.
func Keeps(bare string) bool {
	r := installed.Load()
	if r == nil {
		return false
	}
	_, _, err := r.root(repolock.Repo{Bare: bare})
	return err == nil
}

func (rt *routed) padding(id string) int64 {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.pads[id]
}

func (r *router) Version(ctx context.Context, repo repolock.Repo) (int64, bool, error) {
	rt, c, repo, err := r.find(repo)
	if err != nil {
		return 0, false, err
	}
	defer rt.done()
	if err := rt.syncIn(ctx, c, repo); err != nil {
		return 0, false, err
	}
	return c.Locker.Version(ctx, repo)
}

// Dir names the repo's cache in its test's core. It names a folder only,
// so it copies no workbench in.
func (r *router) Dir(repo repolock.Repo) (string, error) {
	rt, c, repo, err := r.find(repo)
	if err != nil {
		return "", err
	}
	defer rt.done()
	return c.Locker.Dir(repo)
}

// WorkDir is a fresh folder in the system's temporary folder: the router
// has no disk of its own, and its caller removes the folder.
func (r *router) WorkDir(kind string) (string, error) {
	return os.MkdirTemp("", "rct-"+kind+"-")
}

// RecentlyWritten dates nothing: the cores are many tests' and the
// order is only a preference (the review catch-up's).
func (r *router) RecentlyWritten(context.Context) ([]string, error) { return nil, nil }

// Remove deletes the repo in its test's truth and its workbench with it,
// as a delete on the volume removed the repo's folder.
func (r *router) Remove(ctx context.Context, repo repolock.Repo) error {
	rt, c, repo, err := r.find(repo)
	if err != nil {
		return err
	}
	defer rt.done()
	if err := rt.syncIn(ctx, c, repo); err != nil {
		return err
	}
	if err := c.Locker.Remove(ctx, repo); err != nil {
		return err
	}
	b := rt.bench(repo.ID)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fp = ""
	return os.RemoveAll(repo.Bare)
}

func (r *router) Create(ctx context.Context, repo repolock.Repo, defaultBranch string) error {
	rt, c, repo, err := r.find(repo)
	if err != nil {
		return err
	}
	defer rt.done()
	if err := rt.syncIn(ctx, c, repo); err != nil {
		return err
	}
	return c.Locker.Create(ctx, repo, defaultBranch)
}

func (r *router) Import(ctx context.Context, repo repolock.Repo, dir, defaultBranch string) error {
	rt, c, repo, err := r.find(repo)
	if err != nil {
		return err
	}
	defer rt.done()
	if err := rt.syncIn(ctx, c, repo); err != nil {
		return err
	}
	return c.Locker.Import(ctx, repo, dir, defaultBranch)
}

// routedWrite is a write on a test's core whose End copies the repo's
// refs out to its workbench first, while the write still holds the
// cache.
type routedWrite struct {
	repolock.Write
	rt   *routed
	repo repolock.Repo
	once sync.Once
}

func (w *routedWrite) End(ctx context.Context) error {
	first := false
	w.once.Do(func() {
		first = true
		w.rt.syncOut(w.repo, w.Dir())
	})
	err := w.Write.End(ctx)
	if first {
		w.rt.done()
	}
	return err
}

// routed is one test's root and core.
type routed struct {
	// root is the test's repo root; real is root with its symlinks
	// resolved (macOS's /var is one), as a cache's folder is named.
	root, real string
	// dir holds the core's folders; template is the database it copies.
	dir, template string

	once    sync.Once
	core    atomic.Pointer[Core]
	coreErr error

	mu      sync.Mutex
	benches map[string]*bench
	errs    []error
	stops   []func() error
	// busy counts the uses of the core under way (find); ended is set
	// when the test ends, and refuses new ones.
	busy  int
	ended bool
	// pads are the bytes AddBytes added to each repo's stored size.
	pads map[string]int64
}

// bench is what the router last saw of one repo's workbench.
type bench struct {
	mu sync.Mutex
	// fp is the workbench's refs as the router last left them
	// (fingerprint); "" when it has not looked.
	fp string
	// objects are the workbench's own objects the router has looked at:
	// its loose objects by id, and its packs by file name.
	objects map[string]bool
}

// danglingNew is the workbench's dangling objects (dangling) among those
// it gained since the last look, and none when it gained no object: only
// a fixture's new object can be one no copy took. The look skips the
// objects the workbench borrows from the cache, which the truth holds.
func (b *bench) danglingNew(ctx context.Context, dir string) []string {
	if b.objects == nil {
		b.objects = map[string]bool{}
	}
	fresh, packed := map[string]bool{}, false
	objects := filepath.Join(dir, "objects")
	fans, _ := os.ReadDir(objects)
	for _, fan := range fans {
		if !fan.IsDir() || len(fan.Name()) != 2 {
			continue
		}
		names, _ := os.ReadDir(filepath.Join(objects, fan.Name()))
		for _, n := range names {
			if oid := fan.Name() + n.Name(); !b.objects[oid] {
				b.objects[oid], fresh[oid] = true, true
			}
		}
	}
	packs, _ := os.ReadDir(filepath.Join(objects, "pack"))
	for _, p := range packs {
		if strings.HasSuffix(p.Name(), ".pack") && !b.objects[p.Name()] {
			b.objects[p.Name()], packed = true, true
		}
	}
	if len(fresh) == 0 && !packed {
		return nil
	}
	var keep []string
	for _, oid := range dangling(ctx, dir) {
		// A new pack's objects are not named one by one: keep every
		// dangling one then.
		if packed || fresh[oid] {
			keep = append(keep, oid)
		}
	}
	return keep
}

func (rt *routed) bench(id string) *bench {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	b := rt.benches[id]
	if b == nil {
		b = &bench{}
		rt.benches[id] = b
	}
	return b
}

// fail keeps err for the test's end, where it fails the test: a sync out
// runs inside the server's write, which has no test to fail.
func (rt *routed) fail(err error) {
	rt.mu.Lock()
	rt.errs = append(rt.errs, err)
	rt.mu.Unlock()
}

// workbenchOf maps a cache in the test's core to its repo's workbench, for
// the review data's key (reviewdbtest.SameRepo).
func (rt *routed) workbenchOf(dir string) (string, bool) {
	c := rt.started()
	if c == nil || filepath.Dir(dir) != c.realRoot {
		return "", false
	}
	id, ok := strings.CutSuffix(filepath.Base(dir), ".git")
	if !ok || len(id) < 2 {
		return "", false
	}
	return filepath.Join(rt.root, "@id", id[len(id)-2:], id+".git"), true
}

// syncIn copies repo's workbench into the truth when its refs or objects
// changed since the router last left it: a fixture made the repo there,
// or changed it. A missing workbench copies nothing.
func (rt *routed) syncIn(ctx context.Context, c *Core, repo repolock.Repo) error {
	b := rt.bench(repo.ID)
	b.mu.Lock()
	defer b.mu.Unlock()
	fp, ok := fingerprint(repo.Bare)
	if !ok || fp == b.fp {
		return nil
	}
	v, err := repocache.ReadFolder(ctx, repo.Bare)
	if err != nil {
		return fmt.Errorf("repocachetest: read the workbench %s: %w", repo.Bare, err)
	}
	// Objects no ref reaches (a fixture's commit that only a review
	// record names) were readable on the volume, as they are in a
	// production cache, which holds every pack a write stored: they go in
	// under refs of their own, which the copy after takes away again.
	if keep := b.danglingNew(ctx, repo.Bare); len(keep) > 0 {
		kept := repocache.Folder{Refs: maps.Clone(v.Refs), Head: v.Head}
		for _, oid := range keep {
			kept.Refs[keepPrefix+oid] = oid
		}
		if _, err := c.Manager.Copy(ctx, repo.ID, repo.Bare, kept, repocache.CopyOptions{}); err != nil && !errors.Is(err, refstore.ErrRepoDeleted) {
			return fmt.Errorf("repocachetest: copy the workbench %s's loose objects into the truth: %w", repo.Bare, err)
		}
	}
	if _, err := c.Manager.Copy(ctx, repo.ID, repo.Bare, v, repocache.CopyOptions{}); err != nil {
		if errors.Is(err, refstore.ErrRepoDeleted) {
			// The server deleted it; a folder left behind is not the repo.
			b.fp = fp
			return nil
		}
		return fmt.Errorf("repocachetest: copy the workbench %s into the truth: %w", repo.Bare, err)
	}
	c.mu.Lock()
	c.stored[repo.ID] = true
	c.mu.Unlock()
	b.fp = fp
	return nil
}

// keepPrefix names the refs that carry a workbench's unreachable objects
// into the truth for the length of one copy.
const keepPrefix = "refs/repocachetest/keep/"

// dangling is the objects of the bare repo at dir that no ref and no
// other object reaches (git fsck --dangling): the tips of what a copy by
// its refs alone would leave out.
func dangling(ctx context.Context, dir string) []string {
	out, _ := gitcmd.Command(ctx, gitcmd.Options{GitDir: dir}, "fsck", "--dangling", "--connectivity-only", "--no-reflogs", "--no-progress").Output()
	var oids []string
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 3 && f[0] == "dangling" {
			oids = append(oids, f[2])
		}
	}
	return oids
}

// syncOut makes repo's workbench hold its cache's refs and HEAD, and see
// the cache's objects, so the folder reads as the repo the server wrote.
func (rt *routed) syncOut(repo repolock.Repo, cache string) {
	b := rt.bench(repo.ID)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := mirror(repo.Bare, cache); err != nil {
		rt.fail(fmt.Errorf("copy %s out to its workbench: %w", repo.ID, err))
		return
	}
	b.fp, _ = fingerprint(repo.Bare)
}

// benchConfig is a workbench's git config: a plain bare repo, with none of
// the cache's settings, so a fixture's git there runs no hook.
const benchConfig = "[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = true\n"

// mirror makes the bare repo at bench (made if missing) hold the refs and
// HEAD of the bare repo at src, and borrow src's objects.
func mirror(bench, src string) error {
	if _, err := os.Stat(filepath.Join(bench, "HEAD")); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Join(bench, "objects", "info"), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(bench, "config"), []byte(benchConfig), 0o644); err != nil {
			return err
		}
	}
	if err := borrowObjects(bench, filepath.Join(src, "objects")); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(bench, "refs")); err != nil {
		return err
	}
	if err := copyTree(filepath.Join(src, "refs"), filepath.Join(bench, "refs")); err != nil {
		return err
	}
	if err := copyFile(filepath.Join(src, "packed-refs"), filepath.Join(bench, "packed-refs")); errors.Is(err, fs.ErrNotExist) {
		if err := os.Remove(filepath.Join(bench, "packed-refs")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	} else if err != nil {
		return err
	}
	return copyFile(filepath.Join(src, "HEAD"), filepath.Join(bench, "HEAD"))
}

// borrowObjects lists objects in bench's alternates file once.
func borrowObjects(bench, objects string) error {
	path := filepath.Join(bench, "objects", "info", "alternates")
	have, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if slices.Contains(strings.Split(string(have), "\n"), objects) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(have, []byte(objects+"\n")...), 0o644)
}

// copyTree copies the files of the folder src to dst, which it makes.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		if strings.HasSuffix(p, ".lock") {
			return nil
		}
		return copyFile(p, out)
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// fingerprint names the state of the bare repo at dir (HEAD, packed-refs,
// every file under refs/ and every object folder, each by name, size,
// change time and inode), so two equal fingerprints mean no ref changed
// and no object came between them. ok is false when dir holds no repo.
func fingerprint(dir string) (fp string, ok bool) {
	var b strings.Builder
	stamp := func(name string, info fs.FileInfo) {
		var ino uint64
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			ino = uint64(st.Ino)
		}
		fmt.Fprintf(&b, "%s %d %d %d\n", name, info.Size(), info.ModTime().UnixNano(), ino)
	}
	head, err := os.Stat(filepath.Join(dir, "HEAD"))
	if err != nil {
		return "", false
	}
	stamp("HEAD", head)
	if info, err := os.Stat(filepath.Join(dir, "packed-refs")); err == nil {
		stamp("packed-refs", info)
	}
	// The object folders too: a fixture may write objects that only a
	// review record names, and no ref.
	if entries, err := os.ReadDir(filepath.Join(dir, "objects")); err == nil {
		for _, e := range entries {
			if info, err := e.Info(); err == nil && e.IsDir() {
				stamp("objects/"+e.Name(), info)
			}
		}
	}
	_ = filepath.WalkDir(filepath.Join(dir, "refs"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			stamp(p, info)
		}
		return nil
	})
	return b.String(), true
}
