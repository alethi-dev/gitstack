package repocache

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// Fault injection, the lease (docs/design/2026-10-17-cloud-storage.md,
// Testing: "lose the lease in the middle of a land and of a push; two
// servers pushing the same repo"). These run in process: the fault comes
// from outside the writer (another server takes its lease, or its
// renewals stop while it is paused), and what matters is how the writer,
// still running, is stopped. A writer that lost its lease is refused at
// its next ref change, by the fencing check in Postgres when it does not
// know yet, or before its next git command starts once it does; and the
// operation's End reports the loss (repolock.ErrLost).

// steal frees a writer's lease behind its back, as its expiry would while
// it is paused: the next server to ask takes it, and the writer is not
// told.
func (e *env) steal(t *testing.T, l refstore.Lease) {
	t.Helper()
	ctx := context.Background()
	if err := e.refs.ReleaseLease(ctx, l); err != nil {
		t.Fatal(err)
	}
}

// moveMain writes a commit on top of main through s, as another server's
// push would, and returns it.
func (e *env) moveMain(t *testing.T, s *server, repo, file string) string {
	t.Helper()
	w := s.begin(t, repo)
	defer end(t, w)
	old := cacheRefsOf(t, w.Dir())["refs/heads/main"]
	c := commitIn(t, w.Dir(), old, map[string]string{file: file}, "moved by "+file)
	s.must(t, w, "", "update-ref", "refs/heads/main", c, old)
	return c
}

// The lease lost in the middle of a land, each way a writer loses it.
func TestFaultLeaseLostDuringALand(t *testing.T) {
	// Stolen before the base moves: the writer does not know. Its pin is
	// in, another server moves main to a commit the bucket already holds
	// (so it uploads nothing, and the writer's cache still has every
	// object the truth stores), and the land's base compare-and-swap
	// reaches Postgres, whose fencing check refuses it for the lost lease
	// before any of the land's later steps run.
	t.Run("stolen before the base moves", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		// The writer never renews: it is paused.
		a := e.server(t, "a", serverOpts{renew: time.Hour})
		b := e.server(t, "b", serverOpts{})
		repo := e.newRepo(t)
		fixture := e.landFixture(t, a, repo)
		plan, err := planLand(t.Context(), dirOf(a, repo))
		if err != nil {
			t.Fatal(err)
		}
		l := NewLocker(a.m)
		w := acquire(t, l, repo)
		mustUnder(t, w, plan.steps[0]...)
		e.steal(t, w.(*leasedWrite).w.Lease())
		wb := b.begin(t, repo)
		b.must(t, wb, "", "update-ref", "refs/heads/main", fixture["c1"], fixture["c0"])
		end(t, wb)

		if r := gitUnder(t, w, plan.steps[1]...); !hookRefused(r) {
			t.Fatalf("the base CAS under a stolen lease: exit %d, want a hook refusal\n%s", r.code, r.err)
		}
		lw := w.(*leasedWrite).w
		var ref *Refusal
		err = lw.Refusal()
		if !errors.As(err, &ref) || ref.Reason != ReasonLeaseLost || !errors.Is(err, refstore.ErrLeaseLost) ||
			!strings.Contains(err.Error(), "(epoch ") {
			t.Fatalf("refusal %v, want %q from the fencing check (refstore.ErrLeaseLost, naming the epoch)", err, ReasonLeaseLost)
		}
		// The land knows now: its next step never starts.
		if r := gitUnder(t, w, plan.steps[2]...); r.code != -1 || !strings.Contains(r.err, "lease lost") {
			t.Fatalf("the land's next step after the refusal: exit %d %q", r.code, r.err)
		}
		endLost(t, w)
		e.checkFault(t, repo, faultWant{
			acked:   map[string]string{"refs/heads/main": fixture["c1"], landPinR2Rebase: plan.after[landPinR2Rebase]},
			servers: []*server{a, b},
		})
	})

	// Expired after the base moved: the writer paused past its lease. The
	// expiry is made, not waited for: the lease is freed in Postgres and
	// the writer's own view of it put in the past, as a pause longer than
	// the TTL leaves both. The land's after-steps (the stack branch, the
	// manifest) never start, and the truth keeps the base moved with the
	// stack behind it, which the land journal finishes (ReconcilePending,
	// in review data).
	t.Run("expired after the base moved", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		a := e.server(t, "a", serverOpts{renew: time.Hour})
		repo := e.newRepo(t)
		before := e.landFixture(t, a, repo)
		plan, err := planLand(t.Context(), dirOf(a, repo))
		if err != nil {
			t.Fatal(err)
		}
		l := NewLocker(a.m)
		w := acquire(t, l, repo)
		mustUnder(t, w, plan.steps[0]...)
		mustUnder(t, w, plan.steps[1]...)
		h := w.(*leasedWrite).w.hold
		e.steal(t, h.Lease())
		h.hmu.Lock()
		h.validUntil = time.Now().Add(-time.Second)
		h.hmu.Unlock()
		if r := gitUnder(t, w, plan.steps[2]...); r.code != -1 || !strings.Contains(r.err, "lease lost") {
			t.Fatalf("the land's next step after the expiry: exit %d %q", r.code, r.err)
		}
		endLost(t, w)
		e.checkFault(t, repo, faultWant{
			acked: map[string]string{
				landPinR2Rebase: plan.after[landPinR2Rebase], "refs/heads/main": plan.after["refs/heads/main"],
				"refs/heads/topic": before["c2"], landManifest: before["manifest"],
			},
			servers: []*server{a},
		})
	})
}

// porcelain parses git push --porcelain's ref lines: ref -> flag (" "
// fast-forward, "*" new, "+" forced, "-" deleted, "=" up to date, "!"
// rejected or failed).
func porcelain(out string) map[string]string {
	flags := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.SplitN(l, "\t", 3)
		if len(f) < 2 || len(f[0]) != 1 {
			continue
		}
		if _, to, ok := strings.Cut(f[1], ":"); ok {
			flags[to] = f[0]
		}
	}
	return flags
}

// push runs pushCommand from src into w's cache on s, and returns the
// porcelain flags and the result.
func (s *server) push(t *testing.T, w *Write, src string, refspecs ...string) (map[string]string, result) {
	t.Helper()
	cmd := pushCommand(context.Background(), src, s.hooks, w, refspecs...)
	r := finish(t, cmd, "")
	return porcelain(r.out), r
}

// The lease lost in the middle of a push.
func TestFaultLeaseLostDuringAPush(t *testing.T) {
	// Between the upload and the transaction: the server stalls with the
	// pack uploaded, another server takes the lease and writes, and the
	// push's transaction is fenced off. The client hears its push failed,
	// the truth never sees it, and the upload is an orphan its record
	// lets the sweep delete.
	t.Run("between upload and transaction", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		atUpload, resume := make(chan struct{}), make(chan struct{})
		var once sync.Once
		a := e.server(t, "a", serverOpts{renew: time.Hour, cs: []CommitStepOption{WithCrashPoints(func(p CrashPoint) error {
			if p == CrashAfterUpload {
				once.Do(func() {
					close(atUpload)
					<-resume
				})
			}
			return nil
		})}})
		b := e.server(t, "b", serverOpts{})
		repo := e.newRepo(t)
		c0 := e.seedMain(t, b, repo)
		src := e.clientOf(t, b, repo)
		c1 := commitIn(t, src, c0, map[string]string{"pushed": "1"}, "pushed")
		plain(t, src, "", "update-ref", "refs/heads/main", c1)

		w := a.begin(t, repo)
		type pushed struct {
			flags map[string]string
			r     result
		}
		done := make(chan pushed, 1)
		go func() {
			flags, r := a.push(t, w, src, "refs/heads/main")
			done <- pushed{flags, r}
		}()
		<-atUpload
		e.steal(t, w.Lease())
		cb := e.moveMain(t, b, repo, "b")
		close(resume)
		got := <-done
		if got.r.code == 0 || got.flags["refs/heads/main"] == " " {
			t.Fatalf("a push fenced off was reported landed: exit %d %v\n%s", got.r.code, got.flags, got.r.err)
		}
		var ref *Refusal
		if err := w.Refusal(); !errors.As(err, &ref) || ref.Reason != ReasonLeaseLost {
			t.Fatalf("refusal %v, want %q", err, ReasonLeaseLost)
		}
		end(t, w)
		if n := len(e.orphans(t, repo)); n != 2 {
			t.Fatalf("%d orphan files, want the push's .pack and .idx", n)
		}
		e.checkFault(t, repo, faultWant{acked: map[string]string{"refs/heads/main": cb}, servers: []*server{a, b}})
	})

	// Between two refs of a push without --atomic: git 2.39 gives each
	// ref its own transaction, so the first commits, the lease goes, and
	// the second is refused, which kills receive-pack before it reports:
	// the client hears nothing of either ref, though the first landed.
	// Later git batches the push into one transaction, which commits
	// whole or not at all. Either way every ref the client was told
	// landed is in the truth, and no ref it was told failed is. (gs push
	// always sends --atomic.)
	t.Run("between two refs", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		stall, resume := make(chan struct{}), make(chan struct{})
		var once sync.Once
		a := e.server(t, "a", serverOpts{renew: time.Hour, cs: []CommitStepOption{WithCrashPoints(func(p CrashPoint) error {
			if p == CrashAfterCommit {
				once.Do(func() {
					close(stall)
					<-resume
				})
			}
			return nil
		})}})
		b := e.server(t, "b", serverOpts{})
		repo := e.newRepo(t)
		c0 := e.seedMain(t, b, repo)
		src := e.clientOf(t, b, repo)
		c1 := commitIn(t, src, c0, map[string]string{"one": "1"}, "one")
		c2 := commitIn(t, src, c0, map[string]string{"two": "2"}, "two")
		plain(t, src, "", "update-ref", "refs/heads/one", c1)
		plain(t, src, "", "update-ref", "refs/heads/two", c2)

		w := a.begin(t, repo)
		type pushed struct {
			flags map[string]string
			r     result
		}
		done := make(chan pushed, 1)
		go func() {
			flags, r := a.push(t, w, src, "refs/heads/one", "refs/heads/two")
			done <- pushed{flags, r}
		}()
		<-stall
		e.steal(t, w.Lease())
		close(resume)
		got := <-done
		// The transactions that committed wrote pending-push rows, which
		// the lost lease cannot delete: they are left for the next holder.
		left := len(w.PendingPushes())
		if err := w.FinishPushes(context.Background()); !errors.Is(err, refstore.ErrLeaseLost) && left > 0 {
			t.Fatalf("finishing pushes under a lost lease: %v", err)
		}
		end(t, w)
		truth, _ := e.truth(t, repo)
		acked := map[string]string{"refs/heads/main": c0}
		for ref, want := range map[string]string{"refs/heads/one": c1, "refs/heads/two": c2} {
			switch got.flags[ref] {
			case "*":
				acked[ref] = want
			case "!":
				if truth[ref] != "" {
					t.Fatalf("%s was refused to the client but is in the truth at %s", ref, truth[ref])
				}
			}
		}
		e.checkFault(t, repo, faultWant{acked: acked, servers: []*server{a, b}, pending: left})
	})
}

// Two servers pushing the same repo at once, through receive-pack and the
// real hook stub. The lease serializes the pushes; each starts from a
// cache synced under it, so a client whose push is no longer a fast
// forward is told so, fetches and tries again. In the end every push a
// client was told landed is in main's history, and each client's own
// branch holds its last push.
func TestFaultTwoServersPushOneRepo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	servers := []*server{e.server(t, "a", serverOpts{}), e.server(t, "b", serverOpts{})}
	repo := e.newRepo(t)
	c0 := e.seedMain(t, servers[0], repo)
	const rounds = 4

	var mu sync.Mutex
	var landed []string
	branches := map[string]string{}
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for i, s := range servers {
		src := e.clientOf(t, s, repo)
		branch := fmt.Sprintf("refs/heads/client-%d", i)
		wg.Go(func() {
			for r := range rounds {
				for attempt := 1; ; attempt++ {
					// Fetch main from this client's server, build on it.
					h, err := s.m.Open(context.Background(), repo)
					if err != nil {
						errs <- err
						return
					}
					fetch := finish(t, gitAt(src, "fetch", "--quiet", h.Dir(), "+refs/heads/main:refs/heads/main"), "")
					h.Close()
					if fetch.code != 0 {
						errs <- fmt.Errorf("client %d fetch: %s", i, fetch.err)
						return
					}
					base := strings.TrimSpace(finish(t, gitAt(src, "rev-parse", "refs/heads/main"), "").out)
					c := commitIn(t, src, base, map[string]string{fmt.Sprintf("c%d-%d", i, r): "x"}, fmt.Sprintf("client %d round %d", i, r))
					finish(t, gitAt(src, "update-ref", "refs/heads/main", c), "")
					finish(t, gitAt(src, "update-ref", branch, c), "")

					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					w, err := s.m.BeginWrite(ctx, repo, WriteOptions{})
					cancel()
					if err != nil {
						errs <- err
						return
					}
					flags, res := s.push(t, w, src, "--atomic", "refs/heads/main", "+"+branch+":"+branch)
					// Post-receive's work is done once it ends.
					if err := w.FinishPushes(context.Background()); err != nil {
						errs <- err
						return
					}
					if err := w.End(context.Background()); err != nil {
						errs <- err
						return
					}
					if res.code == 0 {
						mu.Lock()
						landed = append(landed, c)
						branches[branch] = c
						mu.Unlock()
						break
					}
					if flags["refs/heads/main"] != "!" || attempt > 20 {
						errs <- fmt.Errorf("client %d round %d: exit %d %v\n%s", i, r, res.code, flags, res.err)
						return
					}
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	truth, _ := e.truth(t, repo)
	main := truth["refs/heads/main"]
	fresh := e.server(t, "check", serverOpts{})
	sync1(t, fresh, repo)
	for _, c := range append(landed, c0) {
		if r := finish(t, gitAt(dirOf(fresh, repo), "merge-base", "--is-ancestor", c, main), ""); r.code != 0 {
			t.Fatalf("acked push %s is not in main's history", c)
		}
	}
	if n := strings.TrimSpace(finish(t, gitAt(dirOf(fresh, repo), "rev-list", "--count", main), "").out); n != fmt.Sprint(2*rounds+1) {
		t.Fatalf("main has %s commits, want %d", n, 2*rounds+1)
	}
	e.checkFault(t, repo, faultWant{acked: branches, stored: landed, servers: servers})
}

// gitAt is a plain git command in the repo at dir (no lease, no hooks).
func gitAt(dir string, args ...string) *exec.Cmd {
	return gitcmd.Command(context.Background(), gitcmd.Options{GitDir: dir, Env: ident}, args...)
}

// outlive keeps w's own view of its lease live for an hour, whatever the
// database says: a server that did not run while the database's clock
// moved on (a virtual machine's clock jumps ahead when its host wakes from
// sleep) still counts its lease live.
func outlive(w *Write) {
	w.hmu.Lock()
	w.validUntil = time.Now().Add(time.Hour)
	w.hmu.Unlock()
}

// The lease expires by the database's clock while the writer still counts
// it live. The writer is refused, and the refusal says the lease expired,
// and how long ago by the database's clock, once: from the fencing check
// when the writer does not know yet, and from the renewal that found out
// when it does, before its next git command starts.
func TestFaultLeaseExpiresByTheDatabasesClock(t *testing.T) {
	t.Run("the fence refuses", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		a := e.server(t, "a", serverOpts{ttl: time.Second, renew: time.Hour})
		repo := e.newRepo(t)
		w := a.begin(t, repo)
		outlive(w)
		c := commitIn(t, w.Dir(), "", map[string]string{"f": "1"}, "c")
		time.Sleep(1200 * time.Millisecond)
		r := a.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c)
		if !hookRefused(r) {
			t.Fatalf("update-ref past the expiry: exit %d, want a hook refusal\n%s", r.code, r.err)
		}
		if !strings.Contains(r.err, "commit step refused: write lease lost: refstore: write lease lost: "+repo+" (epoch 1): expired ") ||
			!strings.Contains(r.err, "ago by the database's clock") {
			t.Fatalf("git was told:\n%s\nwant the fence's refusal saying the lease expired by the database's clock", r.err)
		}
		if _, err := w.end(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a renewal finds out", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		a := e.server(t, "a", serverOpts{ttl: time.Second, renew: 1500 * time.Millisecond})
		repo := e.newRepo(t)
		w := a.begin(t, repo)
		outlive(w)
		<-w.renewed
		err := w.Err()
		if !errors.Is(err, refstore.ErrLeaseLost) || !strings.HasPrefix(err.Error(), "a renewal was refused: refstore: write lease lost: "+repo+" (epoch 1): expired ") ||
			!strings.Contains(err.Error(), "ago by the database's clock") || strings.Count(err.Error(), "write lease lost") != 1 {
			t.Fatalf("Err = %v, want the renewal's refusal saying the lease expired, once", err)
		}
		// The write knows: its next git command never starts.
		c := commitIn(t, w.Dir(), "", map[string]string{"f": "1"}, "c")
		if r := a.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c); r.code != -1 || !strings.Contains(r.err, "a renewal was refused") {
			t.Fatalf("update-ref after the renewal found out: exit %d %q", r.code, r.err)
		}
		if _, err := w.end(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}
