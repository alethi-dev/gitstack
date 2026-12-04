package storagecore_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/contracttest"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/oklog/ulid/v2"
)

// A server killed in the middle of a push under the storage core, as the
// fault-injection suite kills one (docs/design/2026-10-17-cloud-storage.md,
// "Fault injection, as built"): the server runs in a child process (this
// test binary, run as one), stops at the chosen point of the push, and the
// test kills its whole process group with SIGKILL, so the server and every
// git and hook it started die at once. What the child published goes to
// a file, which outlives it. Then the test's own server, on the same truth,
// takes the repo's next write, waiting out the dead server's lease.
//
// A push's events go out at most once and never twice: killed after its
// post-receive deleted its rows and before the events went out, they are
// lost and no replay brings them back; killed before the rows were
// deleted, the next write replays the push and publishes them once.

const childArg = "__storagecore_child"

// Where the child stops.
const (
	// holdAfterFinish stops once post-receive has deleted the push's
	// pending rows, before its events are held for after the write
	// (socket.SetPushFinishedHook).
	holdAfterFinish = "after-finish"
	// holdBeforeFinish stops in post-receive before the rows are deleted:
	// when it asks the app for the mirror's failures.
	holdBeforeFinish = "before-finish"
)

type childConfig struct {
	DB     string        `json:"db"`
	Bucket string        `json:"bucket"`
	Root   string        `json:"root"`
	Holder string        `json:"holder"`
	RepoID string        `json:"repo_id"`
	Name   string        `json:"name"`
	TTL    time.Duration `json:"ttl"`
	Hold   string        `json:"hold"`
	Events string        `json:"events"`
}

type childEvent struct {
	Ev  string `json:"ev"`
	URL string `json:"url,omitempty"`
	Err string `json:"err,omitempty"`
}

func say(ev childEvent) {
	b, _ := json.Marshal(ev)
	fmt.Println(string(b))
}

// runChild is the child server: it installs the storage core on the
// test's truth, serves the repo over smart HTTP, says where, and waits to
// be killed. It returns only on a setup failure.
func runChild(arg string) int {
	var cfg childConfig
	if err := json.Unmarshal([]byte(arg), &cfg); err != nil {
		say(childEvent{Ev: "error", Err: err.Error()})
		return 2
	}
	hold := func() {
		say(childEvent{Ev: "hold"})
		select {}
	}
	app := &fileApp{Callbacks: contracttest.NewCallbacks(), path: cfg.Events}
	switch cfg.Hold {
	case holdAfterFinish:
		socket.SetPushFinishedHook(hold)
	case holdBeforeFinish:
		app.beforeMirror = hold
	}
	ctx := context.Background()
	s, err := startServer(ctx, serverConfig{
		DB: cfg.DB, Bucket: cfg.Bucket, Root: cfg.Root, Holder: cfg.Holder,
		LeaseTTL: cfg.TTL, Callbacks: app,
	})
	if err != nil {
		say(childEvent{Ev: "error", Err: err.Error()})
		return 2
	}
	repo := gitserver.RepoIDFor(cfg.RepoID, "acme", cfg.Name)
	srv := httptest.NewServer(gitHandler(s.tr, repo, func(string, ...any) {}))
	say(childEvent{Ev: "ready", URL: srv.URL + "/repo.git"})
	select {}
}

// fileApp is the child's app: it appends every BranchesMoved to a file,
// as "<repo id> <branch>" lines, which the test reads once the child is
// dead.
type fileApp struct {
	*contracttest.Callbacks
	path         string
	beforeMirror func()
	mu           sync.Mutex
}

func (a *fileApp) Publish(ctx context.Context, ev gitserver.Event) error {
	if bm, ok := ev.(gitserver.BranchesMoved); ok {
		a.mu.Lock()
		f, err := os.OpenFile(a.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			for _, m := range bm.Moves {
				fmt.Fprintf(f, "%s %s\n", bm.Repo.ID, m.Branch)
			}
			f.Close()
		}
		a.mu.Unlock()
	}
	return a.Callbacks.Publish(ctx, ev)
}

func (a *fileApp) AuthorizeStack(context.Context, gitserver.RepoID, string, string) (gitserver.Verdict, error) {
	return gitserver.Verdict{Allow: true}, nil
}

func (a *fileApp) MirrorFailures(ctx context.Context, repo gitserver.RepoID) ([]gitserver.MirrorFailure, error) {
	if a.beforeMirror != nil {
		a.beforeMirror()
	}
	return a.Callbacks.MirrorFailures(ctx, repo)
}

// filed counts the child's BranchesMoved of repo that moved branch.
func filed(t *testing.T, path string, repo gitserver.RepoID, branch string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), repo.ID+" "+branch+"\n")
}

// child is a running child server.
type child struct {
	t      *testing.T
	cmd    *exec.Cmd
	events chan childEvent
	stderr *bytes.Buffer
	done   chan struct{}
}

func startChild(t *testing.T, cfg childConfig) *child {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The child's scratch (its hook socket's folder, an empty volume) in
	// a short folder the test removes: a unix socket path must stay
	// short, and a killed child cleans nothing up.
	tmp, err := os.MkdirTemp("", "gsk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	cmd := exec.Command(bin, childArg, string(raw))
	cmd.Env = append(os.Environ(), "TMPDIR="+tmp)
	// A process group of its own, so the kill takes every git and hook
	// the child started with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	c := &child{t: t, cmd: cmd, events: make(chan childEvent, 16), stderr: &bytes.Buffer{}, done: make(chan struct{})}
	cmd.Stderr = &lockedWriter{w: c.stderr}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(c.events)
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			var ev childEvent
			if json.Unmarshal(sc.Bytes(), &ev) == nil {
				c.events <- ev
			}
		}
	}()
	go func() {
		cmd.Wait()
		close(c.done)
	}()
	t.Cleanup(c.kill)
	return c
}

// await waits for the child to say ev.
func (c *child) await(ev string) childEvent {
	c.t.Helper()
	timeout := time.After(60 * time.Second)
	for {
		select {
		case got, ok := <-c.events:
			if !ok {
				c.t.Fatalf("child exited before %q\nstderr:\n%s", ev, c.stderr)
			}
			if got.Ev == "error" {
				c.t.Fatalf("child failed before %q: %s", ev, got.Err)
			}
			if got.Ev == ev {
				return got
			}
		case <-timeout:
			c.t.Fatalf("child: no %q within a minute\nstderr:\n%s", ev, c.stderr)
		}
	}
}

// kill sends SIGKILL to the child's process group and waits for the child
// to be gone. Killing it twice is harmless.
func (c *child) kill() {
	syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	<-c.done
}

type lockedWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// killMidPush pushes a branch to a child server over the storage core,
// kills the child at hold, then takes the repo's next write on the test's
// own server, and returns how often the push's BranchesMoved went out in
// all, and how many pending rows the kill left.
func killMidPush(t *testing.T, hold string) (published, left int) {
	t.Helper()
	h := newHarness(t)
	repo := newRepo("killed")
	h.create(repo)
	work := newClient(t)
	mustClient(t, work, "push", "--quiet", h.serve(repo), "main")

	events := t.TempDir() + "/events"
	c := startChild(t, childConfig{
		DB: pgtest.URL(t), Bucket: h.bucket, Root: t.TempDir(), Holder: "child-" + ulid.Make().String(),
		RepoID: repo.ID, Name: repo.Name, TTL: 3 * time.Second, Hold: hold, Events: events,
	})
	url := c.await("ready").URL
	mustClient(t, work, "checkout", "--quiet", "-b", "feature")
	tip := commitFile(t, work, "f.txt", "f\n")
	push := exec.Command("git", "push", "--quiet", url, "HEAD:refs/heads/feature")
	push.Dir = work
	push.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	if err := push.Start(); err != nil {
		t.Fatal(err)
	}
	c.await("hold")
	c.kill()
	push.Wait()

	if got := h.truth(repo)["refs/heads/feature"]; got != tip {
		t.Fatalf("the truth's feature = %q, want %s: the push's refs committed before its post-receive", got, tip)
	}
	left = h.pending(repo)
	// The next write waits out the dead server's lease, and replays what
	// it left.
	h.write(repo)
	if n := h.pending(repo); n != 0 {
		t.Errorf("%d pending rows after the next write", n)
	}
	h.write(repo)
	h.whole(repo)
	return moved(h.app.Events(), repo, "feature") + filed(t, events, repo, "feature"), left
}

// Killed after post-receive deleted the push's rows and before its events
// went out: the events are lost, once, and nothing replays the push.
func TestFaultKillBetweenFinishPushesAndPublish(t *testing.T) {
	published, left := killMidPush(t, holdAfterFinish)
	if left != 0 {
		t.Errorf("the kill left %d pending rows; post-receive had deleted them", left)
	}
	if published != 0 {
		t.Errorf("the push's BranchesMoved went out %d times, want none: its events died with the server", published)
	}
}

// Killed in post-receive before the push's rows were deleted: the next
// write replays the push and publishes its events once.
func TestFaultKillBeforeFinishPushes(t *testing.T) {
	published, left := killMidPush(t, holdBeforeFinish)
	if left != 1 {
		t.Errorf("the kill left %d pending rows, want the push's", left)
	}
	if published != 1 {
		t.Errorf("the push's BranchesMoved went out %d times, want once, from the replay", published)
	}
}
