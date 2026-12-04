package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
)

// TestAdminRepoListingCache pins the stale-while-revalidate contract: one
// load serves reads within the TTL, a stale read returns the old snapshot
// and triggers exactly one reload, and a failed reload keeps the old
// snapshot.
func TestAdminRepoListingCache(t *testing.T) {
	t.Parallel()
	loads := 0
	var fail bool
	c := newAdminRepoListingCache(time.Minute, func(ctx context.Context) ([]adminstate.RepoListing, error) {
		loads++
		if fail {
			return nil, errors.New("boom")
		}
		return []adminstate.RepoListing{{DiskBytes: int64(loads)}}, nil
	})
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	var spawned []func()
	c.spawn = func(f func()) { spawned = append(spawned, f) }
	ctx := context.Background()

	disk := func() int64 {
		t.Helper()
		rows, _, err := c.Get(ctx)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		return rows[0].DiskBytes
	}

	if got := disk(); got != 1 || loads != 1 {
		t.Fatalf("cold read = %d after %d loads; want 1 after 1", got, loads)
	}
	now = now.Add(30 * time.Second)
	if got := disk(); got != 1 || loads != 1 || len(spawned) != 0 {
		t.Fatalf("fresh read = %d, loads %d, spawned %d; want cached", got, loads, len(spawned))
	}

	// Stale: serve the old rows and start one reload, however many reads.
	now = now.Add(time.Minute)
	if got := disk(); got != 1 {
		t.Fatalf("stale read = %d; want the old snapshot", got)
	}
	disk()
	if len(spawned) != 1 {
		t.Fatalf("spawned %d reloads; want 1", len(spawned))
	}
	spawned[0]()
	if got := disk(); got != 2 || loads != 2 {
		t.Fatalf("after reload = %d after %d loads; want 2 after 2", got, loads)
	}

	// A failed reload keeps serving the previous snapshot.
	now = now.Add(2 * time.Minute)
	fail = true
	disk()
	spawned[1]()
	if got := disk(); got != 2 {
		t.Fatalf("after failed reload = %d; want the previous snapshot", got)
	}
}

// TestAdminRepoListingCacheColdError pins that a failed cold load is
// returned and not cached.
func TestAdminRepoListingCacheColdError(t *testing.T) {
	t.Parallel()
	loads := 0
	c := newAdminRepoListingCache(time.Minute, func(ctx context.Context) ([]adminstate.RepoListing, error) {
		loads++
		if loads == 1 {
			return nil, errors.New("boom")
		}
		return []adminstate.RepoListing{{}}, nil
	})
	if _, _, err := c.Get(context.Background()); err == nil {
		t.Fatal("cold Get error = nil; want the load error")
	}
	if rows, _, err := c.Get(context.Background()); err != nil || len(rows) != 1 {
		t.Fatalf("retry = %v, %v; want a fresh load", rows, err)
	}
}

// TestAdminRepoListingCachePeek pins that Peek never loads: cold it
// reports nothing, and after a Get it serves that snapshot.
func TestAdminRepoListingCachePeek(t *testing.T) {
	t.Parallel()
	loads := 0
	c := newAdminRepoListingCache(time.Minute, func(ctx context.Context) ([]adminstate.RepoListing, error) {
		loads++
		return []adminstate.RepoListing{{DiskBytes: 7}}, nil
	})
	c.spawn = func(func()) { t.Fatal("Peek started a reload") }
	if rows, _, ok := c.Peek(); ok || rows != nil || loads != 0 {
		t.Fatalf("cold Peek = %v, %v after %d loads; want nothing, no load", rows, ok, loads)
	}
	if _, _, err := c.Get(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rows, _, ok := c.Peek(); !ok || len(rows) != 1 || rows[0].DiskBytes != 7 || loads != 1 {
		t.Fatalf("warm Peek = %v, %v after %d loads; want the loaded snapshot", rows, ok, loads)
	}
}
