package storagecore_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/contracttest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/storagecore"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
	"github.com/oklog/ulid/v2"
)

// pusherULID is the actor every push of the tests carries.
const pusherULID = "01HCCCCCCCCCCCCCCCCCCCCCCC"

// serverConfig is one server over the storage core: the truth (a
// Postgres database and a bucket folder), the server's own cache root
// and lease holder, and the app it answers to.
type serverConfig struct {
	DB          string
	Bucket      string
	Root        string
	Holder      string
	LeaseTTL    time.Duration
	ReplayAfter time.Duration
	Callbacks   gitserver.Callbacks
	Runner      jobs.Runner
}

// server is a git side wired the way the serve node wires it, with the
// storage core installed: the hook socket (the push hooks and the commit
// step), the transport, the lifecycle and stack operations.
type server struct {
	core   *storagecore.Core
	refs   *refstore.Store
	objs   objstore.Store
	srv    *local.Server
	stacks *local.Stacks
	tr     *local.Transport
	volume string
	close  func()
}

// startServer installs the storage core over cfg and serves its hook
// socket. close stops the socket and uninstalls the core.
func startServer(ctx context.Context, cfg serverConfig) (*server, error) {
	refs, err := openRefs(ctx, cfg.DB)
	if err != nil {
		return nil, err
	}
	dir, err := objstore.NewDir(cfg.Bucket)
	if err != nil {
		return nil, err
	}
	// Counted, as the storage node wires the core's bucket: the round trip
	// tests count its calls.
	objs := objstore.Counted(dir)
	// A unix socket path must stay short (104 bytes on macOS).
	sockDir, err := os.MkdirTemp("", "gssc")
	if err != nil {
		return nil, err
	}
	sock := filepath.Join(sockDir, "h.sock")
	ln, err := socket.Listen(sock)
	if err != nil {
		os.RemoveAll(sockDir)
		return nil, fmt.Errorf("hook socket (run outside the Claude Code sandbox): %w", err)
	}
	volume, err := os.MkdirTemp("", "gssc-volume")
	if err != nil {
		return nil, err
	}
	scfg := &config.Config{RepoRoot: volume}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+storagecore.HookPath, storagecore.ServeCommitStep)
	mux.Handle("/", socket.NewHandler(scfg, cfg.Callbacks))
	hs := &http.Server{Handler: mux}
	go hs.Serve(ln)
	runner := cfg.Runner
	if runner == nil {
		runner = &recordRunner{}
	}
	core, err := storagecore.Install(ctx, runner, storagecore.Options{
		Refs: refs, Objects: objs, Root: cfg.Root, HooksDir: filepath.Join(sockDir, "hooks"),
		Holder: cfg.Holder, HookSocket: sock, Config: scfg, Callbacks: cfg.Callbacks,
		LeaseTTL: cfg.LeaseTTL, ReplayAfter: cfg.ReplayAfter,
	})
	if err != nil {
		hs.Close()
		os.RemoveAll(sockDir)
		return nil, err
	}
	return &server{
		core: core, refs: refs, objs: objs, volume: volume,
		srv:    local.New(volume, local.WithPublisher(cfg.Callbacks)),
		stacks: local.NewStacks(volume, local.StacksConfig{}, cfg.Callbacks),
		tr:     local.NewTransport(volume, sock, local.WithPublisher(cfg.Callbacks)),
		close: func() {
			core.Uninstall()
			hs.Close()
			os.RemoveAll(sockDir)
			os.RemoveAll(volume)
		},
	}, nil
}

var (
	refsMu sync.Mutex
	refsBy = map[string]*refstore.Store{}
)

// openRefs opens the refstore on url once per process.
func openRefs(ctx context.Context, url string) (*refstore.Store, error) {
	refsMu.Lock()
	defer refsMu.Unlock()
	if s := refsBy[url]; s != nil {
		return s, nil
	}
	s, err := refstore.Open(ctx, url)
	if err != nil {
		return nil, err
	}
	refsBy[url] = s
	return s, nil
}

// recordRunner starts no job: it records them, so a test runs the
// storage jobs' work when it chooses.
type recordRunner struct {
	mu   sync.Mutex
	jobs []string
}

func (r *recordRunner) Start(_ context.Context, j jobs.Job) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.jobs = append(r.jobs, j.Name)
}

func (r *recordRunner) started() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.jobs...)
}

// app is the tests' app: contracttest's permissive callbacks, which
// record every event, and on every BranchesMoved it takes the repo's
// write itself, as the app's CI sweep does: an event published while the
// push's write is held would wait on it, and fails the test.
type app struct {
	*contracttest.Callbacks
	t *testing.T

	mu sync.Mutex
	// beforeMirror runs when post-receive asks for the mirror's failures,
	// inside the push's write and before it finishes the push's rows.
	beforeMirror func()
	// onAuthorizePush runs when pre-receive authorizes a push, inside
	// the push's write and before git's ref transaction.
	onAuthorizePush func()
}

func (a *app) AuthorizePush(ctx context.Context, p gitserver.PushAuthorization) (gitserver.Verdict, error) {
	a.mu.Lock()
	f := a.onAuthorizePush
	a.mu.Unlock()
	if f != nil {
		f()
	}
	return a.Callbacks.AuthorizePush(ctx, p)
}

func newApp(t *testing.T) *app { return &app{Callbacks: contracttest.NewCallbacks(), t: t} }

func (a *app) Publish(ctx context.Context, ev gitserver.Event) error {
	if bm, ok := ev.(gitserver.BranchesMoved); ok {
		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		w, err := repolock.Acquire(wctx, repolock.Repo{ID: bm.Repo.ID})
		cancel()
		if err != nil {
			a.t.Errorf("BranchesMoved went out while the repo's write was held: %v", err)
		} else {
			w.End(ctx)
		}
	}
	return a.Callbacks.Publish(ctx, ev)
}

func (a *app) AuthorizeStack(context.Context, gitserver.RepoID, string, string) (gitserver.Verdict, error) {
	return gitserver.Verdict{Allow: true}, nil
}

func (a *app) MirrorFailures(ctx context.Context, repo gitserver.RepoID) ([]gitserver.MirrorFailure, error) {
	a.mu.Lock()
	f := a.beforeMirror
	a.mu.Unlock()
	if f != nil {
		f()
	}
	return a.Callbacks.MirrorFailures(ctx, repo)
}

func (a *app) setBeforeMirror(f func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.beforeMirror = f
}

// moved counts the BranchesMoved events of repo that moved branch.
func moved(evs []gitserver.Event, repo gitserver.RepoID, branch string) int {
	n := 0
	for _, ev := range evs {
		bm, ok := ev.(gitserver.BranchesMoved)
		if !ok || bm.Repo.ID != repo.ID {
			continue
		}
		for _, m := range bm.Moves {
			if m.Branch == branch {
				n++
				break
			}
		}
	}
	return n
}

// harness is one test's server over the storage core, on the package's
// Postgres and a bucket of its own.
type harness struct {
	t *testing.T
	*server
	app    *app
	runner *recordRunner
	holder string
	bucket string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessWith(t, "storagecore-test-"+ulid.Make().String())
}

// newHarnessWith is newHarness with the server's lease holder.
func newHarnessWith(t *testing.T, holder string) *harness {
	t.Helper()
	h := &harness{t: t, app: newApp(t), runner: &recordRunner{}, holder: holder, bucket: t.TempDir()}
	s, err := startServer(context.Background(), serverConfig{
		DB: pgtest.URL(t), Bucket: h.bucket, Root: t.TempDir(), Holder: h.holder,
		ReplayAfter: -time.Hour, Callbacks: h.app, Runner: h.runner,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	h.server = s
	return h
}

// newRepo is a repo id of its own: the truth's rows outlive the test.
func newRepo(name string) gitserver.RepoID {
	return gitserver.RepoIDFor(ulid.Make().String(), "acme", name)
}

// create makes repo in the truth through the lifecycle, unseeded.
func (h *harness) create(repo gitserver.RepoID) {
	h.t.Helper()
	if err := h.srv.CreateRepo(context.Background(), gitserver.CreateRepoRequest{Repo: repo, DefaultBranch: "main"}); err != nil {
		h.t.Fatalf("CreateRepo: %v", err)
	}
}

// store is the store repo is on: its own id until a history rewrite.
func (h *harness) store(repo gitserver.RepoID) string {
	h.t.Helper()
	id, err := h.refs.StoreOf(context.Background(), repo.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

// truth is every live ref row of repo.
func (h *harness) truth(repo gitserver.RepoID) map[string]string {
	h.t.Helper()
	rows, _, err := h.refs.LiveRefs(context.Background(), h.store(repo))
	if err != nil {
		h.t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.Name] = r.Target
	}
	return out
}

// whole fails the test unless repo, rebuilt from the bucket and Postgres
// alone, passes the integrity check.
func (h *harness) whole(repo gitserver.RepoID) {
	h.t.Helper()
	if _, err := repocache.CheckIntegrity(context.Background(), h.refs, h.objs, h.store(repo), h.t.TempDir()); err != nil {
		h.t.Fatalf("the truth of %s is not whole: %v", repo, err)
	}
}

// pending is repo's pending-push rows, of any age.
func (h *harness) pending(repo gitserver.RepoID) int {
	h.t.Helper()
	rows, err := h.refs.PendingPushes(context.Background(), repo.ID, -time.Hour)
	if err != nil {
		h.t.Fatal(err)
	}
	return len(rows)
}

// cacheDir is repo's cache folder, synced for a read: where the tests'
// review data for it is keyed (reviewdbtest keys by the bare path the
// operations use, which under the core is the cache).
func (h *harness) cacheDir(repo gitserver.RepoID) string {
	h.t.Helper()
	c, err := h.core.Manager.Open(context.Background(), h.store(repo))
	if err != nil {
		h.t.Fatal(err)
	}
	defer c.Close()
	return c.Dir()
}

// write takes repo's write and ends it, as any operation on the repo
// does: it replays the pushes whose post-receive never ran.
func (h *harness) write(repo gitserver.RepoID) {
	h.t.Helper()
	ctx := context.Background()
	w, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := w.End(ctx); err != nil {
		h.t.Fatal(err)
	}
}

// serve serves repo over git's smart-HTTP protocol, bridged to the
// transport the way the app's handler does minus its authentication (the
// admission), and returns its URL.
func (h *harness) serve(repo gitserver.RepoID) string {
	h.t.Helper()
	srv := httptest.NewServer(gitHandler(h.tr, repo, h.t.Logf))
	h.t.Cleanup(srv.Close)
	return srv.URL + "/repo.git"
}

// gitHandler bridges smart-HTTP requests for repo to tr. Pushes carry
// pusherULID as the actor.
func gitHandler(tr gitserver.Transport, repo gitserver.RepoID, logf func(string, ...any)) http.Handler {
	request := func(r *http.Request, service string) gitserver.TransportRequest {
		return gitserver.TransportRequest{Repo: repo, Service: service, Protocol: r.Header.Get("Git-Protocol"), ActorULID: pusherULID}
	}
	mux := http.NewServeMux()
	// The app's admission (httpapi's handlers): every request but a push's
	// receive-pack checks the repo is there first.
	admit := func(w http.ResponseWriter, r *http.Request) bool {
		err := tr.RepoExists(r.Context(), repo)
		switch {
		case errors.Is(err, gitserver.ErrRepoNotFound):
			http.NotFound(w, r)
		case err != nil:
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		}
		return err == nil
	}
	mux.HandleFunc("GET /repo.git/info/refs", func(w http.ResponseWriter, r *http.Request) {
		service := r.URL.Query().Get("service")
		if !admit(w, r) {
			return
		}
		var body bytes.Buffer
		if err := tr.AdvertiseRefs(r.Context(), request(r, service), &body); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, gitserver.ErrRepoNotFound) {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		w.Header().Set("Content-Type", "application/x-"+service+"-advertisement")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(body.Bytes())
	})
	mux.HandleFunc("POST /repo.git/{service}", func(w http.ResponseWriter, r *http.Request) {
		service := r.PathValue("service")
		if service != "git-receive-pack" && !admit(w, r) {
			return
		}
		body := io.Reader(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			defer gz.Close()
			body = gz
		}
		w.Header().Set("Content-Type", "application/x-"+service+"-result")
		var err error
		switch service {
		case "git-upload-pack":
			err = tr.UploadPack(r.Context(), request(r, service), body, w)
		case "git-receive-pack":
			_, err = tr.ReceivePack(r.Context(), gitserver.ReceivePackRequest{TransportRequest: request(r, service)}, body, w)
		default:
			http.NotFound(w, r)
			return
		}
		if err != nil {
			logf("%s: %v", service, err)
		}
	})
	return mux
}

// client runs a git client in dir with a clean configuration and a fixed
// identity.
func client(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + os.TempDir(),
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=Ada", "GIT_AUTHOR_EMAIL=ada@example.com",
		"GIT_COMMITTER_NAME=Ada", "GIT_COMMITTER_EMAIL=ada@example.com",
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

func mustClient(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := client(dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// newClient is a fresh working repo on main with one commit.
func newClient(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "client")
	mustClient(t, t.TempDir(), "init", "--quiet", "--initial-branch=main", dir)
	commitFile(t, dir, "README.md", "# widgets\n")
	return dir
}

// commitFile writes name with body in the client at dir and commits it,
// returning the commit.
func commitFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	mustClient(t, dir, "add", name)
	mustClient(t, dir, "commit", "--quiet", "-m", name)
	return mustClient(t, dir, "rev-parse", "HEAD")
}
