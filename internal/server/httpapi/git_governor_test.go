package httpapi

import (
	"context"
	"errors"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// tinyGitLimits returns a governor config with no queueing so overflow is
// rejected immediately — deterministic for unit tests.
func tinyGitLimits() gitLimits {
	return gitLimits{
		MaxProcesses:    2,
		MaxPerRepo:      2,
		MaxPerPrincipal: 2,
		MaxQueued:       4,
		QueueWait:       0,
	}
}

func mustAcquire(t *testing.T, g *gitGovernor, repo, principal string) func() {
	t.Helper()
	release, err := g.acquire(context.Background(), repo, principal)
	if err != nil {
		t.Fatalf("acquire(%s, %s): %v", repo, principal, err)
	}
	return release
}

func TestGitGovernorGlobalCapRejectsAndRecovers(t *testing.T) {
	t.Parallel()
	g := newGitGovernor(tinyGitLimits())
	r1 := mustAcquire(t, g, "a/one", "user:u1")
	r2 := mustAcquire(t, g, "b/two", "user:u2")

	// Global pool (2) is spent; a third principal/repo is still rejected.
	if _, err := g.acquire(context.Background(), "c/three", "user:u3"); !errors.Is(err, errGitOverloaded) {
		t.Fatalf("over-global acquire err = %v; want errGitOverloaded", err)
	}
	if m := g.metrics(); m.Active != 2 || m.Rejected != 1 {
		t.Fatalf("metrics = %+v; want Active=2 Rejected=1", m)
	}

	// Recovery: releasing a slot lets new work in.
	r1()
	r3 := mustAcquire(t, g, "c/three", "user:u3")
	r3()
	r2()
	if m := g.metrics(); m.Active != 0 || m.Queued != 0 || m.Completed != 3 {
		t.Fatalf("post-drain metrics = %+v; want Active=0 Queued=0 Completed=3", m)
	}
}

func TestGitGovernorPerRepoCap(t *testing.T) {
	t.Parallel()
	l := tinyGitLimits()
	l.MaxProcesses = 8
	l.MaxPerRepo = 1
	g := newGitGovernor(l)

	release := mustAcquire(t, g, "a/hot", "user:u1")
	if _, err := g.acquire(context.Background(), "a/hot", "user:u2"); !errors.Is(err, errGitOverloaded) {
		t.Fatalf("same-repo acquire err = %v; want errGitOverloaded", err)
	}
	// A different repo is unaffected.
	other := mustAcquire(t, g, "b/cold", "user:u2")
	other()
	// Recovery on the hot repo after release.
	release()
	r := mustAcquire(t, g, "a/hot", "user:u2")
	r()
}

func TestGitGovernorPerPrincipalCap(t *testing.T) {
	t.Parallel()
	l := tinyGitLimits()
	l.MaxProcesses = 8
	l.MaxPerPrincipal = 1
	g := newGitGovernor(l)

	release := mustAcquire(t, g, "a/one", "ip:203.0.113.9")
	if _, err := g.acquire(context.Background(), "b/two", "ip:203.0.113.9"); !errors.Is(err, errGitOverloaded) {
		t.Fatalf("same-principal acquire err = %v; want errGitOverloaded", err)
	}
	// A different principal is unaffected.
	other := mustAcquire(t, g, "b/two", "user:u9")
	other()
	release()
	r := mustAcquire(t, g, "b/two", "ip:203.0.113.9")
	r()
}

func TestGitGovernorQueueWaitsForSlot(t *testing.T) {
	t.Parallel()
	l := tinyGitLimits()
	l.MaxProcesses = 1
	l.QueueWait = 5 * time.Second
	g := newGitGovernor(l)

	release := mustAcquire(t, g, "a/one", "user:u1")
	got := make(chan error, 1)
	go func() {
		r, err := g.acquire(context.Background(), "b/two", "user:u2")
		if err == nil {
			r()
		}
		got <- err
	}()
	// Wait until the second acquire is parked in the queue, then free the
	// slot: the queued request must complete well inside QueueWait.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if m := g.metrics(); m.Queued == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second acquire never queued")
		}
		time.Sleep(time.Millisecond)
	}
	release()
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("queued acquire err = %v; want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued acquire did not complete after release")
	}
}

// TestGitGovernorPerRepoBurstQueuesInsteadOfFailing: with QueueWait
// enabled, a burst over the per-repo cap waits for capacity rather than
// getting an immediate 503 — legitimate parallel fetches of one repo
// (CI fanout) succeed once earlier ones finish.
func TestGitGovernorPerRepoBurstQueuesInsteadOfFailing(t *testing.T) {
	t.Parallel()
	l := tinyGitLimits()
	l.MaxProcesses = 8
	l.MaxPerRepo = 1
	l.QueueWait = 5 * time.Second
	g := newGitGovernor(l)

	release := mustAcquire(t, g, "a/hot", "user:u1")
	got := make(chan error, 1)
	go func() {
		r, err := g.acquire(context.Background(), "a/hot", "user:u2")
		if err == nil {
			r()
		}
		got <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if m := g.metrics(); m.Queued == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second acquire never queued")
		}
		time.Sleep(time.Millisecond)
	}
	release()
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("queued same-repo acquire err = %v; want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued same-repo acquire did not complete after release")
	}
}

func TestGitGovernorQueueDepthCapRejects(t *testing.T) {
	t.Parallel()
	l := tinyGitLimits()
	l.MaxProcesses = 1
	l.MaxPerRepo = 8
	l.MaxPerPrincipal = 8
	l.MaxQueued = 1
	l.QueueWait = 5 * time.Second
	g := newGitGovernor(l)

	release := mustAcquire(t, g, "a/one", "user:u1")
	// Fill the queue with one waiter.
	done := make(chan struct{})
	go func() {
		r, err := g.acquire(context.Background(), "a/one", "user:u2")
		if err == nil {
			r()
		}
		close(done)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if m := g.metrics(); m.Queued == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("waiter never queued")
		}
		time.Sleep(time.Millisecond)
	}
	// Queue is full — the next acquire is rejected immediately.
	if _, err := g.acquire(context.Background(), "a/one", "user:u3"); !errors.Is(err, errGitOverloaded) {
		t.Fatalf("over-queue acquire err = %v; want errGitOverloaded", err)
	}
	release()
	<-done
}

func TestGitGovernorCanceledContextRejects(t *testing.T) {
	t.Parallel()
	l := tinyGitLimits()
	l.MaxProcesses = 1
	l.QueueWait = 5 * time.Second
	g := newGitGovernor(l)

	release := mustAcquire(t, g, "a/one", "user:u1")
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.acquire(ctx, "b/two", "user:u2"); !errors.Is(err, errGitOverloaded) {
		t.Fatalf("canceled acquire err = %v; want errGitOverloaded", err)
	}
	if m := g.metrics(); m.Queued != 0 {
		t.Fatalf("Queued = %d after canceled acquire; want 0", m.Queued)
	}
}

func TestGitGovernorReleaseIsIdempotent(t *testing.T) {
	t.Parallel()
	l := tinyGitLimits()
	l.MaxProcesses = 1
	g := newGitGovernor(l)
	release := mustAcquire(t, g, "a/one", "user:u1")
	release()
	release() // must not double-free the slot or underflow counters
	if m := g.metrics(); m.Active != 0 || m.Completed != 1 {
		t.Fatalf("metrics = %+v; want Active=0 Completed=1", m)
	}
	r := mustAcquire(t, g, "a/one", "user:u1")
	r()
}

// newGovernedGitServer mirrors newGitTestServerPublic but also returns the
// *Server so the test can swap in a tiny-capped governor.
func newGovernedGitServer(t *testing.T) (*httptest.Server, *Server) {
	t.Helper()
	root := repocachetest.Root(t)
	if err := repotest.CreateWithOptions(root, "tester", "demo", repo.CreateOptions{Seed: true}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: root}
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	uid, _ := ulid.New()
	if err := us.Add(context.Background(), users.User{
		ULID: uid, Handle: "tester", DisplayName: "tester",
		CreatedAt: "2026-07-11T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	rps := registry.NewPostgresStore(sqlDB)
	if err := rps.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("tester", "demo"),
		Namespace: "tester", Name: "demo", OwnerULID: uid,
		CreatedAt:  "2026-07-11T00:00:00Z",
		Visibility: registry.VisibilityPublic,
	}); err != nil {
		t.Fatal(err)
	}
	sess := sessions.NewStore(nil)
	ds := devices.NewPostgresStore(sqlDB)
	s, err := New(cfg, "test-token", us, rps, sess, ds, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, s
}

// TestGitHTTPOverloadReturns503AndRecovers proves the transport surface is
// bounded end-to-end: with the global pool held, an anonymous fetch of a
// public repo gets an explicit 503 + Retry-After, and succeeds again once
// the slot frees.
func TestGitHTTPOverloadReturns503AndRecovers(t *testing.T) {
	t.Parallel()
	ts, srv := newGovernedGitServer(t)
	srv.gitGov = newGitGovernor(gitLimits{
		MaxProcesses: 1, MaxPerRepo: 1, MaxPerPrincipal: 1, MaxQueued: 0, QueueWait: 0,
	})

	// Hold the only slot, as if a slow upload-pack were running.
	release, err := srv.gitGov.acquire(context.Background(), "other/repo", "user:someone")
	if err != nil {
		t.Fatal(err)
	}

	res, err := http.Get(ts.URL + "/tester/demo.git/info/refs?service=git-upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503 while pool is held", res.StatusCode)
	}
	if got := res.Header.Get("Retry-After"); got == "" {
		t.Error("503 without Retry-After header")
	}

	// Recovery: releasing the slot lets the same request through.
	release()
	res2, err := http.Get(ts.URL + "/tester/demo.git/info/refs?service=git-upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res2.Body)
	res2.Body.Close()
	if res2.StatusCode != http.StatusOK {
		t.Fatalf("post-release status = %d; want 200", res2.StatusCode)
	}
	// Completed=2: the directly held slot plus the successful fetch.
	if m := srv.gitGov.metrics(); m.Rejected != 1 || m.Completed != 2 || m.Active != 0 {
		t.Fatalf("metrics = %+v; want Rejected=1 Completed=2 Active=0", m)
	}
}
