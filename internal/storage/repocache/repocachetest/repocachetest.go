// Package repocachetest runs the storage core under another package's
// tests, as the server runs it: a refstore on the package's Postgres
// (pgtest), a bucket folder, a repocache.Manager whose hooks folder is
// the server's own (stubs.InstallLeaseStubs: one curl call per ref
// transaction to the commit step on a unix socket), and repocache.Locker
// installed as repolock's backend, so every repolock.Acquire takes the
// repo's write lease and runs git in its cache.
//
// A package that uses it makes its Postgres database in its TestMain
// (pgtest.Main, or reviewdbtest.Main, which calls it); the storage core's
// tables live beside the package's own.
//
// Install (Core.Use) swaps a process-wide backend, so a test that calls it
// must not be parallel: Go runs a package's parallel tests only after its
// sequential ones, so none of them sees the swap.
package repocachetest

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/hooks/stubs"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
	"github.com/oklog/ulid/v2"
)

// Options configures a Core.
type Options struct {
	// LeaseTTL is the write lease's TTL; zero is the default.
	LeaseTTL time.Duration
	// Replay and ReplayAfter are the manager's (repocache.Options).
	Replay      repocache.ReplayFunc
	ReplayAfter time.Duration
	// Root and Bucket, when set, are an earlier Core's cache root and
	// bucket folder: a server restarted on the same machine and truth.
	// The earlier Core must run no git any more (one manager per root).
	Root, Bucket string
	// Forget is the manager's (repocache.Options).
	Forget func()
}

// Core is one test's storage core.
type Core struct {
	Refs    *refstore.Store
	Objects objstore.Store
	// Bucket is the folder behind Objects.
	Bucket string
	// HooksDir is the hooks folder every write's git runs, whose
	// reference-transaction stub reaches the commit step.
	HooksDir string
	Manager  *repocache.Manager
	Locker   *repocache.Locker
	// Log holds the manager's log lines.
	Log *Buffer

	// root is the cache root as given; realRoot is it with its symlinks
	// resolved, as the Manager names its caches.
	root, realRoot string

	mu     sync.Mutex
	stored map[string]bool
}

var (
	storesMu sync.Mutex
	stores   = map[string]*refstore.Store{}
)

// store opens the refstore on url once per test binary: every Core of a
// package shares the package's database and its pool.
func store(t testing.TB, url string) *refstore.Store {
	t.Helper()
	storesMu.Lock()
	defer storesMu.Unlock()
	if s := stores[url]; s != nil {
		return s
	}
	s, err := refstore.Open(context.Background(), url)
	if err != nil {
		t.Fatalf("repocachetest: open the refstore: %v", err)
	}
	stores[url] = s
	return s
}

// New builds a storage core over the package's Postgres and a fresh
// bucket folder. It installs nothing: Use does.
func New(t testing.TB, opts Options) *Core {
	t.Helper()
	url := pgtest.URL(t)
	c, stop, err := start(store(t, url), opts, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	t.Cleanup(func() { pgtest.ForgetRepos(t, url, c.repos()) })
	return c
}

// start builds a core over refs, a truth the caller cleans up, with its
// bucket, hooks and caches in folders under dir unless opts names them.
// stop closes its commit step and removes its socket's folder; the caller
// removes dir. It needs no test, so a core can start when a test's server
// first touches a repo (Root).
func start(refs *refstore.Store, opts Options, dir string) (c *Core, stop func(), err error) {
	var stops []func()
	stop = func() {
		for i := len(stops) - 1; i >= 0; i-- {
			stops[i]()
		}
	}
	defer func() {
		if err != nil {
			stop()
		}
	}()
	sub := func(name string) (string, error) {
		p := filepath.Join(dir, name)
		return p, os.MkdirAll(p, 0o755)
	}
	bucket := opts.Bucket
	if bucket == "" {
		if bucket, err = sub("bucket"); err != nil {
			return nil, nil, err
		}
	}
	objs, err := objstore.NewDir(bucket)
	if err != nil {
		return nil, nil, err
	}
	// A unix socket path must stay short (104 bytes on macOS).
	sockDir, err := os.MkdirTemp("", "rct")
	if err != nil {
		return nil, nil, err
	}
	stops = append(stops, func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "s")
	// The server's own hooks folder (stubs.InstallLeaseStubs): one curl
	// call per ref transaction to the commit step on sock, and receive-
	// pack's pre-receive and post-receive, which reach the hook socket a
	// push's transport names.
	hooks, err := sub("hooks")
	if err != nil {
		return nil, nil, err
	}
	if err := stubs.InstallLeaseStubs(hooks, sock); err != nil {
		return nil, nil, err
	}
	logs := &Buffer{}
	root := opts.Root
	if root == "" {
		if root, err = sub("cache"); err != nil {
			return nil, nil, err
		}
	}
	m, err := repocache.New(context.Background(), repocache.Options{
		Root: root, Refs: refs, Objects: objs, Holder: "repocachetest-" + ulid.Make().String(),
		HooksDir: hooks, LeaseTTL: opts.LeaseTTL, Replay: opts.Replay, ReplayAfter: opts.ReplayAfter, Forget: opts.Forget,
		Logger: slog.New(slog.NewTextHandler(logs, nil)),
	})
	if err != nil {
		return nil, nil, err
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, nil, fmt.Errorf("repocachetest: the hook socket (run outside the Claude Code sandbox): %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("POST "+repocache.HookPath, repocache.NewCommitStep(m))
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	stops = append(stops, func() { srv.Close() })
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, nil, err
	}
	return &Core{Refs: refs, Objects: objs, Bucket: bucket, HooksDir: hooks, Manager: m, Locker: repocache.NewLocker(m), Log: logs,
		root: root, realRoot: real, stored: map[string]bool{}}, stop, nil
}

// repos is every repo this core stored or keeps a cache of: the repos
// whose rows the test's cleanup forgets, so the next test can make a repo
// of the same fixed id (repotest.ID) from nothing.
func (c *Core) repos() []string {
	c.mu.Lock()
	ids := make([]string, 0, len(c.stored))
	for id := range c.stored {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	entries, _ := os.ReadDir(c.root)
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".git"); ok && e.IsDir() {
			ids = append(ids, id)
		}
	}
	return ids
}

// Root is the cache root, for a Core that restarts on it (Options.Root).
func (c *Core) Root() string { return c.root }

// CacheDir is repoID's cache folder: where its writes run git (their
// Dir), and so the bare path a test reads the repo's review data by, since
// the tests' review data is keyed by it (reviewdbtest).
func (c *Core) CacheDir(repoID string) string { return filepath.Join(c.root, repoID+".git") }

// Use installs c's Locker as repolock's backend until the test ends. The
// test must not be parallel (see the package comment).
func (c *Core) Use(t testing.TB) {
	t.Helper()
	t.Cleanup(repolock.Use(c.Locker))
}

// Store copies the bare repo at bare into the truth as repoID, as an
// import does (Manager.Copy): its refs, HEAD's branch and the objects they
// reach.
func (c *Core) Store(t testing.TB, repoID, bare string) {
	t.Helper()
	ctx := context.Background()
	v, err := repocache.ReadFolder(ctx, bare)
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.stored[repoID] = true
	c.mu.Unlock()
	if _, err := c.Manager.Copy(ctx, repoID, bare, v, repocache.CopyOptions{}); err != nil {
		t.Fatalf("repocachetest: store %s: %v", repoID, err)
	}
}

// store is the store repoID is on: its own id unless a history rewrite
// moved it.
func (c *Core) store(t testing.TB, repoID string) string {
	t.Helper()
	id, err := c.Refs.StoreOf(context.Background(), repoID)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Dir syncs repoID's cache to the truth, as a read does, and returns its
// folder: where a test reads what the server's operations wrote. The
// cache stays current while only this core writes the repo, so a test may
// keep reading the folder after the next write. It must never write
// there itself: Git and Pull write through the commit step.
func (c *Core) Dir(t testing.TB, repoID string) string {
	t.Helper()
	h, err := c.Manager.Open(context.Background(), c.store(t, repoID))
	if err != nil {
		t.Fatalf("repocachetest: sync %s for a read: %v", repoID, err)
	}
	defer h.Close()
	return h.Dir()
}

// Git runs git with args in repoID's cache under a write of its own, as
// the server's operations do, so its ref changes reach the truth through
// the commit step, and returns its trimmed output. env is added to git's
// environment (an author for commit-tree, say). For a fixture change
// mid-test, where a volume test wrote the repo's folder directly.
func (c *Core) Git(t testing.TB, repoID string, env []string, args ...string) string {
	t.Helper()
	return c.GitIn(t, repoID, env, "", args...)
}

// GitIn is Git with stdin.
func (c *Core) GitIn(t testing.TB, repoID string, env []string, stdin string, args ...string) string {
	t.Helper()
	ctx := context.Background()
	w, err := c.Manager.BeginWrite(ctx, c.store(t, repoID), repocache.WriteOptions{})
	if err != nil {
		t.Fatalf("repocachetest: write %s: %v", repoID, err)
	}
	cmd := gitcmd.Command(w.Context(ctx), gitcmd.Options{GitDir: w.Dir(), Env: env}, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if eerr := w.End(ctx); eerr != nil && err == nil {
		err = eerr
	}
	if err != nil {
		t.Fatalf("repocachetest: git %v in %s: %v\n%s", args, repoID, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Pull fetches refspecs from the folder at bare into repoID under a write
// of its own: its objects go to the bucket and its refs to the truth
// through the commit step. A test keeps building its fixture with plain
// git in a folder of its own (the folder Store copied) and sends each
// change on with Pull.
func (c *Core) Pull(t testing.TB, repoID, bare string, refspecs ...string) {
	t.Helper()
	c.Git(t, repoID, nil, append([]string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", bare}, refspecs...)...)
}

// Truth is every live ref row of repoID, as name -> target.
func (c *Core) Truth(t testing.TB, repoID string) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, _, err := c.Refs.LiveRefs(ctx, c.store(t, repoID))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.Name] = r.Target
	}
	return out
}

// Whole fails the test unless repoID, rebuilt from the bucket and Postgres
// alone, passes the integrity check: every ref's object is stored with
// everything it reaches.
func (c *Core) Whole(t testing.TB, repoID string) {
	t.Helper()
	if _, err := repocache.CheckIntegrity(context.Background(), c.Refs, c.Objects, c.store(t, repoID), t.TempDir()); err != nil {
		t.Fatalf("repocachetest: the truth of %s is not whole: %v", repoID, err)
	}
}

// Buffer is a log sink safe for the logger's concurrent writes.
type Buffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *Buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *Buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}
