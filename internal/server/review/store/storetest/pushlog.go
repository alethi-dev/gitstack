package storetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

func recordManifest(f Fixture, branch, old, blob string) error {
	ctx := context.Background()
	body := []byte(`{"branch":"` + branch + `","blob":"` + blob + `"}`)
	if blob == "" {
		body = nil
	}
	return store.Apply(ctx, f.Handle, func(w store.Writer) error {
		return w.RecordManifest(ctx, branch, old, blob, body)
	})
}

// testRecordedManifestCAS: the recorded manifest moves only from the value
// the writer read, so of two catch-ups from the same value one records.
func testRecordedManifestCAS(t *testing.T, f Fixture) {
	ctx := context.Background()
	got, err := f.Handle.RecordedBranch(ctx, "feature")
	if err != nil || got.Manifest != "" || got.Body != nil {
		t.Fatalf("unrecorded branch = %+v, %v", got, err)
	}
	a, b, c := sha(t), sha(t), sha(t)
	if err := recordManifest(f, "feature", a, b); !errors.Is(err, store.ErrContention) {
		t.Fatalf("record from a value never recorded: %v, want ErrContention", err)
	}
	if err := recordManifest(f, "feature", "", a); err != nil {
		t.Fatalf("record from nothing: %v", err)
	}
	if err := recordManifest(f, "feature", "", b); !errors.Is(err, store.ErrContention) {
		t.Fatalf("second record from nothing: %v, want ErrContention", err)
	}
	if err := recordManifest(f, "feature", a, b); err != nil {
		t.Fatal(err)
	}
	if err := recordManifest(f, "feature", a, c); !errors.Is(err, store.ErrContention) {
		t.Fatalf("record from a stale value: %v, want ErrContention", err)
	}
	got, err = f.Handle.RecordedBranch(ctx, "feature")
	if err != nil || got.Manifest != b || !equalJSONBytes(t, got.Body, []byte(`{"branch":"feature","blob":"`+b+`"}`)) {
		t.Fatalf("recorded = %+v, %v; want %s", got, err, b)
	}
	// A deleted manifest records nothing, and the next stack records from
	// nothing.
	if err := recordManifest(f, "feature", b, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Handle.RecordedBranch(ctx, "feature"); got.Manifest != "" || got.Body != nil {
		t.Fatalf("after delete: %+v", got)
	}
	if err := recordManifest(f, "feature", "", c); err != nil {
		t.Fatal(err)
	}
	all, err := f.Handle.RecordedBranches(ctx)
	if err != nil || len(all) != 1 || all["feature"].Manifest != c {
		t.Fatalf("RecordedBranches = %+v, %v", all, err)
	}

	// Concurrent writers from the same value: exactly one wins.
	d := sha(t)
	const writers = 6
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins int
	)
	for range writers {
		h := f.Open(t)
		wg.Go(func() {
			err := store.Apply(ctx, h, func(w store.Writer) error {
				return w.RecordManifest(ctx, "feature", c, d, []byte(`{}`))
			})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
			case !errors.Is(err, store.ErrContention):
				t.Errorf("concurrent record: %v", err)
			}
		})
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("%d of %d concurrent records from one value won, want 1", wins, writers)
	}
}

// testCatchupFailures: failures count in a row, and a record or a clear
// ends the run.
func testCatchupFailures(t *testing.T, f Fixture) {
	ctx := context.Background()
	note := func(msg string) int {
		t.Helper()
		var n int
		apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
			var err error
			n, err = w.NoteCatchupFailure(ctx, "feature", msg)
			return err
		})
		return n
	}
	for want := 1; want <= 3; want++ {
		if n := note("boom \x00 again"); n != want {
			t.Fatalf("failure count = %d, want %d", n, want)
		}
	}
	got, err := f.Handle.RecordedBranch(ctx, "feature")
	if err != nil || got.Failures != 3 || got.Error == "" || got.FailingSince.IsZero() || got.Manifest != "" {
		t.Fatalf("after three failures: %+v, %v", got, err)
	}
	a := sha(t)
	if err := recordManifest(f, "feature", "", a); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Handle.RecordedBranch(ctx, "feature"); got.Failures != 0 || got.Error != "" || !got.FailingSince.IsZero() {
		t.Fatalf("a record did not clear the failures: %+v", got)
	}
	note("again")
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		return w.ClearCatchupFailures(ctx, "feature")
	})
	if got, _ := f.Handle.RecordedBranch(ctx, "feature"); got.Failures != 0 || got.Manifest != a {
		t.Fatalf("after clear: %+v", got)
	}
}

// testPushRows: rows by id, the newest row of a blob, output on the newest,
// and pruning by age.
func testPushRows(t *testing.T, f Fixture) {
	ctx := context.Background()
	blobA, blobB := sha(t), sha(t)
	write := func(p store.Push) error {
		return store.Apply(ctx, f.Handle, func(w store.Writer) error { return w.RecordPush(ctx, p) })
	}
	first := store.Push{ID: newID(t), Branch: "feature", ManifestBlob: blobA, PusherULID: authorA}
	second := store.Push{ID: newID(t), Branch: "feature", ManifestBlob: blobB}
	third := store.Push{ID: newID(t), Branch: "feature", ManifestBlob: blobA, PusherULID: authorB}
	for _, p := range []store.Push{first, second, third} {
		if err := write(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := write(first); err == nil {
		t.Error("a push id written twice was accepted")
	}
	if _, err := f.Handle.Push(ctx, newID(t)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown push: %v, want ErrNotFound", err)
	}
	newest, err := f.Handle.NewestPush(ctx, "feature", blobA)
	if err != nil || newest.ID != third.ID || newest.PusherULID != authorB || newest.Recorded {
		t.Fatalf("NewestPush(A) = %+v, %v; want %s by %s", newest, err, third.ID, authorB)
	}
	if _, err := f.Handle.NewestPush(ctx, "other", blobA); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("NewestPush on another branch: %v, want ErrNotFound", err)
	}
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		return w.SetPushOutput(ctx, "feature", blobA, "remote: gs-patchset R1 2 rebase P3\n")
	})
	got, err := f.Handle.Push(ctx, third.ID)
	if err != nil || !got.Recorded || got.Output != "remote: gs-patchset R1 2 rebase P3\n" {
		t.Fatalf("push after output = %+v, %v", got, err)
	}
	if got, _ := f.Handle.Push(ctx, first.ID); got.Recorded || got.Output != "" || got.PusherULID != authorA {
		t.Errorf("an older push of the blob took the output: %+v", got)
	}
	// Output with no row for the blob stores nothing.
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		return w.SetPushOutput(ctx, "feature", sha(t), "x")
	})
	for _, p := range []store.Push{first, second, third} {
		if got, _ := f.Handle.Push(ctx, p.ID); got == nil || got.Output == "x" {
			t.Errorf("output for a blob with no push was stored on %s: %+v", p.ID, got)
		}
	}
	// Pruning: nothing is old yet. A day on, the recorded row goes, and so
	// does the unrecorded row of a blob that is no longer the branch's
	// manifest; the unrecorded row of the current manifest (blobB, which a
	// catch-up still owes) stays, however old, until the manifest moves on.
	prune := func(now time.Time, current map[string]string) int {
		var n int
		apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
			var err error
			n, err = w.PrunePushes(ctx, now, current)
			return err
		})
		return n
	}
	now := time.Now()
	current := map[string]string{"feature": blobB}
	if n := prune(now, current); n != 0 {
		t.Errorf("pruned %d fresh rows", n)
	}
	if n := prune(now.Add(store.RecordedPushKeep+time.Minute), current); n != 2 {
		t.Errorf("a day on, pruned %d rows, want the recorded one and the orphan", n)
	}
	if _, err := f.Handle.Push(ctx, third.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the recorded row outlived its day: %v", err)
	}
	if _, err := f.Handle.Push(ctx, first.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the orphan row outlived its day: %v", err)
	}
	if n := prune(now.Add(30*24*time.Hour), current); n != 0 {
		t.Errorf("a month on, pruned %d rows of the current manifest, want none", n)
	}
	if n := prune(now.Add(store.OrphanPushKeep+time.Minute), map[string]string{"feature": blobA}); n != 1 {
		t.Errorf("once the manifest moved on, pruned %d rows, want 1", n)
	}
}
