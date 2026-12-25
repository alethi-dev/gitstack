package syncmeter_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// fakeClock is the injected clock. Time never advances on its own, so nothing
// in this file sleeps or depends on wall-clock timing.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock(s string) *fakeClock {
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return &fakeClock{t: ts}
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) set(s string) {
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = ts
}

func TestMonthKeyIsUTC(t *testing.T) {
	// 2026-08-01 00:30 in a +02:00 zone is still 2026-07-31 in UTC, so the
	// operation belongs to July's bucket. Pinning this matters: if the key
	// followed local time, two nodes in different zones would write to
	// different rows for the same instant.
	ts, err := time.Parse(time.RFC3339, "2026-08-01T00:30:00+02:00")
	if err != nil {
		t.Fatal(err)
	}
	if got := syncmeter.MonthKey(ts); got != "2026-07" {
		t.Errorf("MonthKey(%s) = %q, want 2026-07", ts, got)
	}
	if got := syncmeter.MonthKey(time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)); got != "2026-12" {
		t.Errorf("MonthKey(end of year) = %q, want 2026-12", got)
	}
}

func TestAddAccumulatesWithinAMonth(t *testing.T) {
	ctx := context.Background()
	clk := newClock("2026-07-10T12:00:00Z")
	m := syncmeter.NewWithClock(dbtest.Open(t), clk.now)

	if used, err := m.Used(ctx, "alice"); err != nil || used != 0 {
		t.Fatalf("Used before any op = %d, %v; want 0, nil", used, err)
	}
	for _, n := range []int{1, 4, 1} {
		if err := m.Add(ctx, "alice", syncmeter.KindPush, n); err != nil {
			t.Fatalf("Add(%d): %v", n, err)
		}
	}
	// A later instant in the SAME month reads the same bucket.
	clk.set("2026-07-28T23:00:00Z")
	if used, err := m.Used(ctx, "alice"); err != nil || used != 6 {
		t.Fatalf("Used = %d, %v; want 6, nil", used, err)
	}
	if got := m.RecordedTotal(); got != 6 {
		t.Errorf("RecordedTotal = %d, want 6", got)
	}
}

// TestMonthBucketRollsOver is the reset-by-key claim: nothing sweeps the
// table, so crossing into a new month must produce a fresh count on its own.
func TestMonthBucketRollsOver(t *testing.T) {
	ctx := context.Background()
	clk := newClock("2026-07-31T23:59:59Z")
	m := syncmeter.NewWithClock(dbtest.Open(t), clk.now)

	if err := m.Add(ctx, "alice", syncmeter.KindPush, 19_999); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if used, _ := m.Used(ctx, "alice"); used != 19_999 {
		t.Fatalf("July usage = %d, want 19999", used)
	}

	// One second later it is August: a new bucket, back to zero, with no
	// sweeper having run.
	clk.set("2026-08-01T00:00:00Z")
	if used, err := m.Used(ctx, "alice"); err != nil || used != 0 {
		t.Fatalf("August usage = %d, %v; want 0, nil", used, err)
	}
	if err := m.Add(ctx, "alice", syncmeter.KindPush, 3); err != nil {
		t.Fatalf("Add in August: %v", err)
	}
	if used, _ := m.Used(ctx, "alice"); used != 3 {
		t.Fatalf("August usage after add = %d, want 3", used)
	}

	// July's history is intact, not clobbered by August's writes.
	clk.set("2026-07-15T00:00:00Z")
	if used, _ := m.Used(ctx, "alice"); used != 19_999 {
		t.Errorf("July usage after August writes = %d, want 19999 (history must survive)", used)
	}
}

func TestNamespacesDoNotShareBuckets(t *testing.T) {
	ctx := context.Background()
	clk := newClock("2026-07-10T12:00:00Z")
	m := syncmeter.NewWithClock(dbtest.Open(t), clk.now)

	if err := m.Add(ctx, "alice", syncmeter.KindPush, 10); err != nil {
		t.Fatal(err)
	}
	if err := m.Add(ctx, "bob", syncmeter.KindPush, 2); err != nil {
		t.Fatal(err)
	}
	if used, _ := m.Used(ctx, "alice"); used != 10 {
		t.Errorf("alice = %d, want 10", used)
	}
	if used, _ := m.Used(ctx, "bob"); used != 2 {
		t.Errorf("bob = %d, want 2", used)
	}
}

func TestAddIgnoresNonPositiveAndEmptyNamespace(t *testing.T) {
	ctx := context.Background()
	clk := newClock("2026-07-10T12:00:00Z")
	m := syncmeter.NewWithClock(dbtest.Open(t), clk.now)

	// Defensive no-ops. Nothing in the server passes a non-positive count
	// today; the guard exists so a future caller cannot write a zero row.
	for _, n := range []int{0, -5} {
		if err := m.Add(ctx, "alice", syncmeter.KindPush, n); err != nil {
			t.Fatalf("Add(%d): %v", n, err)
		}
	}
	if err := m.Add(ctx, "", syncmeter.KindPush, 7); err != nil {
		t.Fatalf("Add with empty ns: %v", err)
	}
	if used, _ := m.Used(ctx, "alice"); used != 0 {
		t.Errorf("usage = %d, want 0", used)
	}
	if got := m.RecordedTotal(); got != 0 {
		t.Errorf("RecordedTotal = %d, want 0 (no-ops must not inflate the metric)", got)
	}
}

// TestKindsAreSeparateRowsAndSum is the discriminator's whole point: the two
// populations are recorded apart so the pre-flip distribution can be read, and
// the ceiling still charges against their sum.
func TestKindsAreSeparateRowsAndSum(t *testing.T) {
	ctx := context.Background()
	clk := newClock("2026-07-10T12:00:00Z")
	m := syncmeter.NewWithClock(dbtest.Open(t), clk.now)

	if err := m.Add(ctx, "alice", syncmeter.KindPush, 4); err != nil {
		t.Fatal(err)
	}
	if err := m.Add(ctx, "alice", syncmeter.KindMirror, 11); err != nil {
		t.Fatal(err)
	}

	// Separate rows: neither kind clobbered the other's count.
	if got, err := m.UsedByKind(ctx, "alice", syncmeter.KindPush); err != nil || got != 4 {
		t.Errorf("push share = %d, %v; want 4, nil", got, err)
	}
	if got, err := m.UsedByKind(ctx, "alice", syncmeter.KindMirror); err != nil || got != 11 {
		t.Errorf("mirror share = %d, %v; want 11, nil", got, err)
	}
	// And the ceiling reads the sum, so policy is unchanged by the split.
	if used, err := m.Used(ctx, "alice"); err != nil || used != 15 {
		t.Errorf("Used = %d, %v; want 15, nil (the ceiling sums both kinds)", used, err)
	}

	// The process-local health counters split the same way, and add up.
	if got := m.RecordedPushTotal(); got != 4 {
		t.Errorf("RecordedPushTotal = %d, want 4", got)
	}
	if got := m.RecordedMirrorTotal(); got != 11 {
		t.Errorf("RecordedMirrorTotal = %d, want 11", got)
	}
	if got := m.RecordedTotal(); got != 15 {
		t.Errorf("RecordedTotal = %d, want 15", got)
	}

	// A kind with no row this month reads as zero, not an error.
	clk.set("2026-08-01T00:00:00Z")
	if got, err := m.UsedByKind(ctx, "alice", syncmeter.KindPush); err != nil || got != 0 {
		t.Errorf("next month push share = %d, %v; want 0, nil", got, err)
	}
}

// TestUnknownKindIsInert: Kind is a named type so a bare string cannot reach
// Add, but a zero-value or invented Kind must not write a row no read sums.
func TestUnknownKindIsInert(t *testing.T) {
	ctx := context.Background()
	clk := newClock("2026-07-10T12:00:00Z")
	m := syncmeter.NewWithClock(dbtest.Open(t), clk.now)

	if err := m.Add(ctx, "alice", syncmeter.Kind(""), 3); err != nil {
		t.Fatalf("Add with empty kind: %v", err)
	}
	if err := m.Add(ctx, "alice", syncmeter.Kind("patchset"), 3); err != nil {
		t.Fatalf("Add with retired kind: %v", err)
	}
	if used, _ := m.Used(ctx, "alice"); used != 0 {
		t.Errorf("usage = %d, want 0 (an unknown kind must not be recorded)", used)
	}
	if got := m.RecordedTotal(); got != 0 {
		t.Errorf("RecordedTotal = %d, want 0", got)
	}
	if got, err := m.UsedByKind(ctx, "alice", syncmeter.Kind("patchset")); err != nil || got != 0 {
		t.Errorf("UsedByKind(unknown) = %d, %v; want 0, nil", got, err)
	}
}

// TestConcurrentAddsAllLand pins the reason the increment is an
// ON CONFLICT DO UPDATE in the database rather than a read-modify-write in Go:
// concurrent pushes to one namespace must not lose counts to a race. Both
// kinds are interleaved because that is now the steady state, not an edge
// case: the hook-socket node writes the push row while the HTTP node writes
// the mirror row, for the same namespace and month.
func TestConcurrentAddsAllLand(t *testing.T) {
	ctx := context.Background()
	clk := newClock("2026-07-10T12:00:00Z")
	m := syncmeter.NewWithClock(dbtest.Open(t), clk.now)

	const goroutines, each = 8, 25
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		kind := syncmeter.KindPush
		if i%2 == 1 {
			kind = syncmeter.KindMirror
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < each; j++ {
				if err := m.Add(ctx, "alice", kind, 1); err != nil {
					t.Errorf("concurrent Add: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	want := goroutines * each
	if used, _ := m.Used(ctx, "alice"); used != want {
		t.Errorf("usage after %d concurrent adds = %d, want %d", want, used, want)
	}
	if got := m.RecordedTotal(); got != uint64(want) {
		t.Errorf("RecordedTotal = %d, want %d", got, want)
	}
	// Half the goroutines wrote each kind, and neither row lost an increment
	// to the other.
	perKind := want / 2
	if got, _ := m.UsedByKind(ctx, "alice", syncmeter.KindPush); got != perKind {
		t.Errorf("push share = %d, want %d", got, perKind)
	}
	if got, _ := m.UsedByKind(ctx, "alice", syncmeter.KindMirror); got != perKind {
		t.Errorf("mirror share = %d, want %d", got, perKind)
	}
}

// TestForgetDropsEveryMonth also covers every KIND: DeleteSyncUsageForNamespace
// keys on namespace alone, so it drops both rows, and the kind dimension is
// asserted here so nothing silently narrows the delete later.
func TestForgetDropsEveryMonth(t *testing.T) {
	ctx := context.Background()
	clk := newClock("2026-06-10T12:00:00Z")
	m := syncmeter.NewWithClock(dbtest.Open(t), clk.now)

	if err := m.Add(ctx, "alice", syncmeter.KindPush, 5); err != nil {
		t.Fatal(err)
	}
	if err := m.Add(ctx, "alice", syncmeter.KindMirror, 2); err != nil {
		t.Fatal(err)
	}
	clk.set("2026-07-10T12:00:00Z")
	if err := m.Add(ctx, "alice", syncmeter.KindPush, 9); err != nil {
		t.Fatal(err)
	}
	if err := m.Add(ctx, "alice", syncmeter.KindMirror, 4); err != nil {
		t.Fatal(err)
	}
	if err := m.Forget(ctx, "alice"); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	// The freed handle's next claimant must inherit nothing: not the current
	// month, not a past month, and not either kind.
	for _, month := range []string{"2026-07-10T12:00:00Z", "2026-06-10T12:00:00Z"} {
		clk.set(month)
		if used, _ := m.Used(ctx, "alice"); used != 0 {
			t.Errorf("%s total after Forget = %d, want 0", month, used)
		}
		for _, k := range []syncmeter.Kind{syncmeter.KindPush, syncmeter.KindMirror} {
			if used, _ := m.UsedByKind(ctx, "alice", k); used != 0 {
				t.Errorf("%s %s share after Forget = %d, want 0", month, k, used)
			}
		}
	}
}

func TestThrottledCounterIsSeparateFromRecorded(t *testing.T) {
	ctx := context.Background()
	clk := newClock("2026-07-10T12:00:00Z")
	m := syncmeter.NewWithClock(dbtest.Open(t), clk.now)

	if err := m.Add(ctx, "alice", syncmeter.KindPush, 3); err != nil {
		t.Fatal(err)
	}
	m.CountThrottled()
	m.CountThrottled()

	if got := m.RecordedTotal(); got != 3 {
		t.Errorf("RecordedTotal = %d, want 3", got)
	}
	if got := m.ThrottledTotal(); got != 2 {
		t.Errorf("ThrottledTotal = %d, want 2", got)
	}
	// A refused operation consumes no quota.
	if used, _ := m.Used(ctx, "alice"); used != 3 {
		t.Errorf("usage = %d, want 3 (throttled ops must not be metered)", used)
	}
}

// TestNilMeterIsInert covers partial wiring: a server built without a meter
// must behave exactly as it did before metering existed.
func TestNilMeterIsInert(t *testing.T) {
	ctx := context.Background()
	var m *syncmeter.Meter

	if err := m.Add(ctx, "alice", syncmeter.KindPush, 5); err != nil {
		t.Errorf("nil Add: %v", err)
	}
	if used, err := m.Used(ctx, "alice"); err != nil || used != 0 {
		t.Errorf("nil Used = %d, %v; want 0, nil", used, err)
	}
	if used, err := m.UsedByKind(ctx, "alice", syncmeter.KindMirror); err != nil || used != 0 {
		t.Errorf("nil UsedByKind = %d, %v; want 0, nil", used, err)
	}
	if err := m.Forget(ctx, "alice"); err != nil {
		t.Errorf("nil Forget: %v", err)
	}
	m.CountThrottled()
	if m.RecordedTotal() != 0 || m.ThrottledTotal() != 0 {
		t.Error("nil meter must report zero totals")
	}
	if m.RecordedPushTotal() != 0 || m.RecordedMirrorTotal() != 0 {
		t.Error("nil meter must report zero split totals")
	}
}
