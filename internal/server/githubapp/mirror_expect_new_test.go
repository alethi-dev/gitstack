package githubapp

import (
	"context"
	"strings"
	"testing"
	"time"
)

// An update whose lease is its own target says the git side already put that
// tip on GitHub (a land's synchronous push, a catch-up to GitHub's tip). The
// queue records it as confirmed without pushing: by the time it runs GitHub
// may have moved on again, and a push would then report a failure for a tip
// GitHub did take.
func TestMirrorExpectEqualsNewRecordsWithoutPushing(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	gp := &gatedProvider{localProvider: testProvider(m).(*localProvider)}
	setTestProvider(m, gp)
	landed := commitChildOn(t, source, base, "landed")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", landed)
	// GitHub took the land, then moved on before the queue got to it.
	mustGit(t, "", "--git-dir", source, "push", target, landed+":refs/heads/main")
	later := commitChildOn(t, target, landed, "made on github")
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/main", later)

	if err := mirrorSync(t, m, rec, RefUpdate{Old: base, New: landed, Ref: "refs/heads/main", Expect: landed}); err != nil {
		t.Fatalf("outcome = %v; want ok", err)
	}
	if n := gp.calls.Load(); n != 0 {
		t.Errorf("pushes = %d; want none", n)
	}
	if got := m.KnownTips(context.Background(), rec)["refs/heads/main"]; got != landed {
		t.Errorf("known tip = %s; want %s", got, landed)
	}
	rows, err := m.Repos.ListGitHubMirrorRefStatus(context.Background(), "dev", "repo")
	if err != nil || len(rows) != 1 || rows[0].SHA != landed || rows[0].Error != "" {
		t.Errorf("rows = %+v, %v; want main clean at %s", rows, err, landed)
	}
	if got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/main")); got != later {
		t.Errorf("GitHub main = %s; want left at %s", got, later)
	}
}

// Coalescing keeps that meaning only while the target is the leased tip: a
// queued push folded into a land's confirmed tip is a no-op, and a later
// update folded into the confirmed one pushes, leased on it.
func TestMirrorCoalescesAroundConfirmedTip(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	gp := &gatedProvider{localProvider: testProvider(m).(*localProvider), gate: make(chan struct{})}
	setTestProvider(m, gp)
	other := commitChildOn(t, source, base, "other")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/other", other)
	x := commitChildOn(t, source, base, "x")
	landed := commitChildOn(t, source, x, "landed")
	next := commitChildOn(t, source, landed, "next")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", next)
	mustGit(t, "", "--git-dir", source, "push", target, landed+":refs/heads/main")

	// hold parks the queue on a push of another branch, so the updates
	// enqueued meanwhile wait in pending and coalesce.
	hold := func() {
		t.Helper()
		before := gp.calls.Load()
		m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: "", New: other, Ref: "refs/heads/other"}})
		for deadline := time.Now().Add(5 * time.Second); gp.calls.Load() == before; {
			if time.Now().After(deadline) {
				t.Fatal("held push never started")
			}
			time.Sleep(time.Millisecond)
		}
	}

	hold()
	queued := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: base, New: x, Ref: "refs/heads/main", Expect: base}})
	land := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: x, New: landed, Ref: "refs/heads/main", Expect: landed}})
	gp.gate <- struct{}{}
	if out := waitTicket(t, queued[0]); out.Err != nil || out.SHA != landed {
		t.Fatalf("coalesced = %+v; want ok at %s", out, landed)
	}
	waitTicket(t, land[0])
	if n := gp.calls.Load(); n != 1 {
		t.Errorf("pushes = %d; want only the held one", n)
	}

	hold()
	land = m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: x, New: landed, Ref: "refs/heads/main", Expect: landed}})
	after := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{Old: landed, New: next, Ref: "refs/heads/main"}})
	gp.gate <- struct{}{}
	gp.gate <- struct{}{}
	if out := waitTicket(t, after[0]); out.Err != nil || out.SHA != next {
		t.Fatalf("later update = %+v; want pushed at %s", out, next)
	}
	waitTicket(t, land[0])
	if got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/main")); got != next {
		t.Errorf("GitHub main = %s; want %s", got, next)
	}
}
