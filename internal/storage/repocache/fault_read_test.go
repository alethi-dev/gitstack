package repocache

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

// Fault injection, reads (docs/design/2026-10-17-cloud-storage.md,
// Reads, as built): what a read serves while the truth moves under it,
// while its cache is evicted, and while Postgres is away.

// Reads on one server while another server writes the repo and the
// reading server's eviction runs flat out: every read gets a folder that
// is whole for the read's whole run, never one evicted under it, and
// sees main at the commit the truth held when the read began or a later
// one (the freshness rule), never an older one.
//
// Three readers reading back to back almost never leave the cache idle
// all at once, and eviction never takes a cache in use, so halfway
// through they all close their views and wait until the evictor has
// evicted the idle cache: the reads after it cold-fill a fresh folder.
func TestFaultReadsAcrossWritesAndEvictions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	first := wr.set("refs/heads/main")["refs/heads/main"]
	b := e.server(t, "b", serverOpts{budget: 1})
	l := NewLocker(b.m)
	ctx := context.Background()

	var committed atomic.Pointer[string]
	committed.Store(&first)
	stop := make(chan struct{})
	// evicted says an eviction pass evicted the cache; evictorDone that
	// the evictor stopped.
	evicted := make(chan struct{}, 1)
	evictorDone := make(chan struct{})
	var bg sync.WaitGroup
	bg.Add(2)
	go func() {
		defer bg.Done()
		for i := range 8 {
			c := e.moveMain(t, wr.s, wr.repo, "w"+string(rune('a'+i)))
			committed.Store(&c)
		}
	}()
	go func() {
		defer bg.Done()
		defer close(evictorDone)
		for {
			select {
			case <-stop:
				return
			default:
			}
			ev, err := b.m.Evict(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			if len(ev) > 0 {
				select {
				case evicted <- struct{}{}:
				default:
				}
			}
		}
	}()

	const readersN, reads = 3, 8
	var readers, paused sync.WaitGroup
	resume := make(chan struct{})
	paused.Add(readersN)
	for r := range readersN {
		readers.Add(1)
		go func() {
			defer readers.Done()
			pause := sync.OnceFunc(paused.Done)
			defer pause()
			for i := range reads {
				if i == reads/2 {
					pause()
					<-resume
				}
				before := *committed.Load()
				v, err := l.OpenRead(ctx, repolock.Repo{ID: wr.repo})
				if err != nil {
					t.Errorf("reader %d, read %d: %v", r, i, err)
					return
				}
				res := finish(t, gitAt(v.Dir(), "rev-parse", "refs/heads/main"), "")
				main := strings.TrimSpace(res.out)
				if res.code != 0 {
					t.Errorf("reader %d, read %d: rev-parse: %s", r, i, res.err)
				} else if anc := finish(t, gitAt(v.Dir(), "merge-base", "--is-ancestor", before, main), ""); anc.code != 0 {
					t.Errorf("reader %d, read %d: main %s does not contain %s, committed before the read began", r, i, main, before)
				}
				if fsck := finish(t, gitAt(v.Dir(), "fsck", "--connectivity-only", "--no-dangling", "--no-progress"), ""); fsck.code != 0 {
					t.Errorf("reader %d, read %d: the folder is not whole under the read: %s", r, i, fsck.err)
				}
				v.Close()
			}
		}()
	}
	// While the readers wait nothing fills the cache again, so its folder
	// gone means an eviction ran since their last reads.
	paused.Wait()
	gone := func() bool {
		_, err := os.Stat(dirOf(b, wr.repo))
		return errors.Is(err, fs.ErrNotExist)
	}
	between := func() bool {
		for !gone() {
			select {
			case <-evicted:
			case <-evictorDone:
				return gone()
			}
		}
		return true
	}()
	close(resume)
	readers.Wait()
	close(stop)
	bg.Wait()
	if !between {
		t.Error("no eviction ran between the reads")
	}
}

// A read while Postgres is away fails: a server cannot tell how far its
// cache is behind, so it never serves the cache as if it were current.
// Once Postgres is back, the read catches up.
func TestFaultReadWithPostgresAway(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	proxy, refs := newPGProxy(t)
	b := e.server(t, "b", serverOpts{refs: refs})
	l := NewLocker(b.m)
	ctx := context.Background()
	v, err := l.OpenRead(ctx, repolock.Repo{ID: wr.repo})
	if err != nil {
		t.Fatal(err)
	}
	v.Close()

	moved := e.moveMain(t, wr.s, wr.repo, "while-away")
	proxy.setDown(true)
	proxy.cutAll()
	if v, err := l.OpenRead(ctx, repolock.Repo{ID: wr.repo}); err == nil {
		v.Close()
		t.Fatal("a read with Postgres away served the cache")
	} else if errors.Is(err, repolock.ErrRepoGone) {
		t.Fatalf("a read with Postgres away read the repo as gone: %v", err)
	}
	proxy.setDown(false)
	v, err = l.OpenRead(ctx, repolock.Repo{ID: wr.repo})
	if err != nil {
		t.Fatalf("a read once Postgres is back: %v", err)
	}
	defer v.Close()
	if got := strings.TrimSpace(plain(t, v.Dir(), "", "rev-parse", "refs/heads/main")); got != moved {
		t.Fatalf("main = %s, want %s", got, moved)
	}
}
