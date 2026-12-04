package repocache

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// replayRecorder is a ReplayFunc that does what the hook socket's replay
// does, in small: it rejoins the write it runs under by the token, as a
// hook does, writes a ref of its own there (post-receive writes patchset
// pins), records the push, and hands back a publish that checks no write
// holds the repo any more (the app's handlers write the repo back).
type replayRecorder struct {
	t *testing.T

	mu       sync.Mutex
	managers []*Manager
	pushes   []PendingPush
	// published are the ids of the pushes whose publish ran.
	published []string
	// fail makes the next replay fail before it does anything.
	fail error
}

func (r *replayRecorder) bind(m *Manager) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.managers = append(r.managers, m)
}

// replayRef is the ref a replay of push writes.
func replayRef(push string) string { return "refs/gitstack/replayed/" + push }

func (r *replayRecorder) replay(ctx context.Context, dir, token string, p PendingPush) (func(context.Context), error) {
	r.mu.Lock()
	fail := r.fail
	r.fail = nil
	managers := slices.Clone(r.managers)
	r.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	var w *Write
	var m *Manager
	for _, mm := range managers {
		if found, err := mm.WriteForHook(token, dir); err == nil {
			w, m = found, mm
			break
		}
	}
	if w == nil {
		return nil, errors.New("no write holds the replay's token")
	}
	target := ""
	for _, u := range p.Refs {
		if u.New != "" {
			target = u.New
		}
	}
	if target != "" {
		cmd := gitcmd.Command(w.Context(ctx), gitcmd.Options{GitDir: dir}, "update-ref", replayRef(p.ID), target)
		if out, err := cmd.CombinedOutput(); err != nil {
			return nil, errors.New("replay update-ref: " + err.Error() + ": " + string(out))
		}
	}
	r.mu.Lock()
	r.pushes = append(r.pushes, p)
	r.mu.Unlock()
	return func(ctx context.Context) {
		// No write may hold the repo now: a held one would keep this
		// waiting.
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		next, _, err := m.beginWrite(wctx, w.c.repoID, WriteOptions{})
		if err != nil {
			r.t.Errorf("publish ran while a write held the repo: %v", err)
		} else {
			next.End(ctx)
		}
		r.mu.Lock()
		r.published = append(r.published, p.ID)
		r.mu.Unlock()
	}, nil
}

func (r *replayRecorder) seen() ([]PendingPush, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.pushes), slices.Clone(r.published)
}

// leavePendingPush pushes a new commit on main into repo through s's
// receive-pack under a write that ends without finishing the push, as a
// server that died before post-receive would leave it: the refs are in
// the truth and the row is pending. It returns the pushed commit.
func (e *env) leavePendingPush(t *testing.T, s *server, repo, parent string) string {
	t.Helper()
	w := s.begin(t, repo)
	src := filepath.Join(t.TempDir(), "src.git")
	plain(t, "", "", "clone", "--quiet", "--bare", w.Dir(), src)
	c := commitIn(t, src, parent, map[string]string{"pushed": parent}, "pushed")
	plain(t, src, "", "update-ref", "refs/heads/main", c)
	cmd := pushCommand(context.Background(), src, s.hooks, w, "refs/heads/main")
	if r := finish(t, cmd, ""); r.code != 0 {
		t.Fatalf("push: exit %d\n%s", r.code, r.err)
	}
	if len(w.PendingPushes()) != 1 {
		t.Fatalf("the push left %d pending rows, want 1", len(w.PendingPushes()))
	}
	end(t, w)
	return c
}

// scopeReplay limits s's replay pass to this test's repos: the database
// is the package's, shared by every test.
func (e *env) scopeReplay(s *server) {
	s.m.pendingRepos = func(ctx context.Context, age time.Duration) ([]string, error) {
		all, err := e.refs.PendingPushRepos(ctx, age)
		if err != nil {
			return nil, err
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		return slices.DeleteFunc(all, func(id string) bool { return !slices.Contains(e.repos, id) }), nil
	}
}

func (e *env) pendingRows(t *testing.T, repo string) []refstore.Pending {
	t.Helper()
	rows, err := e.refs.PendingPushes(context.Background(), repo, -time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// The next write finishes a push whose post-receive never ran: it runs
// the replay under its own write, with the push's refs and environment,
// deletes the row, publishes once no write holds the repo, and then
// hands its operation a write as usual. Once is all: the next write
// finds nothing to do.
func TestNextWriteReplaysAPendingPush(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rec := &replayRecorder{t: t}
	s := e.server(t, "a", serverOpts{replay: rec, replayAfter: -time.Hour})
	repo := e.newRepo(t)
	c0 := e.seedMain(t, s, repo)
	c1 := e.leavePendingPush(t, s, repo, c0)

	w := s.begin(t, repo)
	pushes, published := rec.seen()
	if len(pushes) != 1 || len(published) != 1 || published[0] != pushes[0].ID {
		t.Fatalf("replays %+v, published %v; want one each\n%s", pushes, published, s.log)
	}
	p := pushes[0]
	if want := []refstore.Update{{Name: "refs/heads/main", Old: c0, New: c1}}; !slices.Equal(p.Refs, want) {
		t.Errorf("replayed refs %+v, want %+v", p.Refs, want)
	}
	if want := map[string]string{"GITSTACK_PUSHER_ULID": testPusher, "GITSTACK_REPO_ID": repo}; !maps.Equal(p.Env, want) {
		t.Errorf("replayed env %v, want %v", p.Env, want)
	}
	if rows := e.pendingRows(t, repo); len(rows) != 0 {
		t.Fatalf("pending rows after the replay: %+v", rows)
	}
	if got := cacheRefsOf(t, w.Dir())[replayRef(p.ID)]; got != c1 {
		t.Errorf("the write's cache has the replay's ref at %q, want %s", got, c1)
	}
	// The operation's write works as any other.
	c2 := commitIn(t, w.Dir(), c1, map[string]string{"after": "1"}, "after")
	s.must(t, w, "", "update-ref", "refs/heads/main", c2, c1)
	end(t, w)
	if truth, _ := e.truth(t, repo); truth["refs/heads/main"] != c2 || truth[replayRef(p.ID)] != c1 {
		t.Fatalf("truth %v", truth)
	}

	end(t, s.begin(t, repo))
	if pushes, _ := rec.seen(); len(pushes) != 1 {
		t.Fatalf("a push replayed %d times, want once", len(pushes))
	}
	e.wantIntact(t, repo)
}

// A row younger than ReplayAfter is left alone: its writer may still be
// running the push's post-receive.
func TestAYoungPendingPushIsLeftAlone(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rec := &replayRecorder{t: t}
	s := e.server(t, "a", serverOpts{replay: rec, replayAfter: time.Hour})
	repo := e.newRepo(t)
	e.leavePendingPush(t, s, repo, e.seedMain(t, s, repo))
	end(t, s.begin(t, repo))
	e.scopeReplay(s)
	if n := s.m.ReplayPending(context.Background()); n != 0 {
		t.Errorf("the replay pass wrote %d repos, want none", n)
	}
	if pushes, _ := rec.seen(); len(pushes) != 0 {
		t.Fatalf("a young push replayed: %+v", pushes)
	}
	if rows := e.pendingRows(t, repo); len(rows) != 1 {
		t.Fatalf("%d pending rows, want the young one", len(rows))
	}
}

// A write never replays a row of its own: those are its operation's to
// finish (FinishPushes).
func TestAWriteDoesNotReplayItsOwnPush(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rec := &replayRecorder{t: t}
	s := e.server(t, "a", serverOpts{replay: rec, replayAfter: -time.Hour})
	repo := e.newRepo(t)
	c0 := e.seedMain(t, s, repo)
	w := s.begin(t, repo)
	defer end(t, w)
	src := filepath.Join(t.TempDir(), "src.git")
	plain(t, "", "", "clone", "--quiet", "--bare", w.Dir(), src)
	plain(t, src, "", "update-ref", "refs/heads/main", commitIn(t, src, c0, map[string]string{"own": "1"}, "own"))
	if r := finish(t, pushCommand(context.Background(), src, s.hooks, w, "refs/heads/main"), ""); r.code != 0 {
		t.Fatalf("push: exit %d\n%s", r.code, r.err)
	}
	if publish := s.m.replay(context.Background(), w); len(publish) != 0 {
		t.Fatalf("the write replayed its own push")
	}
	if pushes, _ := rec.seen(); len(pushes) != 0 {
		t.Fatalf("replays %+v, want none", pushes)
	}
	if err := w.FinishPushes(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A replay that cannot run leaves the row, and the write still goes to
// its operation; the next write finishes the push.
func TestAFailedReplayKeepsTheRow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rec := &replayRecorder{t: t, fail: errors.New("post-receive could not run")}
	s := e.server(t, "a", serverOpts{replay: rec, replayAfter: -time.Hour})
	repo := e.newRepo(t)
	e.leavePendingPush(t, s, repo, e.seedMain(t, s, repo))

	w := s.begin(t, repo)
	if rows := e.pendingRows(t, repo); len(rows) != 1 {
		t.Fatalf("%d pending rows after a failed replay, want 1", len(rows))
	}
	end(t, w)
	end(t, s.begin(t, repo))
	if pushes, published := rec.seen(); len(pushes) != 1 || len(published) != 1 {
		t.Fatalf("after a retry: replays %+v, published %v; want one each\n%s", pushes, published, s.log)
	}
	if rows := e.pendingRows(t, repo); len(rows) != 0 {
		t.Fatalf("pending rows after the retry: %+v", rows)
	}
}

// A repo no write comes to has its pushes finished by the replay pass
// (ReplayJob), on another server than the one that left them.
func TestReplayPendingFinishesAnIdleRepo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	e.leavePendingPush(t, a, repo, e.seedMain(t, a, repo))

	rec := &replayRecorder{t: t}
	b := e.server(t, "b", serverOpts{replay: rec, replayAfter: -time.Hour})
	e.scopeReplay(b)
	if n := b.m.ReplayPending(context.Background()); n < 1 {
		t.Fatalf("the replay pass wrote %d repos", n)
	}
	if pushes, published := rec.seen(); len(pushes) != 1 || len(published) != 1 {
		t.Fatalf("replays %+v, published %v; want one each\n%s", pushes, published, b.log)
	}
	if rows := e.pendingRows(t, repo); len(rows) != 0 {
		t.Fatalf("pending rows after the pass: %+v", rows)
	}
	e.wantIntact(t, repo)
}

// The replay pass waits for one repo's lease only so long: a repo whose
// lease another server holds is left for the next pass, and the pass
// finishes the other repos' pushes meanwhile.
func TestReplayPendingSkipsARepoWhoseLeaseIsHeld(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.server(t, "a", serverOpts{})
	held, free := e.newRepo(t), e.newRepo(t)
	e.leavePendingPush(t, a, held, e.seedMain(t, a, held))
	e.leavePendingPush(t, a, free, e.seedMain(t, a, free))
	holder := a.begin(t, held)

	rec := &replayRecorder{t: t}
	b := e.server(t, "b", serverOpts{replay: rec, replayAfter: -time.Hour})
	e.scopeReplay(b)
	// The bound is on the wait for the held repo's lease alone: the free
	// repo's cold sync and replay, which -race slows several times over,
	// run past it.
	b.m.replayRepoTimeout = 2 * time.Second
	start := time.Now()
	if n := b.m.ReplayPending(context.Background()); n != 1 {
		t.Fatalf("the pass wrote %d repos, want the free one", n)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("the pass took %s behind a held lease", took)
	}
	pushes, _ := rec.seen()
	if len(pushes) != 1 || pushes[0].Env["GITSTACK_REPO_ID"] != free {
		t.Fatalf("replays %+v, want the free repo's push alone\n%s", pushes, b.log)
	}
	if rows := e.pendingRows(t, held); len(rows) != 1 {
		t.Fatalf("%d pending rows on the held repo, want its push left", len(rows))
	}

	end(t, holder)
	if n := b.m.ReplayPending(context.Background()); n != 1 {
		t.Fatalf("the next pass wrote %d repos, want the held one", n)
	}
	if rows := e.pendingRows(t, held); len(rows) != 0 {
		t.Fatalf("pending rows on the once-held repo after the next pass: %+v", rows)
	}
}

// New refuses a ReplayAfter shorter than the lease's TTL: a writer whose
// lease lapsed may still be running the push's post-receive. A negative
// one, for tests, replays any age.
func TestNewRefusesAShortReplayAfter(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	opts := Options{Root: t.TempDir(), Refs: e.refs, Objects: e.objs, Holder: "short", HooksDir: t.TempDir(),
		LeaseTTL: 30 * time.Second, ReplayAfter: 10 * time.Second}
	if _, err := New(context.Background(), opts); err == nil {
		t.Fatal("New took a ReplayAfter shorter than the lease's TTL")
	}
	for _, after := range []time.Duration{30 * time.Second, -time.Hour, 0} {
		opts.ReplayAfter, opts.Root = after, t.TempDir()
		if _, err := New(context.Background(), opts); err != nil {
			t.Fatalf("New with ReplayAfter %s: %v", after, err)
		}
	}
}
