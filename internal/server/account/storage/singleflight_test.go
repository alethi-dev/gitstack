package storage

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// These tests use testing/synctest rather than a sleep-and-hope barrier
// because the claim being made is exact ("N concurrent callers perform ONE
// walk"), and a sleep can only make the wrong answer unlikely.
// synctest.Wait returns once every other goroutine in the bubble is durably
// blocked, which is precisely the state this file needs to observe: all
// callers parked, one inside the rollup and the rest waiting on the flight.
// A timing-based version of these tests would fail spuriously when a caller
// had not yet reached the singleflight, and that flake would look exactly
// like the bug.
//
// WHEN A BUBBLE BREAKS you get "panic: deadlock: all goroutines in
// bubble are blocked" with a runtime stack, not a test failure. That
// means some goroutine is waiting on something nothing inside the bubble
// will ever deliver (an unclosed gate, a barrier before the goroutine it
// is meant to park). Read the stack for the parked caller; it is a test
// bug, not a hang in the code under test.

// countingRepos counts rollups and can hold one open.
//
// ListByNamespace is called exactly once per rollup and from nowhere else, so
// its call count IS the walk count these tests assert on. Counting at the
// store rather than in the filesystem also keeps the count meaningful when
// the per-repo cache is warm: a rollup that reuses every per-repo entry still
// walked the namespace as far as admission cost is concerned.
type countingRepos struct {
	fakeRepos
	calls atomic.Int64
	// gate, when non-nil, holds the rollup open until the test closes it, so
	// concurrent callers are provably overlapping rather than merely started.
	gate chan struct{}
	// sleep, when non-zero, holds the rollup open for that long on the
	// synctest clock, so a test can drive it past rollupCeiling.
	sleep time.Duration
}

func (r *countingRepos) ListByNamespace(ctx context.Context, ns string) ([]registry.Repo, error) {
	r.calls.Add(1)
	if r.sleep > 0 {
		time.Sleep(r.sleep)
	}
	if r.gate != nil {
		<-r.gate
	}
	return r.fakeRepos.ListByNamespace(ctx, ns)
}

// aliceNamespace builds a three-repo namespace totalling 7000 bytes.
func aliceNamespace(t *testing.T) (string, []registry.Repo) {
	t.Helper()
	root := t.TempDir()
	makeRepo(t, root, "alice", "one", 1000)
	makeRepo(t, root, "alice", "two", 2000)
	makeRepo(t, root, "alice", "three", 4000)
	return root, []registry.Repo{
		{ID: repotest.ID("alice", "one"), Namespace: "alice", Name: "one"},
		{ID: repotest.ID("alice", "two"), Namespace: "alice", Name: "two"},
		{ID: repotest.ID("alice", "three"), Namespace: "alice", Name: "three"},
	}
}

func gatedCounter(root string, rows []registry.Repo, err error) (Counter, *countingRepos, chan struct{}) {
	gate := make(chan struct{})
	repos := &countingRepos{
		fakeRepos: fakeRepos{rows: map[string][]registry.Repo{"alice": rows}, err: err},
		gate:      gate,
	}
	return Counter{Measure: diskMeasurer(root), Repos: repos, Cache: NewCache()}, repos, gate
}

// THE SINGLEFLIGHT TEST. N simultaneous pushes into a cold namespace must
// perform exactly one walk between them, not one each.
//
// Without the singleflight this fails loudly rather than subtly: every one of
// the 16 callers reaches the store, so the count is 16. That is the shape of
// the production bug — a burst multiplying a walk of every repo in the
// namespace by the burst size, on the admission path, upstream of the git
// slot governor.
func TestNamespaceBytesCollapsesConcurrentMisses(t *testing.T) {
	root, rows := aliceNamespace(t)
	const callers = 16

	synctest.Test(t, func(t *testing.T) {
		c, repos, gate := gatedCounter(root, rows, nil)

		totals := make([]int64, callers)
		errs := make([]error, callers)
		var wg sync.WaitGroup
		wg.Add(callers)
		for i := range callers {
			go func() {
				defer wg.Done()
				totals[i], errs[i] = c.NamespaceBytes(context.Background(), "alice")
			}()
		}

		// Every caller is parked now, so the count below is taken with all 16
		// of them concurrently in flight rather than at some later point when
		// stragglers might have collapsed onto a finished result by accident.
		synctest.Wait()
		inFlight := repos.calls.Load()

		close(gate)
		wg.Wait()

		if inFlight != 1 {
			t.Errorf("rollups started while %d callers were concurrently blocked = %d; want exactly 1", callers, inFlight)
		}
		if got := repos.calls.Load(); got != 1 {
			t.Errorf("rollups total = %d; want exactly 1", got)
		}
		for i := range callers {
			if errs[i] != nil {
				t.Fatalf("caller %d: %v", i, errs[i])
			}
			if totals[i] != 7000 {
				t.Errorf("caller %d total = %d; want 7000 (every sharer gets the real answer, not a zero)", i, totals[i])
			}
		}
	})
}

// A caller that walks away must not take the shared walk with it. This is the
// hazard singleflight introduces and does not by itself solve: once N callers
// share one computation, whoever's context that computation runs under can
// truncate the answer for everybody.
func TestNamespaceBytesCanceledCallerDoesNotAbortTheSharedWalk(t *testing.T) {
	root, rows := aliceNamespace(t)

	synctest.Test(t, func(t *testing.T) {
		c, repos, gate := gatedCounter(root, rows, nil)

		leaving, cancel := context.WithCancel(context.Background())
		defer cancel()

		var goneTotal, stayTotal int64
		var goneErr, stayErr error
		goneDone, stayDone := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(goneDone)
			goneTotal, goneErr = c.NamespaceBytes(leaving, "alice")
		}()
		// BARRIER, NOT DECORATION. Without it the runtime runs the SECOND
		// goroutine first (runnext), so the surviving caller deterministically
		// opens the flight and the leaver only ever joins one. That inverts the
		// scenario this test names: the walk would run under a context nobody
		// cancels, and the test passes even with the WithoutCancel detach
		// removed. Parking the leaver first makes it provably the flight opener.
		synctest.Wait()
		go func() {
			defer close(stayDone)
			stayTotal, stayErr = c.NamespaceBytes(context.Background(), "alice")
		}()

		synctest.Wait() // both are in the same flight, the walk is held open
		cancel()
		<-goneDone

		if !errors.Is(goneErr, context.Canceled) {
			t.Errorf("abandoning caller err = %v; want context.Canceled", goneErr)
		}
		if goneTotal != 0 {
			t.Errorf("abandoning caller total = %d; want 0 (it measured nothing, it stopped waiting)", goneTotal)
		}

		close(gate)
		<-stayDone

		if stayErr != nil {
			t.Fatalf("remaining caller: %v", stayErr)
		}
		if stayTotal != 7000 {
			t.Errorf("remaining caller total = %d; want the full 7000; one caller leaving must not truncate the shared walk", stayTotal)
		}
		if got := repos.calls.Load(); got != 1 {
			t.Errorf("rollups = %d; want 1", got)
		}
	})
}

// The walk is detached from its opener, so it finishes and caches even when
// nobody is left waiting for it. That matters on the admission path: a client
// that disconnects mid-push would otherwise leave the next push to redo the
// walk it just paid for.
//
// This is the assertion that pins context.WithoutCancel in measureNamespace.
// Run the walk under the opener's own context instead and the rollup returns
// context.Canceled, an errored total is never cached, and the follow-up call
// below walks a second time.
func TestNamespaceBytesDetachedWalkFinishesAndCaches(t *testing.T) {
	root, rows := aliceNamespace(t)

	synctest.Test(t, func(t *testing.T) {
		c, repos, gate := gatedCounter(root, rows, nil)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var err error
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, err = c.NamespaceBytes(ctx, "alice")
		}()

		synctest.Wait()
		cancel()
		<-done
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("sole caller err = %v; want context.Canceled", err)
		}

		close(gate)
		synctest.Wait() // the orphaned walk runs to completion with nobody waiting

		got, err := c.NamespaceBytes(context.Background(), "alice")
		if err != nil {
			t.Fatalf("follow-up call: %v", err)
		}
		if got != 7000 {
			t.Errorf("follow-up total = %d; want 7000", got)
		}
		if n := repos.calls.Load(); n != 1 {
			t.Errorf("rollups = %d; want 1 (the abandoned walk finished and cached, so nobody had to redo it)", n)
		}
	})
}

// Collapsing must not turn one transient failure into a cached failure for a
// whole TTL. Every sharer gets the error and fails open on it, and the next
// call re-measures rather than being served the errored total.
func TestNamespaceBytesSharesErroredRollupWithoutCachingIt(t *testing.T) {
	root, rows := aliceNamespace(t)
	const callers = 8

	synctest.Test(t, func(t *testing.T) {
		c, repos, gate := gatedCounter(root, rows, errors.New("db down"))

		errs := make([]error, callers)
		var wg sync.WaitGroup
		wg.Add(callers)
		for i := range callers {
			go func() {
				defer wg.Done()
				_, errs[i] = c.NamespaceBytes(context.Background(), "alice")
			}()
		}
		synctest.Wait()
		close(gate)
		wg.Wait()

		for i := range callers {
			if errs[i] == nil {
				t.Errorf("caller %d err = nil; want the shared registry failure", i)
			}
		}
		if got := repos.calls.Load(); got != 1 {
			t.Errorf("rollups = %d; want 1 (a failing rollup collapses too)", got)
		}

		repos.err = nil
		got, err := c.NamespaceBytes(context.Background(), "alice")
		if err != nil {
			t.Fatalf("after recovery: %v", err)
		}
		if got != 7000 {
			t.Errorf("after recovery = %d; want 7000 (the errored flight must not have been cached)", got)
		}
		if n := repos.calls.Load(); n != 2 {
			t.Errorf("rollups = %d; want 2 (the recovered call must actually re-measure)", n)
		}
	})
}

// An invalidation that lands while a rollup is open must not be defeated by
// that rollup. Dropping the map entry alone is not enough: the next admission
// would JOIN the pre-invalidation flight and be handed its pre-write number,
// which then lands in the map after the delete and sits there for a full TTL.
// The user-visible version is a repo DELETE: the caller is told to delete
// repos, does, and is still refused.
func TestInvalidateForgetsTheFlight(t *testing.T) {
	root, rows := aliceNamespace(t)

	synctest.Test(t, func(t *testing.T) {
		c, repos, gate := gatedCounter(root, rows, nil)

		openerDone := make(chan struct{})
		go func() {
			defer close(openerDone)
			_, _ = c.NamespaceBytes(context.Background(), "alice")
		}()
		synctest.Wait() // a rollup is open and measuring pre-write state

		c.invalidate(filepath.Join(root, "alice", "one.git"))

		lateDone := make(chan struct{})
		go func() {
			defer close(lateDone)
			_, _ = c.NamespaceBytes(context.Background(), "alice")
		}()
		synctest.Wait()

		close(gate)
		<-openerDone
		<-lateDone

		if got := repos.calls.Load(); got != 2 {
			t.Errorf("rollups = %d; want 2 (a caller arriving after Invalidate must open its own flight, not join the pre-invalidation one)", got)
		}
	})
}

// A namespace that cannot be measured inside the ceiling fails OPEN and
// caches nothing, so the next admission is not served an "unenforceable"
// answer it would have to trust for a TTL. This is the branch that decides a
// namespace silently stops being enforced; without a seam on the ceiling it
// had never executed.
func TestNamespaceRollupCeilingFailsOpenAndCachesNothing(t *testing.T) {
	root, rows := aliceNamespace(t)
	defer setRollupCeilingForTest(time.Millisecond)()

	synctest.Test(t, func(t *testing.T) {
		repos := &countingRepos{
			fakeRepos: fakeRepos{rows: map[string][]registry.Repo{"alice": rows}},
			sleep:     2 * time.Millisecond,
		}
		c := Counter{Measure: diskMeasurer(root), Repos: repos, Cache: NewCache()}

		total, err := c.NamespaceBytes(context.Background(), "alice")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v; want context.DeadlineExceeded (the ceiling must surface as an error the call sites fail open on)", err)
		}
		if total != 0 {
			t.Errorf("total = %d; want 0 (the loop broke at the first repo boundary)", total)
		}
		if n, ok := c.Cache.namespace("alice"); ok {
			t.Errorf("ceiling-exhausted rollup cached %d; want nothing cached", n)
		}
	})
}

// A panic inside the flight must become an error, not a process exit. DoChan
// runs fn on a goroutine outside httpapi's recoverer, and x/sync re-panics on
// a fresh goroutine when waiters are attached, so without containment one bad
// walk takes the server down instead of failing one admission.
func TestCollapsePanicBecomesAnErrorNotAProcessExit(t *testing.T) {
	c := NewCache()
	total, err := c.collapse(context.Background(), "k", func() (int64, error) { panic("boom") })
	if err == nil {
		t.Fatal("panicking flight returned a nil error; want the panic contained as an error")
	}
	if total != 0 {
		t.Errorf("total = %d; want 0 (a panicking rollup measured nothing)", total)
	}
}
