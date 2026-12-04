//go:build integration && storagee2e

package integration_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The storage core's end-to-end run (TestStorageCoreE2E) drives one
// server, configured the way `mage sandbox up` configures the sandbox's
// (dev auth, local GitHub mode), over a database of its own on
// gitstack-pg and a MinIO container of its own, which it stops and starts
// for the outage and removes at the end. `mage storage e2e` runs it; the
// plain integration suite does not (build tag storagee2e).

// storageE2E is the run's server and its storage.
type storageE2E struct {
	t          *testing.T
	home       string
	dataDir    string
	scratch    string
	repoRoot   string
	ghRoot     string
	port       int
	url        string
	ownerToken string
	dbURL      string
	objstore   string
	minio      *e2eMinio
	gsadminBin string
	baseEnv    []string
	proc       *serverProc
	gitEnv     []string
	clones     int
	mu         sync.Mutex
	refs       *refstore.Store
	// logs is the output of each server the run stopped.
	logs []string
}

func newStorageE2E(t *testing.T) *storageE2E {
	t.Helper()
	if out, err := exec.Command("docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput(); err != nil {
		t.Fatalf("docker is not reachable (run `colima start`): %v\n%s", err, out)
	}
	e := &storageE2E{t: t, home: t.TempDir()}
	e.dataDir = filepath.Join(e.home, "data")
	// The scratch on a disk of its own where there is one (Linux's
	// /dev/shm, or gittest.OtherDeviceEnv), as production has it: a git
	// command that renames from the volume into the scratch fails there.
	if e.scratch = gittest.MaybeOtherDevice(t, e.home); e.scratch == "" {
		e.scratch = filepath.Join(e.home, "scratch")
	}
	e.repoRoot = filepath.Join(e.scratch, "core", "repos") // the server's repo root
	e.ghRoot = filepath.Join(e.dataDir, "github")
	e.dbURL = pgtest.Standalone(t)
	e.minio = startE2EMinio(t)
	var b [4]byte
	_, _ = rand.Read(b[:])
	e.objstore = "s3://" + e2eBucket + "/run-" + hex.EncodeToString(b[:]) + "/"
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	e.port, e.url = port, fmt.Sprintf("http://127.0.0.1:%d", port)
	e.baseEnv = append(os.Environ(),
		"HOME="+e.home,
		"GITSTACK_ENV_FILE=",
		"GITSTACK_PUBLIC_URL="+e.url,
		"GITSTACK_LISTEN=127.0.0.1:"+fmt.Sprint(port),
		"GITSTACK_SOCKET="+filepath.Join(e.dataDir, "server.sock"),
		"GITSTACK_SECRET_KEY=storage-e2e-secret-key",
		"GITSTACK_DEV_AUTH=true",
		"GITSTACK_SIGNUP_MODE=open",
		"GITSTACK_SEED_DEMO=false",
		"GITSTACK_GH_APP_MODE=local",
		"GITSTACK_GH_APP_LOCAL_REPO_ROOT="+e.ghRoot,
		"GITSTACK_DATABASE_URL="+e.dbURL,
		"GITSTACK_OBJSTORE="+e.objstore,
		"GITSTACK_STORAGE_SCRATCH="+e.scratch,
		"GITSTACK_STORAGE_DELETE_AGE=1s",
		"GITSTACK_STORAGE_DELETES=on",
		"AWS_ACCESS_KEY_ID="+e2eMinioUser,
		"AWS_SECRET_ACCESS_KEY="+e2eMinioPassword,
		"AWS_REGION=us-east-1",
		"AWS_ENDPOINT_URL_S3="+e.minio.endpoint,
	)
	e.gitEnv = append(os.Environ(), "HOME="+e.home, "GIT_TERMINAL_PROMPT=0", "GS_SKILL_REFRESH=off")

	// The owner is a site admin, for the storage admin API.
	ownerToken, err := mintToken(e.baseEnv, "owner", "--admin")
	if err != nil {
		t.Fatal(err)
	}
	e.ownerToken = ownerToken
	creds := exec.Command(binServer, "dev", "persist-gs-creds", "--server", e.url, "--token", e.ownerToken, "--handle", "owner")
	creds.Env = e.baseEnv
	if out, err := creds.CombinedOutput(); err != nil {
		t.Fatalf("persist-gs-creds: %v\n%s", err, out)
	}

	// gsadmin, against this server, with its storage settings for rebuild.
	e.gsadminBin = filepath.Join(e.home, "gsadmin")
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", e.gsadminBin, filepath.Join(root, "cmd/gsadmin")).CombinedOutput(); err != nil {
		t.Fatalf("build gsadmin: %v\n%s", err, out)
	}
	cfg := fmt.Sprintf("default_env = \"e2e\"\n\n[env.e2e]\nserver = %q\ntoken = %q\n", e.url, e.ownerToken)
	if err := os.WriteFile(filepath.Join(e.home, "gsadmin.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	e.start()
	t.Cleanup(func() {
		e.keepLogs()
		e.kill()
	})
	// The server never links its bucket; an operator does, once, with the
	// same command (docs/operations/storage.md).
	e.logf("%s", e.gsadmin("storage", "bind"))
	return e
}

// start boots the server on the run's port with extra environment.
func (e *storageE2E) start(extra ...string) {
	e.t.Helper()
	var err error
	for attempt := 0; attempt < 20; attempt++ {
		e.proc, err = startServerProc(append(append([]string{}, e.baseEnv...), extra...))
		if err != nil {
			e.t.Fatal(err)
		}
		err = waitReady(e.url, readyBudget, e.proc)
		if err == nil {
			break
		}
		if !portTaken(e.proc.tail()) {
			e.t.Fatalf("server not ready: %v", err)
		}
		// The port is still held a moment after a kill; try again.
		e.proc.stop()
		time.Sleep(250 * time.Millisecond)
	}
	// A core that cannot start stops the server, so a server that answers
	// has its core installed.
	if err != nil {
		e.t.Fatalf("server not ready: %v", err)
	}
}

// kill kills the server at once, as a crash would.
func (e *storageE2E) kill() {
	if e.proc != nil {
		e.proc.stop()
		e.saveLog(e.proc)
		e.proc = nil
	}
}

// saveLog keeps a stopped server's output for keepLogs.
func (e *storageE2E) saveLog(p *serverProc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.logs = append(e.logs, p.log.all())
}

// keepLogs writes every server's output of a failed run into
// $STORAGE_E2E_LOG_DIR, when it is set: a failure prints only the tail.
func (e *storageE2E) keepLogs() {
	dir := os.Getenv("STORAGE_E2E_LOG_DIR")
	if dir == "" || !e.t.Failed() {
		return
	}
	if e.proc != nil {
		e.saveLog(e.proc)
	}
	for i, l := range e.logs {
		path := filepath.Join(dir, fmt.Sprintf("%s-server-%02d.log", e.t.Name(), i))
		if err := os.WriteFile(path, []byte(l), 0o600); err == nil {
			e.t.Logf("server output %d: %s", i, path)
		}
	}
}

func (e *storageE2E) restart(extra ...string) {
	e.t.Helper()
	e.kill()
	e.start(extra...)
}

func (e *storageE2E) step(name string) { e.t.Logf("=== %s", name) }

func (e *storageE2E) logf(format string, args ...any) {
	msg := strings.TrimRight(fmt.Sprintf(format, args...), "\n")
	e.t.Log("    " + strings.ReplaceAll(msg, "\n", "\n    "))
}

// waitLog waits for the server to log line.
func (e *storageE2E) waitLog(line string) {
	e.t.Helper()
	deadline := time.Now().Add(time.Minute)
	for !strings.Contains(e.proc.log.all(), line) {
		if time.Now().After(deadline) {
			e.t.Fatalf("the server never logged %q; output:\n%s", line, e.proc.tail())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (l *serverLog) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func (e *storageE2E) run(dir, name string, args ...string) string {
	e.t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = e.gitEnv
	out, err := cmd.CombinedOutput()
	if err != nil {
		e.t.Fatalf("%s %s: %v\n%s\nserver output:\n%s", filepath.Base(name), strings.Join(args, " "), err, out, e.proc.tail())
	}
	return string(out)
}

func (e *storageE2E) git(dir string, args ...string) string { return e.run(dir, "git", args...) }
func (e *storageE2E) gs(dir string, args ...string) string  { return e.run(dir, binGS, args...) }

func (e *storageE2E) gsadmin(args ...string) string {
	e.t.Helper()
	cmd := exec.Command(e.gsadminBin, args...)
	cmd.Env = append(append([]string{}, e.baseEnv...), "GSADMIN_CONFIG="+filepath.Join(e.home, "gsadmin.toml"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		e.t.Fatalf("gsadmin %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimRight(string(out), "\n")
}

func (e *storageE2E) commit(dir, file, content, msg string) {
	e.t.Helper()
	writeFile(e.t, dir, file, content)
	e.git(dir, "add", file)
	e.gs(dir, "commit", "-m", msg)
}

func (e *storageE2E) clone(repo gitserver.RepoID) string {
	e.t.Helper()
	e.mu.Lock()
	e.clones++
	n := e.clones
	e.mu.Unlock()
	dir := filepath.Join(e.home, "clones", fmt.Sprintf("%s-%d", repo.Name, n))
	e.git("", "clone", "-q", e.url+"/"+repo.String()+".git", dir)
	e.git(dir, "config", "user.email", "owner@gitstack.test")
	e.git(dir, "config", "user.name", "owner")
	return dir
}

// api calls /api/v1+path as the owner and decodes the answer into out.
func (e *storageE2E) api(method, path string, body, out any) {
	e.t.Helper()
	apiAt(e.t, e.url+"/api/v1", method, e.ownerToken, path, body, out)
}

func (e *storageE2E) createRepo(name string) gitserver.RepoID {
	e.t.Helper()
	e.api("POST", "/repos", map[string]any{"namespace": "owner", "name": name, "seed": true}, nil)
	return e.repo("owner/" + name)
}

// repo looks up a repo's id (repoByName).
func (e *storageE2E) repo(qual string) gitserver.RepoID {
	e.t.Helper()
	return e.repoByName(qual)
}

var cloneURLRe = regexp.MustCompile(`/([^/]+)/([^/]+?)(\.git)?$`)

func (e *storageE2E) repoFromCloneURL(u string) gitserver.RepoID {
	e.t.Helper()
	m := cloneURLRe.FindStringSubmatch(u)
	if m == nil {
		e.t.Fatalf("clone url %q", u)
	}
	return e.repo(m[1] + "/" + m[2])
}

func (e *storageE2E) status() gitserver.StorageReport {
	e.t.Helper()
	var rep gitserver.StorageReport
	e.api("GET", "/admin/storage", nil, &rep)
	return rep
}

// truth opens the storage's Postgres as an operator would, once a run.
func (e *storageE2E) truth() *refstore.Store {
	e.t.Helper()
	if e.refs != nil {
		return e.refs
	}
	s, err := refstore.Connect(context.Background(), e.dbURL)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(s.Close)
	e.refs = s
	return s
}

func (e *storageE2E) rows(repo gitserver.RepoID) map[string]string {
	e.t.Helper()
	refs, _, err := e.truth().LiveRefs(context.Background(), repo.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range refs {
		out[r.Name] = r.Target
	}
	return out
}

// fakeGitHubRepo makes owner/name in the local GitHub mode's folder with
// one commit on main.
func (e *storageE2E) fakeGitHubRepo(owner, name string) string {
	e.t.Helper()
	bare := filepath.Join(e.ghRoot, owner, name+".git")
	e.git("", "init", "-q", "--bare", "--initial-branch=main", bare)
	e.fakeGitHubCommit(bare, "README.md")
	return bare
}

// fakeGitHubCommit adds a commit holding file to the fake GitHub repo's
// main and returns it.
func (e *storageE2E) fakeGitHubCommit(bare, file string) string {
	e.t.Helper()
	work := filepath.Join(e.t.TempDir(), "gh")
	e.git("", "clone", "-q", bare, work)
	e.git(work, "config", "user.email", "octo@example.com")
	e.git(work, "config", "user.name", "octo")
	writeFile(e.t, work, file, file+"\n")
	e.git(work, "add", file)
	e.git(work, "commit", "-q", "-m", "add "+file)
	e.git(work, "push", "-q", "origin", "HEAD:refs/heads/main")
	return strings.TrimSpace(e.git(work, "rev-parse", "HEAD"))
}

// The run's own MinIO: never gitstack-minio, which other worktrees'
// tests share, since the run stops it.
const (
	e2eMinioImageDefault = "bitnamilegacy/minio:2025.4.22"
	e2eMinioUser         = "gitstack"
	e2eMinioPassword     = "gitstack-secret"
	e2eBucket            = "gitstack-e2e"
)

type e2eMinio struct {
	name     string
	endpoint string
}

func startE2EMinio(t *testing.T) *e2eMinio {
	t.Helper()
	image := os.Getenv("STORAGE_E2E_MINIO_IMAGE")
	if image == "" {
		image = e2eMinioImageDefault
	}
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	m := &e2eMinio{name: fmt.Sprintf("gitstack-minio-e2e-%d", port), endpoint: fmt.Sprintf("http://127.0.0.1:%d", port)}
	docker(t, "run", "--detach", "--name", m.name, "--publish", fmt.Sprintf("127.0.0.1:%d:9000", port),
		"--env", "MINIO_ROOT_USER="+e2eMinioUser, "--env", "MINIO_ROOT_PASSWORD="+e2eMinioPassword, image)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "--force", m.name).Run() })
	m.waitLive(t)
	docker(t, "exec", "--env", fmt.Sprintf("MC_HOST_e2e=http://%s:%s@127.0.0.1:9000", e2eMinioUser, e2eMinioPassword),
		m.name, "mc", "--config-dir", "/tmp/mc", "mb", "--ignore-existing", "e2e/"+e2eBucket)
	return m
}

func (m *e2eMinio) stop(t *testing.T) {
	t.Helper()
	docker(t, "stop", m.name)
}

func (m *e2eMinio) start(t *testing.T) {
	t.Helper()
	docker(t, "start", m.name)
	m.waitLive(t)
}

func (m *e2eMinio) waitLive(t *testing.T) {
	t.Helper()
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(time.Minute)
	for {
		res, err := client.Get(m.endpoint + "/minio/health/live")
		if err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("minio %s not live: %v", m.name, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}
