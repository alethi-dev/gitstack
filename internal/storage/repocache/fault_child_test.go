package repocache

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// A server in another process, for the fault-injection scenarios that
// need a real crash (fault_test.go). TestMain runs this test binary as
// the child when its first argument is childArg: the child opens the
// test's Postgres and bucket folder, serves its commit step on a unix
// socket behind a hooks folder of its own, takes the repo's write lease,
// and runs one scripted operation. At the hold point the test chose it
// says so on stdout and stops; the test then kills its whole process
// group with SIGKILL, so the server and every git and hook it started
// die at once, as they do when a container is killed. Nothing deferred
// runs: no End, no lease release, no aborted callback, no in-memory
// bookkeeping. Only what the child wrote to Postgres, the bucket and its
// cache folder survives.

const childArg = "__fault_child"

// The child's operations.
const (
	// opUpdate moves refs/heads/main to a new commit on top of it with
	// one update-ref.
	opUpdate = "update"
	// opLand runs landSteps against the land fixture.
	opLand = "land"
	// opPush pushes childConfig.Src's main into the cache through
	// receive-pack, as a client's git push.
	opPush = "push"
)

// Hold points beyond the commit step's CrashPoints (which name
// themselves: "after-upload", "after-commit").
const (
	// holdMidUpload stops once the .pack is in the bucket, before the
	// .idx is put.
	holdMidUpload = "mid-upload"
	// holdCommitted stops when git's committed callback arrives: the
	// cache's refs moved, the cache's version did not.
	holdCommitted = "committed"
	// holdLandStep is "land-<n>": stop after the land's nth ref update
	// committed, before the next starts.
	holdLandStep = "land-"
)

type childConfig struct {
	DB     string        `json:"db"`
	Bucket string        `json:"bucket"`
	Root   string        `json:"root"`
	Hooks  string        `json:"hooks"`
	Sock   string        `json:"sock"`
	Holder string        `json:"holder"`
	Repo   string        `json:"repo"`
	TTL    time.Duration `json:"ttl"`
	Op     string        `json:"op"`
	Hold   string        `json:"hold"`
	// Src is opPush's client repo.
	Src string `json:"src,omitempty"`
}

// childEvent is one line the child writes on stdout.
type childEvent struct {
	// Ev is "began" (the lease is held and the cache synced), "commit"
	// (Name, OID: an object the operation made), "hold" (At), "exit"
	// (Code, Err: the git command's result), "done" or "error" (Err).
	Ev   string `json:"ev"`
	Name string `json:"name,omitempty"`
	OID  string `json:"oid,omitempty"`
	At   string `json:"at,omitempty"`
	Code int    `json:"code,omitempty"`
	Err  string `json:"err,omitempty"`
}

// runChild is the child's main.
func runChild(raw string) int {
	var cfg childConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var mu sync.Mutex
	enc := json.NewEncoder(os.Stdout)
	emit := func(ev childEvent) {
		mu.Lock()
		defer mu.Unlock()
		enc.Encode(ev)
	}
	fail := func(err error) int {
		emit(childEvent{Ev: "error", Err: err.Error()})
		return 1
	}
	hold := func(at string) {
		emit(childEvent{Ev: "hold", At: at})
		select {} // until the test kills the process group
	}

	ctx := context.Background()
	refs, err := refstore.Open(ctx, cfg.DB)
	if err != nil {
		return fail(err)
	}
	dir, err := objstore.NewDir(cfg.Bucket)
	if err != nil {
		return fail(err)
	}
	objs := objstore.NewFaulty(dir)
	if cfg.Hold == holdMidUpload {
		// The pack and its index go up side by side: the index's put
		// waits for the pack to be stored, then holds before storing.
		packed := make(chan struct{})
		objs.AfterPut(func(key string) error {
			if strings.HasSuffix(key, ".pack") {
				close(packed)
			}
			return nil
		})
		objs.BeforePut(func(key string) error {
			if strings.HasSuffix(key, ".idx") {
				<-packed
				hold(holdMidUpload)
			}
			return nil
		})
	}
	m, err := New(ctx, Options{Root: cfg.Root, Refs: refs, Objects: objs, Holder: cfg.Holder,
		HooksDir: cfg.Hooks, LeaseTTL: cfg.TTL})
	if err != nil {
		return fail(err)
	}
	cs := NewCommitStep(m, WithCrashPoints(func(p CrashPoint) error {
		if string(p) == cfg.Hold {
			hold(cfg.Hold)
		}
		return nil
	}))
	ln, err := net.Listen("unix", cfg.Sock)
	if err != nil {
		return fail(err)
	}
	go http.Serve(ln, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Header.Get(HookStateHeader) == StateCommitted && cfg.Hold == holdCommitted {
			hold(holdCommitted)
		}
		cs.ServeHTTP(rw, r)
	}))

	w, err := m.BeginWrite(ctx, cfg.Repo, WriteOptions{})
	if err != nil {
		return fail(err)
	}
	emit(childEvent{Ev: "began"})
	run := func(stdin string, args ...string) (int, string) {
		cmd := gitcmd.Command(w.Context(ctx), gitcmd.Options{GitDir: w.Dir(), Env: ident}, args...)
		code, errOut := runGit(cmd, stdin)
		emit(childEvent{Ev: "exit", Code: code, Err: errOut})
		return code, errOut
	}

	switch cfg.Op {
	case opUpdate:
		parent, err := refValue(ctx, w.Dir(), "refs/heads/main")
		if err != nil {
			return fail(err)
		}
		c, err := makeCommit(ctx, w.Dir(), parent, map[string]string{"child": cfg.Holder}, "from the child")
		if err != nil {
			return fail(err)
		}
		emit(childEvent{Ev: "commit", Name: "c", OID: c})
		old := parent
		if old == "" {
			old = zeroOID
		}
		run("", "update-ref", "refs/heads/main", c, old)
	case opLand:
		plan, err := planLand(ctx, w.Dir())
		if err != nil {
			return fail(err)
		}
		for _, name := range slices.Sorted(maps.Keys(plan.made)) {
			emit(childEvent{Ev: "commit", Name: name, OID: plan.made[name]})
		}
		for i, step := range plan.steps {
			if code, _ := run("", step...); code != 0 {
				break
			}
			if cfg.Hold == fmt.Sprintf("%s%d", holdLandStep, i+1) {
				hold(cfg.Hold)
			}
		}
	case opPush:
		cmd := pushCommand(ctx, cfg.Src, cfg.Hooks, w, "refs/heads/main")
		code, errOut := runGit(cmd, "")
		emit(childEvent{Ev: "exit", Code: code, Err: errOut})
	default:
		return fail(fmt.Errorf("unknown op %q", cfg.Op))
	}
	if err := w.End(ctx); err != nil {
		return fail(err)
	}
	emit(childEvent{Ev: "done"})
	return 0
}

// pushCommand is a client's git push of refspecs from src into w's cache,
// with receive-pack run as the server runs it under the push's write: the
// lease's hooks folder, the lease token, the receive-pack mark (its
// transactions write pending-push rows), the push's pusher and repo, and
// rule 7's housekeeping off.
func pushCommand(ctx context.Context, src, hooks string, w *Write, refspecs ...string) *exec.Cmd {
	rp := "git -c core.hooksPath=" + hooks + " -c receive.autogc=false -c gc.auto=0 -c maintenance.auto=false receive-pack"
	cmd := exec.CommandContext(ctx, "git", append([]string{"push", "--porcelain", "--receive-pack=" + rp, w.Dir()}, refspecs...)...)
	cmd.Dir = src
	cmd.Env = append(gitcmd.BaseEnv(), gitcmd.LeaseTokenEnv+"="+w.Token(), ReceivePackEnv+"=1",
		"GITSTACK_PUSHER_ULID="+testPusher, "GITSTACK_REPO_ID="+w.c.repoID)
	return cmd
}

// testPusher is the pusher pushCommand's receive-pack is told of.
const testPusher = "01HZY3K7Q8W9X0V1T2S3R4P5N6"

// runGit runs cmd and returns its exit code (-1 when it never ran) and
// stderr.
func runGit(cmd *exec.Cmd, stdin string) (int, string) {
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var errb bytes.Buffer
	cmd.Stderr = &errb
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, errb.String()
	case errors.As(err, &exit):
		return exit.ExitCode(), errb.String()
	default:
		return -1, errb.String() + err.Error()
	}
}

// refValue reads one ref in a repo; "" when it is absent.
func refValue(ctx context.Context, dir, name string) (string, error) {
	have, _, err := cacheRefs(ctx, dir, []string{name})
	return have[name], err
}

// makeCommit is commitIn without a testing.T, for the child.
func makeCommit(ctx context.Context, dir, parent string, files map[string]string, msg string) (string, error) {
	tmp, err := os.MkdirTemp("", "rcidx")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	env := append(append([]string{}, ident...), "GIT_INDEX_FILE="+filepath.Join(tmp, "index"))
	g := func(stdin string, args ...string) (string, error) {
		cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: dir, Env: env}, args...)
		var out bytes.Buffer
		cmd.Stdout = &out
		if code, errOut := runGit(cmd, stdin); code != 0 {
			return "", fmt.Errorf("git %v: exit %d: %s", args, code, errOut)
		}
		return strings.TrimSpace(out.String()), nil
	}
	if parent != "" {
		if _, err := g("", "read-tree", parent); err != nil {
			return "", err
		}
	}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		id, err := g(files[path], "hash-object", "-w", "--stdin")
		if err != nil {
			return "", err
		}
		if _, err := g("", "update-index", "--add", "--cacheinfo", "100644,"+id+","+path); err != nil {
			return "", err
		}
	}
	tree, err := g("", "write-tree")
	if err != nil {
		return "", err
	}
	args := []string{"commit-tree", tree, "-m", msg}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	return g("", args...)
}

// child is the test's side of a child server.
type child struct {
	t      *testing.T
	cmd    *exec.Cmd
	events chan childEvent
	stderr *syncBuffer
	// made are the objects the child reported making, by name.
	made map[string]string
	// exits are the git results it reported, in order.
	exits []childEvent
	done  chan struct{}
}

// childOpts is a child server's setup.
type childOpts struct {
	op, hold string
	// root is its cache folder; holder its lease holder name. Both
	// default to fresh ones.
	root, holder string
	ttl          time.Duration
	src          string
}

// startChild starts a child server on repo and waits until it holds the
// repo's lease.
func (e *env) startChild(t *testing.T, repo string, o childOpts) *child {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "rc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "s")
	hooks := t.TempDir()
	if err := writeHookStub(hooks, sock); err != nil {
		t.Fatal(err)
	}
	if o.root == "" {
		o.root = t.TempDir()
	}
	if o.holder == "" {
		o.holder = "child-" + filepath.Base(sockDir)
	}
	if o.ttl == 0 {
		// Long enough that a loaded machine's renewals keep it while the
		// child runs, short enough that the next server waits it out
		// quickly once the child is killed.
		o.ttl = 3 * time.Second
	}
	cfg, err := json.Marshal(childConfig{DB: pgtest.URL(t), Bucket: e.bucket, Root: o.root, Hooks: hooks, Sock: sock,
		Holder: o.holder, Repo: repo, TTL: o.ttl, Op: o.op, Hold: o.hold, Src: o.src})
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, childArg, string(cfg))
	// A process group of its own, so the kill takes every git and hook
	// the child started with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	c := &child{t: t, cmd: cmd, events: make(chan childEvent, 64), stderr: &syncBuffer{},
		made: map[string]string{}, done: make(chan struct{})}
	cmd.Stderr = c.stderr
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
	t.Cleanup(func() { c.kill() })
	c.await("began")
	return c
}

// await reads events until one of kind ev, recording commits and exits
// on the way, and fails the test on an error event, an early exit or a
// timeout.
func (c *child) await(ev string) childEvent {
	c.t.Helper()
	timeout := time.After(60 * time.Second)
	for {
		select {
		case got, ok := <-c.events:
			if !ok {
				c.t.Fatalf("child exited before %q\nstderr:\n%s", ev, c.stderr)
			}
			switch got.Ev {
			case "commit":
				c.made[got.Name] = got.OID
			case "exit":
				c.exits = append(c.exits, got)
			case "error":
				c.t.Fatalf("child failed before %q: %s\nstderr:\n%s", ev, got.Err, c.stderr)
			}
			if got.Ev == ev {
				return got
			}
		case <-timeout:
			c.t.Fatalf("child: no %q within a minute\nstderr:\n%s", ev, c.stderr)
		}
	}
}

// crashAt waits for the child to stop at its hold point, then kills it.
func (c *child) crashAt(at string) {
	c.t.Helper()
	if got := c.await("hold"); got.At != at {
		c.t.Fatalf("child held at %q, want %q", got.At, at)
	}
	c.kill()
}

// kill sends SIGKILL to the child's process group and waits for the
// child to be gone. Killing it twice is harmless.
func (c *child) kill() {
	syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	<-c.done
}
