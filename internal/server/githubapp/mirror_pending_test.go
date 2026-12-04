package githubapp

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

// outcomeLog records OnOutcome calls.
type outcomeLog struct {
	mu   sync.Mutex
	seen []string
}

func (l *outcomeLog) hook(_ registry.Repo, ref, sha string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	state := "ok"
	if err != nil {
		state = "failed"
	}
	l.seen = append(l.seen, ref+"@"+sha+" "+state)
}

func (l *outcomeLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.seen...)
}

func waitStarted(t *testing.T, gp *gatedProvider, n int32) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); gp.calls.Load() < n; {
		if time.Now().After(deadline) {
			t.Fatalf("push %d never started", n)
		}
		time.Sleep(time.Millisecond)
	}
}

// A queued push is marked pending at its tip from the moment it is queued,
// marked pushing once the worker starts it, and cleared after its outcome
// is recorded, which OnOutcome then reports once.
func TestMirrorPendingMarkerFollowsPush(t *testing.T) {
	m, rec, source, _, base := leaseRepo(t)
	gp := &gatedProvider{localProvider: testProvider(m).(*localProvider), gate: make(chan struct{})}
	setTestProvider(m, gp)
	var log outcomeLog
	m.OnOutcome = log.hook

	c1 := commitChildOn(t, source, base, "c1")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feat", c1)
	if _, ok := m.PendingPush(rec, "feat"); ok {
		t.Fatal("pending before anything was queued")
	}
	tickets := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: ZeroSHA, New: c1, Ref: "refs/heads/feat"}})
	if p, ok := m.PendingPush(rec, "feat"); !ok || p.SHA != c1 {
		t.Fatalf("after enqueue: pending = %+v, %v; want %s", p, ok, c1)
	}
	waitStarted(t, gp, 1)
	if p, ok := m.PendingPush(rec, "feat"); !ok || p.SHA != c1 || !p.Pushing {
		t.Fatalf("while pushing: pending = %+v, %v; want pushing %s", p, ok, c1)
	}
	gp.gate <- struct{}{}
	if out := waitTicket(t, tickets[0]); out.Err != nil {
		t.Fatal(out.Err)
	}
	m.WaitIdle(context.Background())
	if p, ok := m.PendingPush(rec, "feat"); ok {
		t.Fatalf("after the push: pending = %+v; want none", p)
	}
	if got := log.all(); len(got) != 1 || got[0] != "refs/heads/feat@"+c1+" ok" {
		t.Fatalf("outcomes = %v; want one success at %s", got, c1)
	}
}

// An update that coalesces into a queued push moves the marker to its tip,
// and the push still running for an older tip does not clear it.
func TestMirrorPendingMarkerFollowsCoalescedTip(t *testing.T) {
	m, rec, source, _, base := leaseRepo(t)
	gp := &gatedProvider{localProvider: testProvider(m).(*localProvider), gate: make(chan struct{})}
	setTestProvider(m, gp)

	c1 := commitChildOn(t, source, base, "c1")
	c2 := commitChildOn(t, source, c1, "c2")
	c3 := commitChildOn(t, source, c2, "c3")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", c3)
	ctx := context.Background()
	t1 := m.EnqueueRepo(ctx, rec, []RefUpdate{{Old: base, New: c1, Ref: "refs/heads/main"}})
	waitStarted(t, gp, 1)
	m.EnqueueRepo(ctx, rec, []RefUpdate{{Old: c1, New: c2, Ref: "refs/heads/main"}})
	t3 := m.EnqueueRepo(ctx, rec, []RefUpdate{{Old: c2, New: c3, Ref: "refs/heads/main"}})
	if p, ok := m.PendingPush(rec, "main"); !ok || p.SHA != c3 || p.Pushing {
		t.Fatalf("coalesced: pending = %+v, %v; want queued %s", p, ok, c3)
	}
	gp.gate <- struct{}{}
	waitTicket(t, t1[0])
	if p, ok := m.PendingPush(rec, "main"); !ok || p.SHA != c3 {
		t.Fatalf("after the older push: pending = %+v, %v; want %s still", p, ok, c3)
	}
	gp.gate <- struct{}{}
	waitTicket(t, t3[0])
	m.WaitIdle(ctx)
	if p, ok := m.PendingPush(rec, "main"); ok {
		t.Fatalf("after the coalesced push: pending = %+v; want none", p)
	}
}

// A failed push clears its marker too, after recording the failure, and
// OnOutcome reports it with its error.
func TestMirrorPendingMarkerClearsOnFailure(t *testing.T) {
	m, rec, source, _, base := leaseRepo(t)
	setTestProvider(m, &flakyProvider{localProvider: testProvider(m).(*localProvider), failures: 1})
	var log outcomeLog
	m.OnOutcome = log.hook

	c1 := commitChildOn(t, source, base, "c1")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feat", c1)
	tickets := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: ZeroSHA, New: c1, Ref: "refs/heads/feat"}})
	if out := waitTicket(t, tickets[0]); out.Err == nil {
		t.Fatal("push succeeded; want the provider's failure")
	}
	m.WaitIdle(context.Background())
	if p, ok := m.PendingPush(rec, "feat"); ok {
		t.Fatalf("pending = %+v after a failed push; want none", p)
	}
	if _, errMsg, found := mirrorRefRow(t, m, "refs/heads/feat"); !found || errMsg == "" {
		t.Fatalf("status row = (found=%v, err=%q); want the failure recorded", found, errMsg)
	}
	if got := log.all(); len(got) != 1 || got[0] != "refs/heads/feat@"+c1+" failed" {
		t.Fatalf("outcomes = %v; want one failure", got)
	}
}

// A marker whose push was lost (the process stopped mid-push) stops reading
// as pending once mirrorPendingTTL passes.
func TestMirrorPendingMarkerExpires(t *testing.T) {
	m, rec, source, _, base := leaseRepo(t)
	gp := &gatedProvider{localProvider: testProvider(m).(*localProvider), gate: make(chan struct{})}
	setTestProvider(m, gp)
	var mu sync.Mutex
	clock := time.Now()
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	m.Now = now
	m.Pending = ttlstore.NewMemory(now, ttlstore.Options[PendingPush]{})

	c1 := commitChildOn(t, source, base, "c1")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feat", c1)
	tickets := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: ZeroSHA, New: c1, Ref: "refs/heads/feat"}})
	waitStarted(t, gp, 1)
	mu.Lock()
	clock = clock.Add(mirrorPendingTTL + time.Second)
	mu.Unlock()
	if p, ok := m.PendingPush(rec, "feat"); ok {
		t.Fatalf("pending = %+v past its TTL; want none", p)
	}
	gp.gate <- struct{}{}
	waitTicket(t, tickets[0])
}

// CI request branches and deletions get no marker: there is no forge
// branch or commit to wait for.
func TestMirrorPendingSkipsCIAndDeletions(t *testing.T) {
	m, rec, source, _, base := leaseRepo(t)
	gp := &gatedProvider{localProvider: testProvider(m).(*localProvider), gate: make(chan struct{})}
	setTestProvider(m, gp)
	c1 := commitChildOn(t, source, base, "c1")
	ctx := context.Background()
	ci := m.EnqueueRepo(ctx, rec, []RefUpdate{{New: c1, Ref: CIMirrorRef("R1")}})
	del := m.EnqueueRepo(ctx, rec, []RefUpdate{{Old: base, New: ZeroSHA, Ref: "refs/heads/gone"}})
	if _, ok := m.PendingPush(rec, CIBranchPrefix+"R1"); ok {
		t.Fatal("CI request branch marked pending")
	}
	if _, ok := m.PendingPush(rec, "gone"); ok {
		t.Fatal("deletion marked pending")
	}
	gp.gate <- struct{}{}
	gp.gate <- struct{}{}
	waitTicket(t, ci[0])
	waitTicket(t, del[0])
}

// A nil Mirror (mirroring off) reports nothing pending.
func TestMirrorPendingNilMirror(t *testing.T) {
	var m *Mirror
	if _, ok := m.PendingPush(registry.Repo{Namespace: "dev", Name: "repo"}, "feat"); ok {
		t.Fatal("nil mirror reported a pending push")
	}
}
