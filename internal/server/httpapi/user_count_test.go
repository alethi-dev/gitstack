package httpapi

import (
	"context"
	"errors"
	"testing"
	"time"
)

// fakeCountFetch scripts successive fetch results and counts calls.
type fakeCountFetch struct {
	calls  int
	counts []int64
	errs   []error
}

func (f *fakeCountFetch) fetch(context.Context) (int64, error) {
	i := f.calls
	f.calls++
	var n int64
	if i < len(f.counts) {
		n = f.counts[i]
	} else if len(f.counts) > 0 {
		n = f.counts[len(f.counts)-1]
	}
	var err error
	if i < len(f.errs) {
		err = f.errs[i]
	}
	return n, err
}

func TestUserCountCacheServesCachedValueWithinTTL(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	f := &fakeCountFetch{counts: []int64{7, 9}}
	c := newUserCountCache(f.fetch, 30*time.Second, func() time.Time { return now })

	for i := 0; i < 3; i++ {
		n, err := c.Count(context.Background())
		if err != nil || n != 7 {
			t.Fatalf("Count #%d = %d, %v; want 7, nil", i, n, err)
		}
	}
	if f.calls != 1 {
		t.Errorf("fetch calls = %d; want 1 (cached within TTL)", f.calls)
	}

	// Past the TTL the next Count refetches.
	now = now.Add(31 * time.Second)
	n, err := c.Count(context.Background())
	if err != nil || n != 9 {
		t.Fatalf("Count after TTL = %d, %v; want 9, nil", n, err)
	}
	if f.calls != 2 {
		t.Errorf("fetch calls = %d; want 2", f.calls)
	}
}

func TestUserCountCacheServesStaleOnRefreshFailure(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	f := &fakeCountFetch{counts: []int64{7, 0, 11}, errs: []error{nil, errors.New("db down"), nil}}
	c := newUserCountCache(f.fetch, 30*time.Second, func() time.Time { return now })

	if n, err := c.Count(context.Background()); err != nil || n != 7 {
		t.Fatalf("initial Count = %d, %v; want 7, nil", n, err)
	}

	// Refresh fails: the stale value is served without an error and the
	// TTL is restamped so the failing store is probed once per window.
	now = now.Add(31 * time.Second)
	if n, err := c.Count(context.Background()); err != nil || n != 7 {
		t.Fatalf("Count on failed refresh = %d, %v; want stale 7, nil", n, err)
	}
	if n, err := c.Count(context.Background()); err != nil || n != 7 {
		t.Fatalf("Count within restamped TTL = %d, %v; want 7, nil", n, err)
	}
	if f.calls != 2 {
		t.Errorf("fetch calls = %d; want 2 (failure restamps the TTL)", f.calls)
	}

	// After another window the store has recovered.
	now = now.Add(31 * time.Second)
	if n, err := c.Count(context.Background()); err != nil || n != 11 {
		t.Fatalf("Count after recovery = %d, %v; want 11, nil", n, err)
	}
}

func TestUserCountCacheFirstFetchFailureIsAnError(t *testing.T) {
	t.Parallel()
	dbDown := errors.New("db down")
	f := &fakeCountFetch{counts: []int64{0}, errs: []error{dbDown}}
	c := newUserCountCache(f.fetch, 30*time.Second, time.Now)

	if _, err := c.Count(context.Background()); !errors.Is(err, dbDown) {
		t.Fatalf("Count err = %v; want the fetch error (no prior value to serve)", err)
	}
}

func TestUserCountCacheInvalidateForcesRefetch(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	f := &fakeCountFetch{counts: []int64{7, 8}}
	c := newUserCountCache(f.fetch, 30*time.Second, func() time.Time { return now })

	if n, _ := c.Count(context.Background()); n != 7 {
		t.Fatalf("initial Count = %d; want 7", n)
	}
	c.Invalidate()
	if n, err := c.Count(context.Background()); err != nil || n != 8 {
		t.Fatalf("Count after Invalidate = %d, %v; want 8, nil", n, err)
	}
	if f.calls != 2 {
		t.Errorf("fetch calls = %d; want 2", f.calls)
	}
}

func TestUserCountCacheFetchContextIsBoundedAndDetached(t *testing.T) {
	t.Parallel()
	var (
		fetchCalled      bool
		fetchErrAtEntry  error
		fetchDeadline    time.Time
		fetchHadDeadline bool
	)
	fetch := func(ctx context.Context) (int64, error) {
		fetchCalled = true
		fetchErrAtEntry = ctx.Err()
		fetchDeadline, fetchHadDeadline = ctx.Deadline()
		return 7, nil
	}
	c := newUserCountCache(fetch, 30*time.Second, time.Now)

	parent, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled before Count runs

	before := time.Now()
	n, err := c.Count(parent)
	if err != nil || n != 7 {
		t.Fatalf("Count = %d, %v; want 7, nil", n, err)
	}
	if !fetchCalled {
		t.Fatal("fetch was not called")
	}
	if fetchErrAtEntry != nil {
		t.Fatalf("fetch ctx err at entry = %v; want nil (detached from cancelled parent)", fetchErrAtEntry)
	}
	if !fetchHadDeadline {
		t.Fatal("fetch ctx has no deadline; want one within userCountFetchTimeout")
	}
	if max := before.Add(userCountFetchTimeout + time.Second); fetchDeadline.After(max) {
		t.Errorf("fetch ctx deadline = %v; want within userCountFetchTimeout of %v", fetchDeadline, before)
	}
}

func TestUserCountCacheNilIsUnavailable(t *testing.T) {
	t.Parallel()
	var c *userCountCache
	if _, err := c.Count(context.Background()); err == nil {
		t.Fatal("nil cache Count: err = nil; want unavailable error")
	}
	c.Invalidate() // must not panic
}
