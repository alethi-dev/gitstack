package repocache

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
	"github.com/alethi-dev/gitstack/internal/tally"
	"github.com/alethi-dev/gitstack/internal/tally/tallytest"
)

// The freshness rule's sharing, through real syncs. Read A's sync is
// held right after it read the repo's state; then the truth moves, and
// reads B, C and D arrive and wait. A's sync began before they arrived,
// so it serves none of them: the first of them to get the cache syncs
// itself and sees the move, and that sync, begun after the others
// arrived, serves them. Two version checks for four reads.
//
// A, B, C and D share one cache folder, and a sync moves its refs in
// place: a read sees the refs as of its sync or later, never earlier.
// So B, C and D, once they have arrived, wait until A has read main
// before they go on. Otherwise the sync that serves them could move main
// before A's git runs, and A would see the move although its own sync
// was served by the state it read before it.
func TestReadsShareASyncThatBeganAfterThem(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	first := wr.set("refs/heads/main")["refs/heads/main"]
	b := e.server(t, "b", serverOpts{})
	openRead(t, b, wr.repo).Close()

	var (
		mu      sync.Mutex
		checks  int
		entered = make(chan struct{})
		release = make(chan struct{})
	)
	b.m.afterState = func(repo string) {
		if repo != wr.repo {
			return
		}
		mu.Lock()
		checks++
		n := checks
		mu.Unlock()
		if n == 1 {
			close(entered)
			<-release
		}
	}
	read := func(out *string, done *sync.WaitGroup) {
		defer done.Done()
		v, err := NewLocker(b.m).OpenRead(context.Background(), repolock.Repo{ID: wr.repo})
		if err != nil {
			t.Error(err)
			return
		}
		defer v.Close()
		r := finish(t, gitAt(v.Dir(), "rev-parse", "refs/heads/main"), "")
		*out = strings.TrimSpace(r.out)
	}

	var a string
	var aDone sync.WaitGroup
	aDone.Add(1)
	go read(&a, &aDone)
	<-entered
	moved := e.moveMain(t, wr.s, wr.repo, "second")
	// B, C and D each say so once they have arrived (noted their arrival
	// time); A's sync is released only after all three have. They then
	// wait until A has read main.
	got := make([]string, 3)
	var arrived, others sync.WaitGroup
	aRead := make(chan struct{})
	arrived.Add(len(got))
	b.m.afterArrive = func(repo string) {
		if repo == wr.repo {
			arrived.Done()
			<-aRead
		}
	}
	for i := range got {
		others.Add(1)
		go read(&got[i], &others)
	}
	arrived.Wait()
	close(release)
	aDone.Wait()
	close(aRead)
	others.Wait()

	if a != first {
		t.Errorf("read A saw main %s, want %s from before the move", a, first)
	}
	for i, g := range got {
		if g != moved {
			t.Errorf("read %d, arrived after A's sync began, saw main %s, want %s", i, g, moved)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if checks != 2 {
		t.Errorf("%d version checks for four reads, want 2", checks)
	}
}

// The reads of one request share one check of the truth: three reads in
// a request (a context with a request memo) ask for the repo's state
// once, and a write another server commits meanwhile shows from the next
// request on. A cache marked stale syncs whatever the request, and
// outside a request every read checks, as before.
func TestARequestsReadsShareOneCheck(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	first := wr.set("refs/heads/main")["refs/heads/main"]
	b := e.server(t, "b", serverOpts{})
	var (
		mu     sync.Mutex
		checks int
	)
	b.m.afterState = func(repo string) {
		if repo == wr.repo {
			mu.Lock()
			checks++
			mu.Unlock()
		}
	}
	counted := func() int {
		mu.Lock()
		defer mu.Unlock()
		n := checks
		checks = 0
		return n
	}
	main := func(ctx context.Context) string {
		v, err := NewLocker(b.m).OpenRead(ctx, repolock.Repo{ID: wr.repo})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Close()
		return strings.TrimSpace(finish(t, gitAt(v.Dir(), "rev-parse", "refs/heads/main"), "").out)
	}

	req := reqmemo.With(context.Background())
	if got := main(req); got != first {
		t.Fatalf("the request's first read saw main %s, want %s", got, first)
	}
	moved := e.moveMain(t, wr.s, wr.repo, "second")
	for range 2 {
		if got := main(req); got != first {
			t.Fatalf("a later read of the request saw main %s, want %s as its first read did", got, first)
		}
	}
	if n := counted(); n != 1 {
		t.Fatalf("three reads of one request checked the truth %d times, want once", n)
	}
	if err := b.m.MarkStale(wr.repo); err != nil {
		t.Fatal(err)
	}
	if got := main(req); got != moved {
		t.Fatalf("a read of a stale cache saw main %s, want %s", got, moved)
	}
	if n := counted(); n != 1 {
		t.Fatalf("a read of a stale cache checked the truth %d times, want once", n)
	}

	next := reqmemo.With(context.Background())
	main(next)
	main(next)
	if n := counted(); n != 1 {
		t.Fatalf("a new request's two reads checked the truth %d times, want once", n)
	}
	main(context.Background())
	main(context.Background())
	if n := counted(); n != 2 {
		t.Fatalf("two reads outside a request checked the truth %d times, want twice", n)
	}
}

// A request's admission (Locker.Exists) and its first read share one
// read of the repo's state: the read's sync takes the admission's. It
// still sees what another server committed before the request began, and
// the admission makes no cache. Outside a request the read checks again.
func TestAdmissionAndTheFirstReadShareOneStateRead(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	l := NewLocker(b.m)
	repo := repolock.Repo{ID: wr.repo}

	// No cache on b yet: the admission reads the truth and makes none.
	if err := l.Exists(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	b.m.mu.Lock()
	_, made := b.m.caches[wr.repo]
	b.m.mu.Unlock()
	if made {
		t.Fatal("the admission made a cache")
	}
	openRead(t, b, wr.repo).Close()

	moved := e.moveMain(t, wr.s, wr.repo, "second")
	read := func(ctx context.Context) (main string, trips int64) {
		t.Helper()
		ctx, totals := tally.With(ctx)
		if err := l.Exists(ctx, repo); err != nil {
			t.Fatal(err)
		}
		v, err := l.OpenRead(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		defer v.Close()
		trips = totals.Count(tally.Postgres)
		return strings.TrimSpace(finish(t, gitAt(v.Dir(), "rev-parse", "refs/heads/main"), "").out), trips
	}
	if main, _ := read(reqmemo.With(context.Background())); main != moved {
		t.Fatalf("the request's read saw main %s, want %s", main, moved)
	}
	if _, trips := read(reqmemo.With(context.Background())); trips != 1 {
		t.Errorf("an admission and a read of a current cache made %d round trips, want 1", trips)
	}
	if _, trips := read(context.Background()); trips != 2 {
		t.Errorf("outside a request an admission and a read made %d round trips, want 2", trips)
	}
}

// A cache that syncs in full whatever the truth's version (a cold one, a
// stale one) reads the repo's state once: its snapshot's read is the
// version check. A cache that is behind reads it twice, the check and
// the snapshot, since only the check can say it is behind.
func TestAFullSyncReadsTheStateOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	first := wr.set("refs/heads/main")["refs/heads/main"]
	b := e.server(t, "b", serverOpts{})
	check := func(what, want string) {
		t.Helper()
		ctx, totals := tallytest.Strict(context.Background())
		if _, err := b.m.Sync(ctx, wr.repo); err != nil {
			t.Fatal(err)
		}
		tallytest.NoRepeats(t, what, totals)
		if got := mainIn(t, dirOf(b, wr.repo)); got != want {
			t.Errorf("%s: main is %s, want %s", what, got, want)
		}
	}
	check("a cold cache's sync", first)
	moved := e.moveMain(t, wr.s, wr.repo, "second")
	if err := b.m.MarkStale(wr.repo); err != nil {
		t.Fatal(err)
	}
	check("a stale cache's sync", moved)
}

// A page that reads many repos (the dashboard, the queue's badge) checks
// them in one read of their states: Prime, in a request, reads every
// repo's state at once, and each repo's first read of the request takes
// it in place of its own. The reads still see what another server
// committed before the request began, a repo deleted since is refused as
// before, a second Prime of the request reads nothing for the repos it
// already checked nor for a single repo, and outside a request Prime
// reads nothing at all.
func TestARequestsPrimeChecksManyReposInOneRead(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	repos := []*writer{wr, {t: t, s: wr.s, repo: e.newRepo(t)}, {t: t, s: wr.s, repo: e.newRepo(t)}}
	mains := make([]string, len(repos))
	keys := make([]repolock.Repo, len(repos))
	for i, r := range repos {
		mains[i] = r.set("refs/heads/main")["refs/heads/main"]
		keys[i] = repolock.Repo{ID: r.repo}
	}
	b := e.server(t, "b", serverOpts{})
	l := NewLocker(b.m)
	for _, r := range repos {
		openRead(t, b, r.repo).Close()
	}
	main := func(ctx context.Context, repo string) string {
		t.Helper()
		v, err := l.OpenRead(ctx, repolock.Repo{ID: repo})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Close()
		return strings.TrimSpace(finish(t, gitAt(v.Dir(), "rev-parse", "refs/heads/main"), "").out)
	}

	ctx, totals := tallytest.Strict(reqmemo.With(context.Background()))
	if err := l.Prime(ctx, keys); err != nil {
		t.Fatal(err)
	}
	for i, r := range repos {
		if got := main(ctx, r.repo); got != mains[i] {
			t.Errorf("repo %d: main %s, want %s", i, got, mains[i])
		}
	}
	if err := l.Prime(ctx, keys); err != nil {
		t.Fatal(err)
	}
	for _, r := range repos {
		main(ctx, r.repo)
	}
	if trips := totals.Count(tally.Postgres); trips != 1 {
		t.Errorf("a request's two Primes and six reads of three current caches made %d round trips, want 1", trips)
	}
	tallytest.NoRepeats(t, "a request's primed reads", totals)

	// An admission and a Prime in one request: each read takes one of
	// their states. A Prime of one repo leaves it to its read.
	ctx, totals = tallytest.Strict(reqmemo.With(context.Background()))
	if err := l.Exists(ctx, keys[0]); err != nil {
		t.Fatal(err)
	}
	if err := l.Prime(ctx, keys); err != nil {
		t.Fatal(err)
	}
	for _, r := range repos {
		main(ctx, r.repo)
	}
	if trips := totals.Count(tally.Postgres); trips != 2 {
		t.Errorf("an admission, a Prime and three reads made %d round trips, want 2", trips)
	}
	tallytest.NoRepeats(t, "an admitted request's primed reads", totals)
	ctx, totals = tally.With(reqmemo.With(context.Background()))
	if err := l.Prime(ctx, keys[:1]); err != nil {
		t.Fatal(err)
	}
	if trips := totals.Count(tally.Postgres); trips != 0 {
		t.Errorf("a Prime of one repo made %d round trips, want 0", trips)
	}

	moved := e.moveMain(t, wr.s, repos[1].repo, "second")
	ctx = reqmemo.With(context.Background())
	if err := l.Prime(ctx, keys); err != nil {
		t.Fatal(err)
	}
	if got := main(ctx, repos[1].repo); got != moved {
		t.Errorf("a primed read saw main %s, want %s, committed before its request", got, moved)
	}

	if err := e.refs.MarkDeleted(context.Background(), repos[2].repo); err != nil {
		t.Fatal(err)
	}
	ctx = reqmemo.With(context.Background())
	if err := l.Prime(ctx, keys); err != nil {
		t.Fatal(err)
	}
	if _, err := l.OpenRead(ctx, keys[2]); !errors.Is(err, repolock.ErrRepoGone) {
		t.Errorf("a primed read of a deleted repo = %v, want ErrRepoGone", err)
	}

	ctx, totals = tally.With(context.Background())
	if err := l.Prime(ctx, keys); err != nil {
		t.Fatal(err)
	}
	if trips := totals.Count(tally.Postgres); trips != 0 {
		t.Errorf("Prime outside a request made %d round trips, want 0", trips)
	}
}
