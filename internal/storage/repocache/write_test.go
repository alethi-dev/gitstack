package repocache

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The lease is renewed from the moment it is held, so a cold fill that
// takes longer than the TTL still ends with a lease that commits.
func TestSlowColdFillKeepsTheLease(t *testing.T) {
	// Not parallel: it times the lease against the fill.
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/a", "refs/heads/b") // three packs
	b := e.server(t, "b", serverOpts{ttl: time.Second, renew: 100 * time.Millisecond})
	// The packs download side by side (fetchPacks), each its .pack and
	// its .idx together: 1.2 s, past the TTL.
	e.objs.SetLatency(1200 * time.Millisecond)
	start := time.Now()
	w := b.begin(t, wr.repo)
	defer end(t, w)
	e.objs.SetLatency(0)
	if took := time.Since(start); took < time.Second {
		t.Fatalf("the cold fill took %s, not past the TTL", took)
	}
	if err := w.Err(); err != nil {
		t.Fatalf("lease lost during the cold fill: %v", err)
	}
	main := cacheRefsOf(t, w.Dir())["refs/heads/main"]
	c := commitIn(t, w.Dir(), main, map[string]string{"x": "x"}, "after the fill")
	b.must(t, w, "", "update-ref", "refs/heads/main", c, main)
	if refs, _ := e.truth(t, wr.repo); refs["refs/heads/main"] != c {
		t.Fatalf("main = %s after the write", refs["refs/heads/main"])
	}
}

// A write whose lease was lost but which has not ended no longer blocks
// the repo on its server: reads sync again, and a new write can start.
func TestLostWriterStopsBlockingTheRepo(t *testing.T) {
	// Not parallel: short lease.
	e := newEnv(t)
	a := e.server(t, "a", serverOpts{ttl: 1500 * time.Millisecond, renew: time.Hour}) // never renews
	other := e.server(t, "b", serverOpts{})
	repo := e.newRepo(t)
	stuck := a.begin(t, repo)
	defer stuck.End(context.Background())
	time.Sleep(1700 * time.Millisecond)
	if !errors.Is(stuck.Err(), refstore.ErrLeaseLost) {
		t.Fatalf("lease error %v", stuck.Err())
	}

	wb := other.begin(t, repo)
	c := commitIn(t, wb.Dir(), "", map[string]string{"b": "b"}, "from b")
	other.must(t, wb, "", "update-ref", "refs/heads/main", c)
	end(t, wb)

	res, err := a.m.Sync(context.Background(), repo)
	if err != nil || res.Current {
		t.Fatalf("read sync beside a lost writer: %+v %v, want a real sync", res, err)
	}
	e.wantMatch(t, repo, stuck.Dir())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	w, err := a.m.BeginWrite(ctx, repo, WriteOptions{})
	if err != nil {
		t.Fatalf("new write beside a lost writer: %v", err)
	}
	end(t, w)
}

// A write that waited longer than the TTL for another server's lease
// counts its own lease from when it took it, not from when it started
// waiting: it is not born expired, and its first write commits.
func TestLongWaitDoesNotExpireTheNewLease(t *testing.T) {
	// Not parallel: it times a short lease.
	e := newEnv(t)
	a := e.server(t, "a", serverOpts{ttl: time.Second, renew: 200 * time.Millisecond})
	b := e.server(t, "b", serverOpts{ttl: time.Second, renew: 200 * time.Millisecond})
	repo := e.newRepo(t)
	wa := a.begin(t, repo)
	go func() {
		time.Sleep(1500 * time.Millisecond)
		wa.End(context.Background())
	}()
	start := time.Now()
	wb := b.begin(t, repo)
	defer end(t, wb)
	if waited := time.Since(start); waited < time.Second {
		t.Fatalf("b began after %s, before a ended", waited)
	}
	if err := wb.Err(); err != nil {
		t.Fatalf("the new lease counts as lost: %v", err)
	}
	c := commitIn(t, wb.Dir(), "", map[string]string{"b": "b"}, "after the wait")
	b.must(t, wb, "", "update-ref", "refs/heads/main", c)
	if refs, _ := e.truth(t, repo); refs["refs/heads/main"] != c {
		t.Fatalf("main = %s after the write", refs["refs/heads/main"])
	}
}
