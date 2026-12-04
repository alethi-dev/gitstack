package repocache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

// Eviction under pressure: a fill that would take the caches past the
// budget evicts idle caches first, and never one in use.
func TestEvictionUnderPressureSparesCachesInUse(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var repos []string
	for range 3 {
		wr := e.writer(t)
		wr.set("refs/heads/main")
		repos = append(repos, wr.repo)
	}
	held, idle, third := repos[0], repos[1], repos[2]
	ctx := context.Background()
	// A budget the first two fills fit in, by their packs, and the third
	// does not.
	budget := packBytes(t, e, held) + packBytes(t, e, idle)
	b := e.server(t, "b", serverOpts{budget: budget})

	h, err := b.m.Open(ctx, held)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if _, err := b.m.Sync(ctx, idle); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dirOf(b, held)); err != nil {
		t.Fatalf("the idle repo's fill evicted the cache in use: %v", err)
	}
	h3, err := b.m.Open(ctx, third)
	if err != nil {
		t.Fatal(err)
	}
	defer h3.Close()
	if _, err := os.Stat(dirOf(b, idle)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the third fill left the idle cache: %v", err)
	}
	for _, repo := range []string{held, third} {
		if _, err := os.Stat(filepath.Join(dirOf(b, repo), "objects")); err != nil {
			t.Fatalf("%s lost its cache: %v", repo, err)
		}
	}
	st := b.m.CacheStats()
	if st.Evictions != 1 || st.EvictedBytes == 0 || st.Budget != budget || st.Repos != 2 || st.Bytes == 0 {
		t.Fatalf("stats after the pressure eviction: %+v", st)
	}
	if !strings.Contains(b.log.String(), "a fill takes the caches past their budget") {
		t.Fatalf("a fill left over the budget was not logged:\n%s", b.log.String())
	}
	// The evicted repo refills from the truth on its next read.
	h3.Close()
	if res := sync1(t, b, idle); !res.Full {
		t.Fatalf("the evicted repo's next sync: %+v", res)
	}
	e.wantMatch(t, idle, dirOf(b, idle))
}

// packBytes is the bytes of repo's live packs in the truth: what a cold
// fill of it downloads.
func packBytes(t *testing.T, e *env, repo string) int64 {
	t.Helper()
	n, err := e.refs.PackBytes(context.Background(), repo)
	if err != nil || n == 0 {
		t.Fatalf("pack bytes of %s: %d, %v", repo, n, err)
	}
	return n
}

// A fill bigger than the whole budget evicts nothing: emptying the disk
// of every idle cache would not make it fit.
func TestMakeRoomEvictsNothingForAFillBiggerThanTheBudget(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	other := e.writer(t)
	other.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{budget: 1})
	sync1(t, b, wr.repo)
	sync1(t, b, other.repo)
	if _, err := os.Stat(dirOf(b, wr.repo)); err != nil {
		t.Fatalf("a fill bigger than the budget evicted an idle cache: %v", err)
	}
	if st := b.m.CacheStats(); st.Evictions != 0 || b.m.passes.Load() != 0 {
		t.Fatalf("stats %+v, %d passes; want no eviction and no walk", st, b.m.passes.Load())
	}
	if !strings.Contains(b.log.String(), "a fill is bigger than the whole cache budget") {
		t.Fatalf("the fill was not logged:\n%s", b.log.String())
	}
}

// After a fill's pass found every other cache in use and stayed over its
// target, later fills skip the walk while the caches stay over the
// budget; EvictJob's pass clears that, and fills walk again.
func TestMakeRoomSkipsTheWalkWhileStuck(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var repos []string
	for range 4 {
		wr := e.writer(t)
		wr.set("refs/heads/main")
		repos = append(repos, wr.repo)
	}
	held, idle, next, last := repos[0], repos[1], repos[2], repos[3]
	ctx := context.Background()
	b := e.server(t, "b", serverOpts{budget: packBytes(t, e, idle) + 1})

	h, err := b.m.Open(ctx, held)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	// The held cache is in use, so this fill's pass cannot get under.
	sync1(t, b, idle)
	if b.m.passes.Load() != 1 || !b.m.stuck.Load() {
		t.Fatalf("after the first pressure: %d passes, stuck %v", b.m.passes.Load(), b.m.stuck.Load())
	}
	// Stuck and over the budget: the next fill does not walk, and the
	// idle cache stays for the job.
	sync1(t, b, next)
	if b.m.passes.Load() != 1 {
		t.Fatalf("a fill walked the caches while stuck: %d passes", b.m.passes.Load())
	}
	if _, err := os.Stat(dirOf(b, idle)); err != nil {
		t.Fatalf("a stuck fill evicted: %v", err)
	}
	// The job's pass evicts the idle caches and clears it.
	evicted, err := b.m.Evict(ctx)
	if err != nil || len(evicted) != 2 || b.m.stuck.Load() {
		t.Fatalf("the job's pass: %v, %v, stuck %v", evicted, err, b.m.stuck.Load())
	}
	sync1(t, b, last)
	if b.m.passes.Load() != 3 {
		t.Fatalf("after the job's pass a fill did not walk: %d passes", b.m.passes.Load())
	}
}

// Under a budget that fits every cache, nothing is evicted, by a fill or
// a pass, and the pass measures the caches for the stats.
func TestEvictionWithinBudget(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	other := e.writer(t)
	other.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{budget: 1 << 30})
	sync1(t, b, wr.repo)
	sync1(t, b, other.repo)
	// Measured before the pass, which counts the caches before it
	// writes their commit-graphs.
	want, err := dirBytes(dirOf(b, wr.repo))
	if err != nil {
		t.Fatal(err)
	}
	n, _ := dirBytes(dirOf(b, other.repo))
	evicted, err := b.m.Evict(context.Background())
	if err != nil || len(evicted) != 0 {
		t.Fatalf("Evict within the budget = %v, %v", evicted, err)
	}
	if st := b.m.CacheStats(); st.Bytes != want+n || st.Repos != 2 || st.Evictions != 0 {
		t.Fatalf("stats %+v, want %d bytes in 2 repos", st, want+n)
	}
}

// A cache filled from nothing counts as a cold fill; one a request ran,
// not a background job, also counts as a request's. A warm sync and an
// incremental one count as neither.
func TestColdFillsAreCountedAndTheRequestsAmongThem(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	byJob := e.writer(t)
	byJob.set("refs/heads/main")
	byRequest := e.writer(t)
	byRequest.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})

	done := make(chan error, 1)
	jobs.NewLocal().Start(t.Context(), jobs.Job{Name: "warm", Scope: jobs.PerServer, Run: func(ctx context.Context) {
		_, err := b.m.Sync(ctx, byJob.repo)
		done <- err
	}})
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the job's fill did not run")
	}
	sync1(t, b, byRequest.repo)
	sync1(t, b, byRequest.repo) // warm
	byRequest.set("refs/heads/topic")
	sync1(t, b, byRequest.repo) // incremental
	if st := b.m.CacheStats(); st.ColdFills != 2 || st.RequestColdFills != 1 {
		t.Fatalf("cold fills %d, by requests %d; want 2 and 1", st.ColdFills, st.RequestColdFills)
	}
}

// A folder that goes while a pass runs (a Drop, a purge, another pass)
// is passed over, not an error that stops the pass: the cache is
// forgotten, and its next use fills it afresh.
func TestEvictPassesOverAVanishedFolder(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{budget: 1})
	sync1(t, b, wr.repo)
	// The folder is gone, but the manager still has the cache.
	if err := os.RemoveAll(dirOf(b, wr.repo)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := b.m.detach(wr.repo); ok || err != nil {
		t.Fatalf("detach of a vanished folder = %v, %v", ok, err)
	}
	if n, _ := b.m.InUse(wr.repo); n != 0 {
		t.Fatal("the vanished cache is still known")
	}
	// It refills on its next use, and a pass evicts it as any other.
	if res := sync1(t, b, wr.repo); !res.Full {
		t.Fatalf("the sync after the folder went: %+v", res)
	}
	evicted, err := b.m.Evict(context.Background())
	if err != nil || len(evicted) != 1 {
		t.Fatalf("Evict = %v, %v", evicted, err)
	}
}

// The race of eviction against writes and reads on one server: a pass
// running flat out (with the scratch sweep, at no age), evicting every
// idle cache, and fills making room under a budget of about two caches,
// while writes and reads run on four repos. No write or read ever
// loses its folder: each finds it whole for its whole run, every write
// commits, and the truth holds every write's commit.
func TestEvictionRacesWritesAndReads(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var repos []string
	for range 4 {
		wr := e.writer(t)
		wr.set("refs/heads/main")
		repos = append(repos, wr.repo)
	}
	ctx := context.Background()
	// The budget holds about two caches, so fills make room for
	// themselves (and find the caches stuck) while the pass below
	// evicts every idle cache flat out.
	probe := e.server(t, "probe", serverOpts{})
	sync1(t, probe, repos[0])
	one, err := dirBytes(dirOf(probe, repos[0]))
	if err != nil {
		t.Fatal(err)
	}
	b := e.server(t, "b", serverOpts{budget: 2 * one})
	l := NewLocker(b.m)

	stop := make(chan struct{})
	var loops atomic.Int64
	var passes sync.WaitGroup
	passes.Add(1)
	go func() {
		defer passes.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			loops.Add(1)
			if _, err := b.m.evictTo(ctx, 0, ""); err != nil {
				t.Error(err)
				return
			}
			b.m.SweepScratch(ctx, time.Now(), 0)
		}
	}()

	whole := func(dir string) error {
		if r := finish(t, gitAt(dir, "fsck", "--connectivity-only", "--no-dangling", "--no-progress"), ""); r.code != 0 {
			return fmt.Errorf("fsck: %s", r.err)
		}
		return nil
	}
	var wrote sync.Map // repo -> the last commit written
	var work sync.WaitGroup
	for i, repo := range repos {
		work.Add(2)
		go func() {
			defer work.Done()
			for n := range 6 {
				wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				w, err := b.m.BeginWrite(wctx, repo, WriteOptions{})
				cancel()
				if err != nil {
					t.Errorf("repo %d, write %d: begin: %v", i, n, err)
					return
				}
				c, err := raceCommit(w, fmt.Sprintf("w%d-%d", i, n))
				if err == nil {
					err = whole(w.Dir())
				}
				if eerr := w.End(ctx); err == nil {
					err = eerr
				}
				if err != nil {
					t.Errorf("repo %d, write %d: %v", i, n, err)
					return
				}
				wrote.Store(repo, c)
			}
		}()
		go func() {
			defer work.Done()
			for n := range 6 {
				v, err := l.OpenRead(ctx, repolock.Repo{ID: repo})
				if err != nil {
					t.Errorf("repo %d, read %d: %v", i, n, err)
					return
				}
				err = whole(v.Dir())
				v.Close()
				if err != nil {
					t.Errorf("repo %d, read %d: the folder is not whole under the read: %v", i, n, err)
					return
				}
			}
		}()
	}
	work.Wait()
	close(stop)
	passes.Wait()
	if b.m.CacheStats().Evictions == 0 {
		t.Error("no eviction ran between the writes and reads")
	}
	if b.m.passes.Load() == loops.Load() {
		t.Error("no fill made room for itself between the writes and reads")
	}
	for _, repo := range repos {
		c, ok := wrote.Load(repo)
		if !ok {
			continue
		}
		if got, _ := e.truth(t, repo); got["refs/heads/main"] != c.(string) {
			t.Errorf("%s: the truth's main is %s, the last write committed %s", repo, got["refs/heads/main"], c)
		}
	}
}

// raceCommit writes a commit on main in w's cache under w, safe to call
// off the test's goroutine.
func raceCommit(w *Write, name string) (string, error) {
	ctx := context.Background()
	dir := w.Dir()
	git := func(cctx context.Context, stdin string, args ...string) (string, error) {
		cmd := gitcmd.Command(cctx, gitcmd.Options{GitDir: dir, Env: ident}, args...)
		cmd.Stdin = strings.NewReader(stdin)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("git %v: %v: %s", args, err, errb.String())
		}
		return strings.TrimSpace(out.String()), nil
	}
	old, err := git(ctx, "", "rev-parse", "refs/heads/main")
	if err != nil {
		return "", err
	}
	blob, err := git(ctx, name, "hash-object", "-w", "--stdin")
	if err != nil {
		return "", err
	}
	tree, err := git(ctx, "100644 blob "+blob+"\t"+name+"\n", "mktree")
	if err != nil {
		return "", err
	}
	c, err := git(ctx, "", "commit-tree", tree, "-p", old, "-m", name)
	if err != nil {
		return "", err
	}
	if _, err := git(w.Context(ctx), "", "update-ref", "refs/heads/main", c, old); err != nil {
		return "", w.Explain(ctx, err)
	}
	return c, nil
}
