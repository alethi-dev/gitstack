package repocache

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
)

// Fault injection, the truth's two stores failing under a write: the
// bucket during the upload, and Postgres during the commit step's
// transaction. In process: the server keeps running, and what is tested
// is how it answers git and leaves the truth. Each fault ends with the
// write refused and nothing pointing at a missing object, and the client
// retrying with a new write that lands.

// tryMain writes a new commit on top of main under a fresh write on s
// and returns it with the git result and the commit step's refusal.
func (e *env) tryMain(t *testing.T, s *server, repo, file string) (string, result, error) {
	t.Helper()
	w := s.begin(t, repo)
	defer end(t, w)
	old := cacheRefsOf(t, w.Dir())["refs/heads/main"]
	c := commitIn(t, w.Dir(), old, map[string]string{file: file}, file)
	r := s.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c, old)
	return c, r, w.Refusal()
}

// The bucket failing or slow during the commit step's upload.
func TestFaultBucketDuringAnUpload(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// fault arms the bucket.
		fault func(f *objstore.Faulty)
		// orphans is the files the failed upload leaves, each named by an
		// upload record (the sweep's work list).
		orphans int
	}{
		// The pack and its index go up side by side, each to the end, so
		// one failing leaves the other stored.
		{name: "pack put fails", orphans: 1, fault: func(f *objstore.Faulty) { f.BeforePut(failSuffix(".pack")) }},
		{name: "index put fails", orphans: 1, fault: func(f *objstore.Faulty) { f.BeforePut(failSuffix(".idx")) }},
		{name: "both puts fail", fault: func(f *objstore.Faulty) { f.FailPuts(2) }},
		{name: "pack stored, the reply lost", orphans: 2, fault: func(f *objstore.Faulty) {
			f.AfterPut(func(key string) error {
				if strings.HasSuffix(key, ".pack") {
					return objstore.ErrInjected
				}
				return nil
			})
		}},
		{name: "index stored, the reply lost", orphans: 2, fault: func(f *objstore.Faulty) {
			f.AfterPut(func(key string) error {
				if strings.HasSuffix(key, ".idx") {
					return objstore.ErrInjected
				}
				return nil
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := e.server(t, "a", serverOpts{})
			repo := e.newRepo(t)
			c0 := e.seedMain(t, s, repo)
			tc.fault(e.objs)
			_, r, err := e.tryMain(t, s, repo, "failed")
			if !hookRefused(r) {
				t.Fatalf("a write whose upload failed: exit %d\n%s", r.code, r.err)
			}
			var ref *Refusal
			if !errors.As(err, &ref) || ref.Reason != ReasonUpload {
				t.Fatalf("refusal %v, want %q", err, ReasonUpload)
			}
			if truth, _ := e.truth(t, repo); truth["refs/heads/main"] != c0 {
				t.Fatalf("main moved to %s", truth["refs/heads/main"])
			}
			if got := e.orphans(t, repo); len(got) != tc.orphans {
				t.Fatalf("orphan files %v, want %d", got, tc.orphans)
			}
			e.healBucket()
			c, r, err := e.tryMain(t, s, repo, "retried")
			if r.code != 0 {
				t.Fatalf("the retry: exit %d %s (%v)", r.code, r.err, err)
			}
			e.checkFault(t, repo, faultWant{acked: map[string]string{"refs/heads/main": c}, servers: []*server{s}})
		})
	}

	// A bucket slower than the lease: the upload takes longer than the
	// lease's TTL, and the renewals keep the lease through it. The write
	// lands, and the operation ends holding its lease.
	t.Run("slower than the lease", func(t *testing.T) {
		// Not parallel: it times a short lease.
		e := newEnv(t)
		s := e.server(t, "a", serverOpts{ttl: 2 * time.Second, renew: 500 * time.Millisecond})
		repo := e.newRepo(t)
		e.seedMain(t, s, repo)
		// The .pack and the .idx go up side by side: 2.5 seconds, past the
		// 2 second TTL.
		e.objs.SetLatency(2500 * time.Millisecond)
		start := time.Now()
		c, r, err := e.tryMain(t, s, repo, "slow")
		if r.code != 0 {
			t.Fatalf("a slow upload: exit %d %s (%v)", r.code, r.err, err)
		}
		if took := time.Since(start); took < 2500*time.Millisecond {
			t.Fatalf("the write took %s: the latency did not apply", took)
		}
		e.checkFault(t, repo, faultWant{acked: map[string]string{"refs/heads/main": c}, servers: []*server{s}})
	})
}

// The commit step puts a pack and its index side by side, one bucket
// latency for both: the index's put starts while the pack's is still in
// flight.
func TestCommitStepPutsThePackAndIndexSideBySide(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	e.seedMain(t, s, repo)
	idx := make(chan struct{})
	var once sync.Once
	e.objs.BeforePut(func(key string) error {
		switch {
		case strings.HasSuffix(key, ".idx"):
			once.Do(func() { close(idx) })
		case strings.HasSuffix(key, ".pack"):
			select {
			case <-idx:
			case <-time.After(10 * time.Second):
				return errors.New("the index's put did not start while the pack's was in flight")
			}
		}
		return nil
	})
	c, r, err := e.tryMain(t, s, repo, "side by side")
	if r.code != 0 {
		t.Fatalf("the write: exit %d %s (%v)", r.code, r.err, err)
	}
	e.checkFault(t, repo, faultWant{acked: map[string]string{"refs/heads/main": c}, servers: []*server{s}})
}

// Postgres going away during the commit step's transaction, reached
// through a proxy that cuts the connection at a chosen message.
func TestFaultPostgresDuringTheTransaction(t *testing.T) {
	// Cut at the start of the transaction, before anything is written:
	// Commit knows nothing committed (refstore.ErrNotCommitted), so the
	// commit step refuses at once as one to retry, with no read-back that
	// would hold git for the lease's TTL. The write moves a ref to a
	// commit the bucket holds, so it uploads nothing and the first row
	// lock the proxy sees is Commit's own.
	t.Run("cut at the start", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		proxy, refs := newPGProxy(t)
		s := e.server(t, "a", serverOpts{refs: refs})
		repo := e.newRepo(t)
		c0 := e.seedMain(t, s, repo)
		w := s.begin(t, repo)
		fired := proxy.dropOn(false, []byte("FOR UPDATE"))
		start := time.Now()
		r := s.run(t, w, w.Dir(), "", "update-ref", "refs/heads/other", c0, zeroOID)
		took := time.Since(start)
		awaitDrop(t, fired)
		err := w.Refusal()
		var ref *Refusal
		if !hookRefused(r) || !errors.As(err, &ref) || ref.Reason != ReasonStore || !errors.Is(err, ErrRetry) {
			t.Fatalf("exit %d, refusal %v; want a retryable %q\n%s", r.code, err, ReasonStore, r.err)
		}
		if took > 5*time.Second || strings.Contains(s.log.String(), "outcome") {
			t.Fatalf("the refusal took %s (log: %s): a write that never reached COMMIT was read back", took, s.log)
		}
		if truth, _ := e.truth(t, repo); truth["refs/heads/other"] != "" {
			t.Fatal("refs/heads/other was written")
		}
		s.must(t, w, "", "update-ref", "refs/heads/other", c0, zeroOID)
		end(t, w)
		e.checkFault(t, repo, faultWant{acked: map[string]string{"refs/heads/main": c0, "refs/heads/other": c0}, servers: []*server{s}})
	})

	// Cut as the ref rows are written: Postgres rolls the transaction
	// back. No COMMIT was sent, so Commit knows nothing committed, and the
	// commit step refuses the write as one to retry; the retry lands.
	t.Run("cut before the commit", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		proxy, refs := newPGProxy(t)
		s := e.server(t, "a", serverOpts{refs: refs})
		repo := e.newRepo(t)
		c0 := e.seedMain(t, s, repo)
		fired := proxy.dropOn(false, pgRefWrite)
		_, r, err := e.tryMain(t, s, repo, "cut")
		awaitDrop(t, fired)
		if !hookRefused(r) {
			t.Fatalf("a write whose transaction lost Postgres: exit %d\n%s", r.code, r.err)
		}
		var ref *Refusal
		if !errors.As(err, &ref) || ref.Reason != ReasonStore || !errors.Is(err, ErrRetry) {
			t.Fatalf("refusal %v, want a retryable %q", err, ReasonStore)
		}
		if truth, _ := e.truth(t, repo); truth["refs/heads/main"] != c0 {
			t.Fatalf("main moved to %s", truth["refs/heads/main"])
		}
		c, r, err := e.tryMain(t, s, repo, "retried")
		if r.code != 0 {
			t.Fatalf("the retry: exit %d %s (%v)", r.code, r.err, err)
		}
		e.checkFault(t, repo, faultWant{acked: map[string]string{"refs/heads/main": c}, servers: []*server{s}})
	})

	// Cut after Postgres committed, before its answer arrives: the commit
	// step reads the outcome back, finds the transaction committed, and
	// lets git go on, so the client is told the truth: its write landed.
	t.Run("cut after the commit", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		proxy, refs := newPGProxy(t)
		s := e.server(t, "a", serverOpts{refs: refs})
		repo := e.newRepo(t)
		e.seedMain(t, s, repo)
		fired := proxy.dropOn(true, pgRefWrite, pgCommit)
		c, r, err := e.tryMain(t, s, repo, "answer lost")
		awaitDrop(t, fired)
		truth, _ := e.truth(t, repo)
		if truth["refs/heads/main"] != c {
			t.Fatalf("main = %s: the cut came before the commit", truth["refs/heads/main"])
		}

		t.Run("a refused write did not happen", func(t *testing.T) {
			if hookRefused(r) || r.code != 0 {
				t.Fatalf("update-ref was refused (exit %d: %s, %v) but main moved to %s", r.code, strings.TrimSpace(r.err), err, c)
			}
		})
		if !strings.Contains(s.log.String(), "had committed") {
			t.Errorf("no log of the resolved commit:\n%s", s.log)
		}
		e.checkFault(t, repo, faultWant{acked: map[string]string{"refs/heads/main": c}, stored: []string{c}, servers: []*server{s}})
	})

	// Cut after Postgres committed, and Postgres stays away past the
	// lease's TTL: no read-back answers. The write is refused as unknown,
	// which no caller retries, the cache is marked stale, and the ref
	// lines are logged. Once Postgres is back the truth shows the write,
	// and the cache syncs to it.
	t.Run("cut after the commit, Postgres stays away", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		proxy, refs := newPGProxy(t)
		s := e.server(t, "a", serverOpts{refs: refs, ttl: 2 * time.Second, renew: 500 * time.Millisecond})
		repo := e.newRepo(t)
		c0 := e.seedMain(t, s, repo)
		w := s.begin(t, repo)
		c := commitIn(t, w.Dir(), c0, map[string]string{"unknown": "1"}, "unknown")
		fired := proxy.downOn(true, pgRefWrite, pgCommit)
		r := s.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c, c0)
		awaitDrop(t, fired)
		err := w.Refusal()
		var ref *Refusal
		if !hookRefused(r) || !errors.As(err, &ref) || ref.Reason != ReasonUnknown || errors.Is(err, ErrRetry) {
			t.Fatalf("exit %d, refusal %v; want %q, not retryable\n%s", r.code, err, ReasonUnknown, r.err)
		}
		if st := diskStateOf(t, w.Dir()); !st.Dirty {
			t.Fatalf("cache state %+v, want dirty", st)
		}
		if log := s.log.String(); !strings.Contains(log, "outcome is unknown") || !strings.Contains(log, c) {
			t.Errorf("the unknown outcome was not logged with its ref lines:\n%s", log)
		}
		proxy.setDown(false)
		w.End(context.Background())
		if truth, _ := e.truth(t, repo); truth["refs/heads/main"] != c {
			t.Fatalf("main = %s, want the write that committed", truth["refs/heads/main"])
		}
		e.checkFault(t, repo, faultWant{acked: map[string]string{"refs/heads/main": c}, servers: []*server{s}})
	})

	// Postgres away for longer than the lease: the renewals fail, the
	// lease counts as lost once its TTL passes, the next git command does
	// not start, and End reports the loss. Once Postgres is back, the
	// repo takes the next write.
	t.Run("away longer than the lease", func(t *testing.T) {
		// Not parallel: it times a short lease.
		e := newEnv(t)
		proxy, refs := newPGProxy(t)
		s := e.server(t, "a", serverOpts{refs: refs, ttl: time.Second, renew: 250 * time.Millisecond})
		repo := e.newRepo(t)
		c0 := e.seedMain(t, s, repo)
		w := acquire(t, NewLocker(s.m), repo)
		proxy.setDown(true)
		time.Sleep(1200 * time.Millisecond)
		c := commitIn(t, w.Dir(), c0, map[string]string{"down": "1"}, "while Postgres is away")
		if r := gitUnder(t, w, "update-ref", "refs/heads/main", c, c0); r.code != -1 || !strings.Contains(r.err, "lease lost") {
			t.Fatalf("git under a lease Postgres could not renew: exit %d %q", r.code, r.err)
		}
		endLost(t, w)
		proxy.setDown(false)
		e.checkFault(t, repo, faultWant{acked: map[string]string{"refs/heads/main": c0}, servers: []*server{s}})
	})
}

// The hook's answer lost after the commit step committed: the socket
// drops, or the hook's client times out, and the hook exits non-zero, so
// git aborts though the truth moved. git's aborted callback reaches the
// server, which marks the cache stale; the next resync brings it to the
// truth. The operation hears only that git failed, with no refusal from
// the commit step: an outcome it must treat as unknown (a land keeps its
// journal for ReconcilePending, landing.CommitLandPushing).
func TestFaultHookLosesTheAnswer(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	c0 := e.seedMain(t, s, repo)
	w := s.begin(t, repo)
	c := commitIn(t, w.Dir(), c0, map[string]string{"dropped": "1"}, "answer dropped")
	s.dropAnswer.Store(true)
	r := s.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c, c0)
	if !hookRefused(r) {
		t.Fatalf("a write whose hook answer was dropped: exit %d\n%s", r.code, r.err)
	}
	if err := w.Refusal(); err != nil {
		t.Fatalf("the commit step refused (%v); it committed", err)
	}
	if truth, _ := e.truth(t, repo); truth["refs/heads/main"] != c {
		t.Fatalf("main = %s, want the committed write", truth["refs/heads/main"])
	}
	if st := diskStateOf(t, w.Dir()); !st.Dirty {
		t.Fatalf("cache state %+v after the aborted callback, want dirty", st)
	}
	if err := w.Explain(context.Background(), errors.New(r.err)); err == nil {
		t.Fatal("Explain cleared a failed git command")
	}
	e.wantMatch(t, repo, w.Dir())
	end(t, w)
	e.checkFault(t, repo, faultWant{acked: map[string]string{"refs/heads/main": c}, servers: []*server{s}})
}
