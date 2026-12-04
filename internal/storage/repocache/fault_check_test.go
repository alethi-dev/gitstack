package repocache

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
)

// The fault-injection suite's shared ending (fault_test.go): what must
// hold after any fault, whatever the scenario. The design's test is "a
// refusal or a retry, never a ref pointing at a missing object"; this
// checks that and the rest of what a fault must not break:
//
//  1. The truth is whole: the repo rebuilt from the bucket and Postgres
//     alone passes the daily integrity check (every ref's object is in a
//     pack, everything it reaches is there and well formed, no unresolved
//     ref anomaly), and every file in the bucket is named by a pack row
//     or an upload record, so the orphan sweep can delete what a failed
//     write left.
//  2. Nothing the client was told succeeded is missing: each acked ref
//     holds its value, and each acked object is in the bucket.
//  3. A fresh cache filled from the bucket matches the ref rows exactly,
//     and so does every surviving cache of the scenario once synced.
//  4. The repo takes the next write on every one of those servers, within
//     the time a dead holder's lease takes to expire: no lease, line or
//     cache is left wedged. The write moves the scenario's own ref (main,
//     unless it names another) on top of the truth's value, so a cache
//     wrong about that ref is refused, and creates a fresh one. It then
//     keeps the truth whole.
//  5. No pending-push row is left, unless the scenario expects some: a
//     push whose post-receive never ran is finished by the next write
//     (replay.go) on a server that replays.

// faultWant is what a scenario knows the truth must hold.
type faultWant struct {
	// acked are the refs a client was told were written, with the value
	// it was told ("" for a delete), that nothing the client was told of
	// later moved.
	acked map[string]string
	// stored are objects a client was told are stored.
	stored []string
	// servers are the scenario's in-process servers still running, with
	// their caches. Each must sync to the truth and take the next write.
	servers []*server
	// pending is the number of pending-push rows the scenario leaves.
	pending int
	// probe is the scenario's own ref, which the next write moves on top
	// of wherever the truth has it; "" is refs/heads/main.
	probe string
	// replay, when set, finishes pending pushes on the fresh server too
	// (the scenario's servers carry their own).
	replay *replayRecorder
}

// checkFault runs the shared ending on repo.
func (e *env) checkFault(t *testing.T, repo string, want faultWant) {
	t.Helper()
	ctx := context.Background()
	e.healBucket()

	// 1. The truth rebuilt from the bucket and Postgres alone.
	rep, err := CheckIntegrityFull(ctx, e.refs, e.objs, repo, t.TempDir())
	if err != nil {
		t.Fatalf("invariant 1: the truth is not whole: %v", err)
	}
	if len(rep.Unrecorded) > 0 {
		t.Fatalf("invariant 1: bucket files no pack row or upload record names (no sweep can delete them): %v", rep.Unrecorded)
	}

	// 2. What the client was told.
	truth, version := e.truth(t, repo)
	for name, target := range want.acked {
		if got := truth[name]; got != target {
			t.Fatalf("invariant 2: acked %s = %s, the row holds %q (version %d)", name, orAbsent(target), got, version)
		}
	}

	// 3. A fresh cache, and the scenario's own.
	fresh := e.server(t, "fresh", serverOpts{replay: want.replay, replayAfter: replayAfterOf(want.replay)})
	if _, err := fresh.m.Sync(ctx, repo); err != nil {
		t.Fatalf("invariant 3: a fresh cache cannot fill from the bucket: %v", err)
	}
	e.wantMatch(t, repo, dirOf(fresh, repo))
	plain(t, dirOf(fresh, repo), "", "fsck", "--connectivity-only", "--no-dangling", "--no-progress")
	if len(want.stored) > 0 {
		out := plain(t, dirOf(fresh, repo), strings.Join(want.stored, "\n")+"\n", "cat-file", "--batch-check=%(objectname) %(objecttype)")
		if strings.Contains(out, " missing") {
			t.Fatalf("invariant 2: acked objects missing from the bucket:\n%s", out)
		}
	}
	for _, s := range want.servers {
		if _, err := s.m.Sync(ctx, repo); err != nil {
			t.Fatalf("invariant 3: %s's cache cannot sync: %v", s.m.opts.Holder, err)
		}
		e.wantMatch(t, repo, dirOf(s, repo))
		plain(t, dirOf(s, repo), "", "fsck", "--connectivity-only", "--no-dangling", "--no-progress")
	}

	// 4. The next write, on every server.
	own := want.probe
	if own == "" {
		own = "refs/heads/main"
	}
	for i, s := range append([]*server{fresh}, want.servers...) {
		e.probeWrite(t, s, repo, own, fmt.Sprintf("refs/heads/fault-probe-%d", i))
	}
	if _, err := CheckIntegrity(ctx, e.refs, e.objs, repo, t.TempDir()); err != nil {
		t.Fatalf("invariant 4: the truth after the next write: %v", err)
	}

	// 5. Pending pushes.
	rows, err := e.refs.PendingPushes(ctx, repo, -time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != want.pending {
		t.Fatalf("invariant 5: %d pending-push rows, want %d: %+v", len(rows), want.pending, rows)
	}
}

// probeWrite is the next write a fault must not stop: take the lease
// (waiting out a dead holder's), move own, the ref the scenario wrote, on
// top of its value in the truth and create the fresh ref probe, each
// through the commit step, and end without a lost lease.
func (e *env) probeWrite(t *testing.T, s *server, repo, own, probe string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	w, err := s.m.BeginWrite(ctx, repo, WriteOptions{})
	if err != nil {
		t.Fatalf("invariant 4: the repo takes no next write on %s: %v", s.m.opts.Holder, err)
	}
	truth, _ := e.truth(t, repo)
	old := truth[own]
	if got := cacheRefsOf(t, w.Dir())[own]; got != old {
		w.End(context.Background())
		t.Fatalf("invariant 4: %s's cache starts the write with %s = %q, the truth has %q", s.m.opts.Holder, own, got, old)
	}
	moved := commitIn(t, w.Dir(), old, map[string]string{"probe-" + probe: own}, "probe "+own)
	fresh := commitIn(t, w.Dir(), "", map[string]string{"probe": probe}, "probe")
	expect := old
	if expect == "" {
		expect = zeroOID
	}
	for _, args := range [][]string{{"update-ref", own, moved, expect}, {"update-ref", probe, fresh, zeroOID}} {
		if r := s.run(t, w, w.Dir(), "", args...); r.code != 0 {
			w.End(context.Background())
			t.Fatalf("invariant 4: the next write on %s is refused: git %v: exit %d %s (%v)", s.m.opts.Holder, args, r.code, r.err, w.Refusal())
		}
	}
	if err := w.End(context.Background()); err != nil {
		t.Fatalf("invariant 4: the next write on %s ended with %v", s.m.opts.Holder, err)
	}
	if got, _ := e.truth(t, repo); got[own] != moved || got[probe] != fresh {
		t.Fatalf("invariant 4: the next write on %s did not land", s.m.opts.Holder)
	}
}

// replayAfterOf is the ReplayAfter of a server that replays with rec:
// any age, so a scenario never waits on Postgres's clock.
func replayAfterOf(rec *replayRecorder) time.Duration {
	if rec == nil {
		return 0
	}
	return -time.Hour
}

// healBucket clears every fault the scenario set on the bucket.
// failSuffix is a BeforePut hook that fails the puts of keys ending in
// suffix.
func failSuffix(suffix string) func(key string) error {
	return func(key string) error {
		if strings.HasSuffix(key, suffix) {
			return fmt.Errorf("%w: put %s", objstore.ErrInjected, key)
		}
		return nil
	}
}

func (e *env) healBucket() {
	f := e.objs
	f.SetLatency(0)
	f.FailPuts(0)
	f.FailGets(0)
	f.FailLists(0)
	f.CorruptGets(0)
	f.BeforePut(nil)
	f.AfterPut(nil)
	f.BeforeGet(nil)
	f.AfterList(nil)
}
