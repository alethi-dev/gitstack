package local

import (
	"context"
	"crypto/rand"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/oklog/ulid/v2"
)

// sizeLog records the RepoSize events a Server publishes.
type sizeLog struct {
	mu     sync.Mutex
	events []gitserver.RepoSize
}

func (l *sizeLog) Publish(_ context.Context, ev gitserver.Event) error {
	if e, ok := ev.(gitserver.RepoSize); ok {
		l.mu.Lock()
		l.events = append(l.events, e)
		l.mu.Unlock()
	}
	return nil
}

func (l *sizeLog) snapshot() []gitserver.RepoSize {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]gitserver.RepoSize(nil), l.events...)
}

// waitFor polls until n events are logged.
func (l *sizeLog) waitFor(t *testing.T, n int) []gitserver.RepoSize {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := l.snapshot(); len(got) >= n {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("got %d size events; want %d", len(l.snapshot()), n)
	return nil
}

// shrinkSizeTimings makes touches settle in milliseconds.
func shrinkSizeTimings(t *testing.T, settle, interval time.Duration) {
	t.Helper()
	prev := sizeTimings
	sizeTimings.settle, sizeTimings.interval = settle, interval
	t.Cleanup(func() { sizeTimings = prev })
}

// measured is repo's size measured the way quota counts it under the
// storage core (MeasureRepo: the bytes of the truth's packs).
func measured(t *testing.T, s *Server, repo gitserver.RepoID) int64 {
	t.Helper()
	n, err := s.MeasureRepo(context.Background(), gitserver.MeasureRequest{Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Create reports the new repo's size, measured the way quota counts it;
// remeasure re-reports it after a write behind the git side's back; delete
// reports the removal.
func TestSizeReportsAcrossTheRepoLifecycle(t *testing.T) {
	ctx := context.Background()
	core := onCore(t)
	root := t.TempDir()
	log := &sizeLog{}
	s := New(root, WithPublisher(log))
	// A fresh id: the delete leaves the truth's row behind, marked deleted,
	// and no cache folder by which the core's cleanup would forget it.
	repo := gitserver.RepoIDFor(ulid.Make().String(), "dev", "sized")

	before := time.Now()
	if err := s.CreateRepo(ctx, gitserver.CreateRepoRequest{Repo: repo, Seed: true}); err != nil {
		t.Fatal(err)
	}
	got := log.snapshot()
	if want := measured(t, s, repo); len(got) != 1 || got[0].Repo != repo || got[0].Deleted || got[0].Bytes != want || got[0].At.Before(before) {
		t.Fatalf("after create: %+v; want one report of %d bytes", got, want)
	}

	// 4 KiB of noise, committed to the truth by a write of the test's own.
	extra := make([]byte, 4096)
	rand.Read(extra)
	blob := core.GitIn(t, repo.ID, nil, string(extra), "hash-object", "-w", "--stdin")
	core.Git(t, repo.ID, nil, "update-ref", "refs/extra", blob)
	rep, err := s.Repair(ctx, gitserver.RepairRequest{Repo: repo, Kind: gitserver.RepairRemeasure})
	if err != nil {
		t.Fatal(err)
	}
	got = log.snapshot()
	if want := measured(t, s, repo); len(got) != 2 || got[1].Bytes != want || got[1].Bytes <= got[0].Bytes || rep.Bytes != got[1].Bytes || !got[1].At.After(got[0].At) {
		t.Fatalf("after remeasure: %+v (report %+v); want a newer report of %d bytes", got, rep, want)
	}

	if err := s.DeleteRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	got = log.snapshot()
	if len(got) != 3 || !got[2].Deleted || got[2].Repo != repo {
		t.Fatalf("after delete: %+v; want a removal", got)
	}
	if _, err := s.Repair(ctx, gitserver.RepairRequest{Repo: repo, Kind: gitserver.RepairRemeasure}); err != gitserver.ErrRepoNotFound {
		t.Errorf("remeasure of a deleted repo = %v; want ErrRepoNotFound", err)
	}
}

// armedTouches replaces the touch timer with one the test fires itself
// (fire), so a test of the timing reads the delay a touch asked for
// instead of racing the clock.
type armedTouches struct {
	mu     sync.Mutex
	delays []time.Duration
	fns    []func()
}

func armTouchesByHand(t *testing.T) *armedTouches {
	t.Helper()
	a := &armedTouches{}
	prev := sizeAfterFunc
	sizeAfterFunc = func(d time.Duration, f func()) *time.Timer {
		a.mu.Lock()
		a.delays = append(a.delays, d)
		a.fns = append(a.fns, f)
		a.mu.Unlock()
		// A timer that never fires on its own, so Stop still works.
		return time.AfterFunc(time.Hour, func() {})
	}
	t.Cleanup(func() { sizeAfterFunc = prev })
	return a
}

// armed is how many timers touches armed, and the latest one's delay.
func (a *armedTouches) armed() (int, time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.delays) == 0 {
		return 0, 0
	}
	return len(a.delays), a.delays[len(a.delays)-1]
}

// fire runs the nth armed timer's measurement, as the timer would.
func (a *armedTouches) fire(n int) {
	a.mu.Lock()
	f := a.fns[n]
	a.mu.Unlock()
	f()
}

// Small writes schedule one measurement per burst, and later bursts wait
// out the interval since the last measurement.
func TestTouchesCoalesce(t *testing.T) {
	const settle, interval = 20 * time.Millisecond, 300 * time.Millisecond
	shrinkSizeTimings(t, settle, interval)
	touches := armTouchesByHand(t)
	onCore(t)
	ctx := context.Background()
	root := t.TempDir()
	log := &sizeLog{}
	s := New(root, WithPublisher(log))
	repo := repotest.RepoID("dev", "chatty")
	bare := repotest.Path(root, "dev", "chatty")
	if err := s.CreateRepo(ctx, gitserver.CreateRepoRequest{Repo: repo, Seed: true}); err != nil {
		t.Fatal(err)
	}
	created := log.waitFor(t, 1)[0]

	for i := 0; i < 5; i++ {
		s.SetDescription(ctx, repo, "main", "text", "01HAAAAAAAAAAAAAAAAAAAAAAA")
	}
	// The delay was asked for before this reads the clock, so it is at
	// least what is left of the interval now.
	left := time.Until(created.At.Add(interval))
	n, delay := touches.armed()
	if n != 1 {
		t.Fatalf("a burst of 5 writes armed %d timers; want 1", n)
	}
	if delay < settle || delay < left {
		t.Errorf("the touch waits %s; want at least the settle delay %s and the %s left of the interval", delay, settle, left)
	}
	if got := log.snapshot(); len(got) != 1 {
		t.Fatalf("reports before the timer fired = %d; want 1", len(got))
	}
	touches.fire(0)
	got := log.snapshot()
	if len(got) != 2 {
		t.Fatalf("a burst of 5 writes published %d reports; want 1", len(got)-1)
	}
	if want := measured(t, s, repo); got[1].Bytes != want {
		t.Errorf("settled report = %d; want %d", got[1].Bytes, want)
	}

	// A report satisfies a touch that is still waiting.
	s.SetDescription(ctx, repo, "main", "again", "01HAAAAAAAAAAAAAAAAAAAAAAA")
	if n, _ := touches.armed(); n != 2 {
		t.Fatalf("a touch after the burst armed %d timers in all; want 2", n)
	}
	s.reportSize(ctx, repo, bare)
	touches.fire(1)
	if n := len(log.snapshot()); n != 3 {
		t.Errorf("reports after a touch then a report = %d; want 3 (the touch satisfied)", n)
	}
}

// Without a publisher nothing is measured or scheduled.
func TestNoPublisherNoReports(t *testing.T) {
	onCore(t)
	root := t.TempDir()
	s := New(root)
	repo := repotest.RepoID("dev", "quiet")
	if err := s.CreateRepo(context.Background(), gitserver.CreateRepoRequest{Repo: repo}); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "dev", "quiet")
	s.touchSize(repo, bare)
	st := sizeState(sizeKey(repo, bare))
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.timer != nil || st.dirty {
		t.Error("a server without a publisher scheduled a measurement")
	}
}
