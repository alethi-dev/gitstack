package repocache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/oklog/ulid/v2"
)

// hookArg is the first argument with which the hook script re-executes
// this test binary as the reference-transaction hook.
const hookArg = "__reference_transaction_hook"

// TestMain doubles this binary as the hook: git runs a hooks folder whose
// reference-transaction script execs "<this binary> hookArg <socket>
// <state>", which is RunHook against the test's in-process CommitStep.
func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == hookArg {
		os.Exit(RunHook(context.Background(), os.Args[2], os.Args[3], os.Stdin, os.Getenv, os.Stderr))
	}
	if len(os.Args) == 3 && os.Args[1] == childArg {
		os.Exit(runChild(os.Args[2]))
	}
	pgtest.Main(m)
}

var (
	refsOnce sync.Once
	refsDB   *refstore.Store
	refsErr  error
)

// env is one test's truth: the package's Postgres and a fresh bucket
// folder behind a fault injector.
type env struct {
	refs *refstore.Store
	objs *objstore.Faulty
	// bucket is the folder behind objs, for a server in another process
	// (fault_child_test.go).
	bucket string

	// repos are the repos this test made: the database is the package's,
	// shared by every test, so the row-driven jobs are scoped to them.
	mu    sync.Mutex
	repos []string
}

// scoped is opts limited to this test's repos.
func (e *env) scoped(opts SweepOptions) SweepOptions {
	e.mu.Lock()
	defer e.mu.Unlock()
	opts.Repos = append([]string{}, e.repos...)
	return opts
}

// purgedOf lists the unfinished purges among this test's repos.
func (e *env) purgedOf(ctx context.Context) ([]string, error) {
	all, err := e.refs.UnfinishedPurges(ctx)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.DeleteFunc(all, func(id string) bool { return !slices.Contains(e.repos, id) }), nil
}

func newEnv(t *testing.T) *env {
	t.Helper()
	url := pgtest.URL(t)
	refsOnce.Do(func() { refsDB, refsErr = refstore.Open(context.Background(), url) })
	if refsErr != nil {
		t.Fatal(refsErr)
	}
	bucket := t.TempDir()
	dir, err := objstore.NewDir(bucket)
	if err != nil {
		t.Fatal(err)
	}
	// Every test bucket is linked to the package's database, as an
	// operator links a bucket once, so the deleting jobs run.
	if _, err := Bind(context.Background(), refsDB, dir, BindOptions{}); err != nil {
		t.Fatal(err)
	}
	return &env{refs: refsDB, objs: objstore.NewFaulty(dir), bucket: bucket}
}

func (e *env) newRepo(t *testing.T) string {
	t.Helper()
	id := ulid.Make().String()
	if err := e.refs.CreateRepo(context.Background(), id, "main"); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.repos = append(e.repos, id)
	e.mu.Unlock()
	return id
}

// server is one simulated server: a Manager over its own cache folder,
// and its CommitStep answering a hooks folder over a unix socket.
type server struct {
	e     *env
	m     *Manager
	cs    *CommitStep
	hooks string
	// dead makes the server stop answering the hook, as a killed process
	// would; calls counts the hook calls it answered.
	dead  atomic.Bool
	calls atomic.Int64
	// dropAnswer makes the server run the next prepared call and then
	// drop the connection instead of answering, as a hook socket that
	// fails after the commit step committed would.
	dropAnswer atomic.Bool
	// log holds the manager's log lines.
	log *syncBuffer
}

// syncBuffer is a bytes.Buffer safe for the logger's concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type serverOpts struct {
	ttl, renew time.Duration
	budget     int64
	cs         []CommitStepOption
	// root reuses a cache folder, as a restarted server does.
	root string
	// refs replaces the package's store, for a server whose Postgres
	// goes away.
	refs *refstore.Store
	// holder is the lease holder name as it is, for a server restarted
	// under the identity of one that died; by default every server gets a
	// fresh one.
	holder string
	// replay, when set, is the server's Options.Replay (replay_test.go),
	// with replayAfter its ReplayAfter.
	replay      *replayRecorder
	replayAfter time.Duration
}

func (e *env) server(t *testing.T, holder string, o serverOpts) *server {
	t.Helper()
	// A unix socket path must stay short (104 bytes on macOS).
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
	root := o.root
	if root == "" {
		root = t.TempDir()
	}
	logs := &syncBuffer{}
	refs := e.refs
	if o.refs != nil {
		refs = o.refs
	}
	id := holder + "-" + ulid.Make().String()
	if o.holder != "" {
		id = o.holder
	}
	mopts := Options{
		Root: root, Refs: refs, Objects: e.objs, Holder: id,
		HooksDir: hooks, LeaseTTL: o.ttl, RenewEvery: o.renew, Budget: o.budget,
		Logger:      slog.New(slog.NewTextHandler(logs, nil)),
		ReplayAfter: o.replayAfter,
	}
	if o.replay != nil {
		mopts.Replay = o.replay.replay
	}
	m, err := New(context.Background(), mopts)
	if err != nil {
		t.Fatal(err)
	}
	if o.replay != nil {
		o.replay.bind(m)
	}
	s := &server{e: e, m: m, cs: NewCommitStep(m, o.cs...), hooks: hooks, log: logs}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("hook socket (run outside the Claude Code sandbox): %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if s.dead.Load() {
			http.Error(rw, "server is dead", http.StatusServiceUnavailable)
			return
		}
		s.calls.Add(1)
		if s.dropAnswer.Load() && r.Header.Get(HookStateHeader) == StatePrepared && s.dropAnswer.CompareAndSwap(true, false) {
			s.cs.ServeHTTP(httptest.NewRecorder(), r)
			if conn, _, err := http.NewResponseController(rw).Hijack(); err == nil {
				conn.Close()
			}
			return
		}
		s.cs.ServeHTTP(rw, r)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return s
}

// writeHookStub writes the reference-transaction stub into hooks: it
// re-executes this test binary as the hook (TestMain), which sends the
// transaction to the commit step listening on the unix socket sock.
func writeHookStub(hooks, sock string) error {
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	script := fmt.Sprintf("#!/bin/sh\nexec %s %s %s \"$1\"\n", shellQuote(bin), hookArg, shellQuote(sock))
	return os.WriteFile(filepath.Join(hooks, "reference-transaction"), []byte(script), 0o755)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (s *server) begin(t *testing.T, repo string, opts ...WriteOptions) *Write {
	t.Helper()
	var o WriteOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	w, err := s.m.BeginWrite(ctx, repo, o)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func end(t *testing.T, w *Write) {
	t.Helper()
	if err := w.End(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// result is one finished git command.
type result struct {
	out, err string
	code     int
}

var ident = []string{
	"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@gitstack.invalid",
	"GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@gitstack.invalid",
	"GIT_AUTHOR_DATE=1700000000 +0000", "GIT_COMMITTER_DATE=1700000000 +0000",
}

// run runs git in dir. With w set it runs under w's lease with gitcmd's
// default options, which under a lease run the server's hooks (rule 6).
// Without w it runs this server's hooks with no token.
func (s *server) run(t *testing.T, w *Write, dir, stdin string, args ...string) result {
	t.Helper()
	ctx := context.Background()
	opts := gitcmd.Options{GitDir: dir, Env: ident}
	if w != nil {
		ctx = w.Context(ctx)
	} else {
		opts.Hooks, opts.HooksDir = gitcmd.HooksEnabled, s.hooks
	}
	cmd := gitcmd.Command(ctx, opts, args...)
	return finish(t, cmd, stdin)
}

func finish(t *testing.T, cmd *exec.Cmd, stdin string) result {
	t.Helper()
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	r := result{out: strings.TrimSpace(out.String()), err: errb.String()}
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		r.code = exit.ExitCode()
	default:
		r.code = -1
		r.err += err.Error()
	}
	return r
}

// whole reports what fsck finds wrong in the repo at dir while writes may
// run in it. Newer gits check the content of every file under refs/, the
// lock a running write holds on a ref included; that is no damage.
func whole(t *testing.T, dir string) error {
	t.Helper()
	r := finish(t, gitAt(dir, "fsck", "--connectivity-only", "--no-dangling", "--no-progress"), "")
	if r.code == 0 {
		return nil
	}
	var bad []string
	for line := range strings.Lines(r.err) {
		if line = strings.TrimSpace(line); line != "" && !liveRefLock.MatchString(line) {
			bad = append(bad, line)
		}
	}
	if len(bad) == 0 && r.err != "" {
		return nil
	}
	return fmt.Errorf("fsck: exit %d: %s", r.code, strings.Join(bad, "; "))
}

var liveRefLock = regexp.MustCompile(`^error: refs/\S+\.lock: badRefContent:`)

// must runs git under w and fails the test on a non-zero exit.
func (s *server) must(t *testing.T, w *Write, stdin string, args ...string) string {
	t.Helper()
	r := s.run(t, w, w.Dir(), stdin, args...)
	if r.code != 0 {
		t.Fatalf("git %v: exit %d\n%s", args, r.code, r.err)
	}
	return r.out
}

// refused runs git under w and fails the test unless the commit step
// refused it for reason.
func (s *server) refused(t *testing.T, w *Write, reason Reason, stdin string, args ...string) {
	t.Helper()
	r := s.run(t, w, w.Dir(), stdin, args...)
	if !hookRefused(r) {
		t.Fatalf("git %v: exit %d, want a hook refusal\n%s", args, r.code, r.err)
	}
	err := w.Refusal()
	var ref *Refusal
	if !errors.As(err, &ref) || !errors.Is(err, ErrRefused) || ref.Reason != reason {
		t.Fatalf("git %v: refusal %v, want %q", args, err, reason)
	}
}

// hookAbort is git's message for a refusing prepared hook: "ref updates
// aborted by hook" in git 2.39 (production), "in 'prepared' phase, update
// aborted by the reference-transaction hook" in later releases (CI).
var hookAbort = regexp.MustCompile(`ref updates aborted by hook|update aborted by the reference-transaction hook`)

func hookRefused(r result) bool { return r.code == 128 && hookAbort.MatchString(r.err) }

// gitPushesRefByRef reports whether the local git's receive-pack runs a
// plain (non-atomic) push as one transaction per ref, as production's 2.39
// does (internal/gitbehavior). Git 2.51 batched them into one, and the
// machines that run these tests can have a git from either side.
func gitPushesRefByRef(t *testing.T) bool {
	t.Helper()
	out, err := exec.Command("git", "version").Output()
	if err != nil {
		t.Fatal(err)
	}
	v := strings.Fields(strings.TrimPrefix(string(out), "git version "))
	if len(v) == 0 {
		t.Fatalf("git version printed %q", out)
	}
	var major, minor int
	if _, err := fmt.Sscanf(v[0], "%d.%d", &major, &minor); err != nil {
		t.Fatalf("git version %q: %v", v[0], err)
	}
	return major < 2 || major == 2 && minor < 51
}

// plain runs a hooks-off git command in dir and returns stdout.
func plain(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := gitcmd.Command(context.Background(), gitcmd.Options{GitDir: dir, Env: ident}, args...)
	r := finish(t, cmd, stdin)
	if r.code != 0 {
		t.Fatalf("git %v: exit %d\n%s", args, r.code, r.err)
	}
	return r.out
}

// commitIn writes a commit holding files on top of parent ("" for a root)
// into the repo at dir, objects only, and returns its id.
func commitIn(t *testing.T, dir, parent string, files map[string]string, msg string) string {
	t.Helper()
	index := filepath.Join(t.TempDir(), "index")
	env := append(append([]string{}, ident...), "GIT_INDEX_FILE="+index)
	g := func(stdin string, args ...string) string {
		cmd := gitcmd.Command(context.Background(), gitcmd.Options{GitDir: dir, Env: env}, args...)
		r := finish(t, cmd, stdin)
		if r.code != 0 {
			t.Fatalf("git %v: exit %d\n%s", args, r.code, r.err)
		}
		return r.out
	}
	if parent != "" {
		g("", "read-tree", parent)
	}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		id := g(files[path], "hash-object", "-w", "--stdin")
		g("", "update-index", "--add", "--cacheinfo", "100644,"+id+","+path)
	}
	tree := g("", "write-tree")
	args := []string{"commit-tree", tree, "-m", msg}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	return g("", args...)
}

// cacheRefsOf is every ref under refs/ in a cache, as name -> target.
func cacheRefsOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	refs, err := localRefs(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return refs
}

// truth is every live ref row of repo, as name -> target, and its version.
func (e *env) truth(t *testing.T, repo string) (map[string]string, int64) {
	t.Helper()
	ctx := context.Background()
	sn, err := e.refs.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer sn.Close(ctx)
	live, err := sn.LiveRefs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range live {
		out[r.Name] = r.Target
	}
	return out, sn.State.Version
}

// wantMatch fails unless the cache at dir holds exactly the truth's refs.
func (e *env) wantMatch(t *testing.T, repo, dir string) {
	t.Helper()
	want, _ := e.truth(t, repo)
	if got := cacheRefsOf(t, dir); !maps.Equal(got, want) {
		t.Fatalf("cache refs differ from the truth\n got %v\nwant %v", got, want)
	}
}

// wantIntact runs the integrity check on repo.
func (e *env) wantIntact(t *testing.T, repo string) IntegrityReport {
	t.Helper()
	rep, err := CheckIntegrity(context.Background(), e.refs, e.objs, repo, t.TempDir())
	if err != nil {
		t.Fatalf("integrity: %v", err)
	}
	return rep
}

// cacheState is a cache's recorded version and dirty mark, which compare
// with ==.
type cacheState struct {
	Version int64
	Dirty   bool
}

// diskStateOf reads a cache's recorded state, its packs left out.
func diskStateOf(t *testing.T, dir string) cacheState {
	t.Helper()
	c := &cache{dir: dir}
	st, err := c.readState()
	if err != nil || st == nil {
		t.Fatalf("cache state: %v %v", st, err)
	}
	return cacheState{Version: st.Version, Dirty: st.Dirty}
}

// bucketPacks lists the repo's .pack files in the bucket, by file name.
func (e *env) bucketPacks(t *testing.T, repo string) []string {
	t.Helper()
	var out []string
	if err := e.objs.List(context.Background(), "repos/"+repo+"/packs/", func(o objstore.Object) error {
		if name, ok := strings.CutSuffix(filepath.Base(o.Key), ".pack"); ok {
			out = append(out, name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// rowPacks lists the repo's live pack rows, by file name.
func (e *env) rowPacks(t *testing.T, repo string) []string {
	t.Helper()
	ctx := context.Background()
	sn, err := e.refs.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer sn.Close(ctx)
	packs, err := sn.LivePacks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range packs {
		out = append(out, p.File)
	}
	slices.Sort(out)
	return out
}

// allPacks is every pack row of repo, live and replaced, as file ->
// replaced_by ("" for live).
func (e *env) allPacks(t *testing.T, repo string) map[string]string {
	t.Helper()
	ctx := context.Background()
	sn, err := e.refs.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer sn.Close(ctx)
	packs, err := sn.AllPacks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range packs {
		out[p.File] = p.ReplacedBy
	}
	return out
}

// bucketKeys lists every key under the repo's prefix in the bucket.
func (e *env) bucketKeys(t *testing.T, repo string) []string {
	t.Helper()
	var out []string
	if err := e.objs.List(context.Background(), "repos/"+repo+"/", func(o objstore.Object) error {
		out = append(out, o.Key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// orphans lists the repo's bucket keys whose pack has no row at all.
func (e *env) orphans(t *testing.T, repo string) []string {
	t.Helper()
	rows := e.allPacks(t, repo)
	var out []string
	for _, k := range e.bucketKeys(t, repo) {
		base := strings.TrimSuffix(strings.TrimSuffix(filepath.Base(k), ".pack"), ".idx")
		if _, ok := rows[base]; !ok {
			out = append(out, k)
		}
	}
	return out
}

// objectsIn lists every object a repo holds, packed or loose.
func objectsIn(t *testing.T, dir string) []string {
	t.Helper()
	out := plain(t, dir, "", "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
	ids := strings.Fields(out)
	slices.Sort(ids)
	return ids
}

// fullChecked runs and records a passing full integrity check of repo,
// which the tombstone cleanup waits for.
func (e *env) fullChecked(t *testing.T, repo string) {
	t.Helper()
	var fails failures
	res := e.checker(t, &fails, repo).CheckAll(context.Background())
	if len(res.Failed) > 0 || !slices.Contains(res.Checked, repo) {
		t.Fatalf("full check of %s: %+v", repo, res)
	}
}
