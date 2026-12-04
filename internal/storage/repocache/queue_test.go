package repocache

import (
	"context"
	"errors"
	"testing"
	"time"
)

type begun struct {
	w   *Write
	err error
}

// Writes on one server wait for each other in process: while the
// server's own write holds the lease, the writes behind it do not ask
// Postgres, and each asks once when its turn comes.
func TestWritesQueueInProcess(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	first := s.begin(t, repo)
	before := s.m.leaseTries.Load()

	const n = 3
	got := make(chan begun, n)
	for range n {
		go func() {
			w, err := s.m.BeginWrite(context.Background(), repo, WriteOptions{})
			got <- begun{w, err}
		}()
	}
	time.Sleep(2 * queueCheck)
	if d := s.m.leaseTries.Load() - before; d != 0 {
		t.Fatalf("the writes in line asked Postgres %d times behind their own server's write", d)
	}
	select {
	case b := <-got:
		t.Fatalf("a write began beside the first: %v", b.err)
	default:
	}
	end(t, first)
	for range n {
		b := <-got
		if b.err != nil {
			t.Fatal(b.err)
		}
		end(t, b.w)
	}
	if d := s.m.leaseTries.Load() - before; d != n {
		t.Fatalf("the writes asked Postgres %d times, want once each (%d)", d, n)
	}
	s.m.mu.Lock()
	left := len(s.m.queues)
	s.m.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d lines left after every write ended", left)
	}
}

// A write in line gives up when its context ends, and leaves the line.
func TestQueuedWriteGivesUpWithItsContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	first := s.begin(t, repo)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := s.m.BeginWrite(ctx, repo, WriteOptions{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued write = %v, want its deadline", err)
	}
	end(t, first)
	// The line is empty again: the next write starts at once.
	end(t, s.begin(t, repo))
}
