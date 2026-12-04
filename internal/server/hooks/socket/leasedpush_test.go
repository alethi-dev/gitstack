package socket

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// pushLease is a lease-like backend whose write keeps a push's pending
// rows: the hooks rejoin it by token, and FinishPushes deletes the rows,
// or fails with finishErr.
type pushLease struct {
	leaseFake
	finished  int
	finishErr error
}

func (p *pushLease) ForHook(token, gitDir string) (repolock.Write, error) {
	w, err := p.leaseFake.ForHook(token, gitDir)
	if err != nil {
		return nil, err
	}
	return &finishingWrite{fakeWrite: w.(*fakeWrite), p: p}, nil
}

type finishingWrite struct {
	*fakeWrite
	p *pushLease
}

func (w *finishingWrite) FinishPushes(context.Context) error {
	w.p.finished++
	return w.p.finishErr
}

// drain is every event on sub's channel now.
func drain(sub *events.Subscription) []string {
	var got []string
	for {
		select {
		case ev := <-sub.Ch():
			got = append(got, ev.Name)
		default:
			return got
		}
	}
}

// leasedManifestPush runs a manifest push of R1 and R2 on feature through
// pre-receive, the ref commit and post-receive, both hooks carrying the
// lease token of a push under a write (pushLease, whose token must be
// token), and returns the post-receive's response.
func leasedManifestPush(t *testing.T, f *meterFixture, token string) Response {
	t.Helper()
	ctx := context.Background()
	a := f.commit(t, "a.txt", "a")
	b := f.commit(t, "b.txt", "b")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")
	blob := f.hashManifest(t, &manifest.Manifest{
		Branch: "feature", BranchTip: b,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}, {ReviewID: "R2", TipSHA: b}},
	})
	req := Request{RepoPath: f.bare, GitEnv: map[string]string{gitcmd.LeaseTokenEnv: token}, Updates: []Update{
		{Old: zeroSHA, New: b, Ref: "refs/heads/feature"},
		{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
	}}
	return f.push(t, ctx, req)
}

// A post-receive inside a push's write deletes the push's pending rows
// once its work is done, and holds the push's events (the review updates
// and the BranchesMoved that meters it) until the transport has ended the
// write: nothing goes out before PublishAfterWrite, then everything once.
func TestLeasedPostReceiveHoldsItsEventsForAfterTheWrite(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	bus := events.New()
	f.rewire(func(d *pushPathDeps) { d.bus = bus })
	sub := bus.Subscribe(events.RepoTopic(repotest.ID("acme", "proj")))
	defer sub.Close()
	tok := newULID(t)
	lease := &pushLease{leaseFake: leaseFake{t: t, token: tok, dir: f.bare}}
	defer repolock.Use(lease)()

	out := leasedManifestPush(t, f, tok)
	if out.ExitCode != 0 {
		t.Fatalf("push: exit %d stderr %q", out.ExitCode, out.Stderr)
	}
	if lease.finished != 1 {
		t.Fatalf("FinishPushes ran %d times, want once", lease.finished)
	}
	if lease.ended != lease.joined {
		t.Fatalf("joined the write %d times, ended %d", lease.joined, lease.ended)
	}
	for _, id := range []string{"R1", "R2"} {
		if rev, _, err := storetest.LoadReview(context.Background(), f.bare, id); err != nil || len(rev.Patchsets) != 1 {
			t.Fatalf("%s: %+v %v; want its first patchset recorded", id, rev, err)
		}
	}
	if got := drain(sub); len(got) != 0 {
		t.Fatalf("events went out inside the push's write: %v", got)
	}
	if got := f.used(t); got != 0 {
		t.Fatalf("metered %d inside the push's write; want 0", got)
	}

	PublishAfterWrite(context.Background(), tok)
	if got, want := drain(sub), []string{"review.updated", "review.updated", "review.stack_changed"}; !slices.Equal(got, want) {
		t.Errorf("events after the write %v, want %v", got, want)
	}
	if got := f.used(t); got != 1 {
		t.Errorf("metered %d; want the push once", got)
	}
	PublishAfterWrite(context.Background(), tok)
	if got := drain(sub); len(got) != 0 {
		t.Errorf("a second PublishAfterWrite published %v", got)
	}
}

// A post-receive whose delete of the push's rows fails (the lease lost)
// holds nothing: the rows stay, and the replay that finishes the push
// publishes its events, so they never go out twice.
func TestLeasedPostReceiveThatCannotFinishPublishesNothing(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	bus := events.New()
	f.rewire(func(d *pushPathDeps) { d.bus = bus })
	sub := bus.Subscribe(events.RepoTopic(repotest.ID("acme", "proj")))
	defer sub.Close()
	tok := newULID(t)
	lease := &pushLease{leaseFake: leaseFake{t: t, token: tok, dir: f.bare}, finishErr: errors.New("lease lost")}
	defer repolock.Use(lease)()

	if out := leasedManifestPush(t, f, tok); out.ExitCode != 0 {
		t.Fatalf("push: exit %d stderr %q", out.ExitCode, out.Stderr)
	}
	PublishAfterWrite(context.Background(), tok)
	if got := drain(sub); len(got) != 0 {
		t.Errorf("published %v for a push whose rows were not deleted", got)
	}
	if got := f.used(t); got != 0 {
		t.Errorf("metered %d; want 0, the replay meters it", got)
	}
}

// A hook that finishes after the transport ended the push's write (receive-
// pack was killed by its timeout, or the client hung up, while the hook's
// handler went on) publishes its events at once: nothing would collect
// them later.
func TestLeasedPostReceiveAfterTheWriteEndedPublishesAtOnce(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	bus := events.New()
	f.rewire(func(d *pushPathDeps) { d.bus = bus })
	sub := bus.Subscribe(events.RepoTopic(repotest.ID("acme", "proj")))
	defer sub.Close()
	tok := newULID(t)
	lease := &pushLease{leaseFake: leaseFake{t: t, token: tok, dir: f.bare}}
	defer repolock.Use(lease)()

	// The transport ended the write and published what was held: nothing.
	PublishAfterWrite(context.Background(), tok)
	if out := leasedManifestPush(t, f, tok); out.ExitCode != 0 {
		t.Fatalf("push: exit %d stderr %q", out.ExitCode, out.Stderr)
	}
	if got, want := drain(sub), []string{"review.updated", "review.updated", "review.stack_changed"}; !slices.Equal(got, want) {
		t.Errorf("events of the late hook %v, want %v at once", got, want)
	}
	if got := f.used(t); got != 1 {
		t.Errorf("metered %d; want the push once", got)
	}
	heldEvents.mu.Lock()
	h := heldEvents.m[tok]
	heldEvents.mu.Unlock()
	if h == nil || len(h.publish) != 0 {
		t.Errorf("held for the ended write: %+v", h)
	}
}

// Pre-receive under a write holds its catch-up's events too: a push whose
// post-receive never ran is recorded by the next push's pre-receive, and
// what that recorded goes out only once the next push's write has ended.
func TestLeasedPreReceiveHoldsItsCatchUpEvents(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	bus := events.New()
	f.rewire(func(d *pushPathDeps) { d.bus = bus })
	sub := bus.Subscribe(events.RepoTopic(repotest.ID("acme", "proj")))
	defer sub.Close()
	ctx := context.Background()
	a := f.commit(t, "a.txt", "a")
	b := f.commit(t, "b.txt", "b")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")
	lease := &pushLease{leaseFake: leaseFake{t: t, dir: f.bare}}
	defer repolock.Use(lease)()
	push := func(tok, pushID string, updates []Update) {
		t.Helper()
		lease.token = tok
		req := Request{RepoPath: f.bare, Updates: updates,
			GitEnv: map[string]string{gitcmd.LeaseTokenEnv: tok, PushTokenEnv: pushID}}
		if out := f.preReceive(t, ctx, req); out.ExitCode != 0 {
			t.Fatalf("pre-receive %s: exit %d stderr %q", pushID, out.ExitCode, out.Stderr)
		}
		applyUpdateRefs(t, f.bare, updates)
	}

	// Push 1's post-receive never ran; its receive-pack exited and the
	// transport ended its write.
	tok1 := newULID(t)
	blob1 := f.hashManifest(t, &manifest.Manifest{Branch: "feature", BranchTip: a,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}}})
	push(tok1, "push-1", []Update{
		{Old: b, New: a, Ref: "refs/heads/feature"},
		{Old: zeroSHA, New: blob1, Ref: "refs/gitstack/branches/feature/manifest"},
	})
	PublishAfterWrite(ctx, tok1)
	if got := drain(sub); len(got) != 0 {
		t.Fatalf("push 1 published %v with no post-receive", got)
	}

	tok2 := newULID(t)
	blob2 := f.hashManifest(t, &manifest.Manifest{Branch: "feature", BranchTip: b,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}, {ReviewID: "R2", TipSHA: b}}})
	push(tok2, "push-2", []Update{
		{Old: a, New: b, Ref: "refs/heads/feature"},
		{Old: blob1, New: blob2, Ref: "refs/gitstack/branches/feature/manifest"},
	})
	if rev, _, err := storetest.LoadReview(ctx, f.bare, "R1"); err != nil || len(rev.Patchsets) != 1 {
		t.Fatalf("R1 after push 2's pre-receive: %+v %v; want push 1 caught up", rev, err)
	}
	if got := drain(sub); len(got) != 0 {
		t.Fatalf("the catch-up's events went out inside push 2's write: %v", got)
	}
	PublishAfterWrite(ctx, tok2)
	if got := drain(sub); !slices.Contains(got, "review.updated") {
		t.Errorf("events after push 2's write %v, want the catch-up's review update", got)
	}
}
