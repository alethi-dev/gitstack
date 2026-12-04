package socket

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/hooks/unixsock"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock/repolocktest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func TestServerEchoesPreReceive(t *testing.T) {
	sock := filepath.Join(shortTempDir(t), "h.sock")
	srv := newServer(&config.Config{Socket: sock, RepoRoot: t.TempDir()}, nil)
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go (&http.Server{Handler: srv.router()}).Serve(ln)
	time.Sleep(50 * time.Millisecond)

	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}
	client := &http.Client{Transport: tr, Timeout: 2 * time.Second}
	res, err := client.Post("http://unix/hooks/pre-receive", "application/json",
		bytes.NewReader([]byte(`{"repo_path":"/x","updates":[]}`)))
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 {
		t.Errorf("status %d", res.StatusCode)
	}
}

// hasDescription reports whether branch has a stack description in the
// repo at bare.
func hasDescription(t *testing.T, bare, branch string) bool {
	t.Helper()
	_, _, err := storetest.LoadBranchDescription(context.Background(), bare, branch)
	if errors.Is(err, store.ErrNotFound) {
		return false
	}
	if err != nil {
		t.Fatalf("load description: %v", err)
	}
	return true
}

// TestPostReceivePureBranchDeleteClearsDescription pins that a pure branch
// delete (git push origin :feature, no manifest update in the batch) also
// retires the stack description, so a later stack reusing the branch name
// starts clean, and that it does so from post-receive, once git has
// committed the deletion. The manifest-deletion path is covered separately
// in TestProcessReviewPushManifestDeletionClearsDescription.
func TestPostReceivePureBranchDeleteClearsDescription(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	if err := storetest.SetBranchDescription(context.Background(), tr.bare, "feature", "stack overview", ""); err != nil {
		t.Fatalf("set description: %v", err)
	}

	srv := newServer(&config.Config{RepoRoot: t.TempDir()}, nil)
	body, err := json.Marshal(withRepoEnv(Request{
		RepoPath: tr.bare,
		Updates:  []Update{{Old: a, New: zeroSHA, Ref: "refs/heads/feature"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.handlePreReceive(rec, httptest.NewRequest("POST", "/hooks/pre-receive", bytes.NewReader(body)))
	var res Response
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("parse response: %v\n%s", err, rec.Body.String())
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit %d; stderr %q", res.ExitCode, res.Stderr)
	}
	if !hasDescription(t, tr.bare, "feature") {
		t.Fatal("pre-receive retired the description before git committed the delete")
	}

	gitBareForHookTest(t, tr.bare, "update-ref", "-d", "refs/heads/feature")
	rec = httptest.NewRecorder()
	srv.handlePostReceive(rec, httptest.NewRequest("POST", "/hooks/post-receive", bytes.NewReader(body)))
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("parse response: %v\n%s", err, rec.Body.String())
	}
	if res.ExitCode != 0 {
		t.Fatalf("post-receive exit %d; stderr %q", res.ExitCode, res.Stderr)
	}
	if hasDescription(t, tr.bare, "feature") {
		t.Error("description still exists after pure branch delete")
	}
}

// TestPostReceiveBranchDeleteWaitsForRepoLock: post-receive retires the
// description of a deleted branch under the repo lock, so a description write
// already holding the lock (it saw the branch before git deleted it) finishes
// first and is then cleared, instead of landing after the delete and
// attaching to a later stack that reuses the branch name.
func TestPostReceiveBranchDeleteWaitsForRepoLock(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	if err := storetest.SetBranchDescription(context.Background(), tr.bare, "feature", "stack overview", ""); err != nil {
		t.Fatalf("set description: %v", err)
	}
	gitBareForHookTest(t, tr.bare, "update-ref", "-d", "refs/heads/feature")

	srv := newServer(&config.Config{RepoRoot: t.TempDir()}, nil)
	body, err := json.Marshal(withRepoEnv(Request{
		RepoPath: tr.bare,
		Updates:  []Update{{Old: a, New: zeroSHA, Ref: "refs/heads/feature"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	unlock := repolocktest.HoldWrite(tr.bare)
	done := make(chan struct{})
	go func() {
		srv.handlePostReceive(httptest.NewRecorder(), httptest.NewRequest("POST", "/hooks/post-receive", bytes.NewReader(body)))
		close(done)
	}()
	select {
	case <-done:
		unlock()
		t.Fatal("post-receive finished while the repo lock was held")
	case <-time.After(300 * time.Millisecond):
	}
	if !hasDescription(t, tr.bare, "feature") {
		unlock()
		t.Fatal("post-receive cleared the description without the repo lock")
	}
	unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("post-receive did not finish after the repo lock was released")
	}
	if hasDescription(t, tr.bare, "feature") {
		t.Error("description still exists after pure branch delete")
	}
}

func TestListenRemovesStaleSocket(t *testing.T) {
	sock := filepath.Join(shortTempDir(t), "stale.sock")
	createStaleUnixSocket(t, sock)
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("stale socket missing: %v", err)
	}

	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		t.Fatalf("dial rebound socket: %v", err)
	}
	_ = conn.Close()
}

func TestListenRefusesLiveSocket(t *testing.T) {
	sock := filepath.Join(shortTempDir(t), "live.sock")
	live, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()

	ln, err := Listen(sock)
	if err == nil {
		ln.Close()
		t.Fatal("listen succeeded on a live socket; want error")
	}
	if !strings.Contains(err.Error(), "already accepting connections") {
		t.Fatalf("listen error = %v; want live-socket refusal", err)
	}

	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		t.Fatalf("original listener was not left reachable: %v", err)
	}
	_ = conn.Close()
}

func TestBaseBranchBootstrapAllowedOnlyForEmptyCreate(t *testing.T) {
	bare := initBareForHookTest(t)
	batch := Batch{
		Branch:   &Update{Old: zeroSHA, New: strings.Repeat("b", 40), Ref: "refs/heads/main"},
		BranchOf: "main",
	}
	repo := store.Repo{Bare: bare}
	if !baseBranchBootstrapAllowed(context.Background(), repo, batch) {
		t.Fatal("bootstrap create into empty repo was not allowed")
	}

	batch.Branch.Old = strings.Repeat("a", 40)
	if baseBranchBootstrapAllowed(context.Background(), repo, batch) {
		t.Fatal("non-create main update was allowed")
	}

	batch.Branch.Old = zeroSHA
	blob := hashBlobForHookTest(t, bare, []byte("{}"))
	gitBareForHookTest(t, bare, "update-ref", "refs/gitstack/branches/feature/manifest", blob)
	if baseBranchBootstrapAllowed(context.Background(), repo, batch) {
		t.Fatal("bootstrap was allowed after GitStack branch state existed")
	}
}

// Where the records are in Postgres, a review carved and never pushed (a
// record, and no ref in git) is GitStack state too: the bootstrap is
// refused, as it is on git, where the record's meta ref is found.
func TestBaseBranchBootstrapRefusedByARecordInPostgres(t *testing.T) {
	t.Run("postgres", func(t *testing.T) {
		root := t.TempDir()
		if err := repotest.Create(root, "acme", "boot"); err != nil {
			t.Fatal(err)
		}
		bare := repotest.Path(root, "acme", "boot")
		repo := store.Repo{ID: repotest.ID("acme", "boot"), Bare: bare}
		batch := Batch{Branch: &Update{Old: zeroSHA, New: strings.Repeat("b", 40), Ref: "refs/heads/main"}, BranchOf: "main"}
		ctx := context.Background()
		if !baseBranchBootstrapAllowed(ctx, repo, batch) {
			t.Fatal("bootstrap into a repo with no state was not allowed")
		}
		rev := &store.Review{ReviewID: "R1", Repo: "acme/boot", BranchName: "feat", BaseBranch: "main", PositionInStack: 1,
			AuthorULID: "01HV0000000000000000000AAA", Title: "carved", Status: store.StatusOpen, CreatedAt: "2026-10-20T10:00:00Z",
			DefaultMergeKind: store.MergeKindSquash, Patchsets: []store.Patchset{}}
		if _, err := storetest.SaveReview(ctx, bare, rev, ""); err != nil {
			t.Fatal(err)
		}
		if baseBranchBootstrapAllowed(ctx, repo, batch) {
			t.Fatal("bootstrap was allowed with a carved review's record")
		}
	})
}

func initBareForHookTest(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "repo.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v\n%s", err, out)
	}
	return bare
}

// shortTempDir returns a fresh directory under /tmp, deliberately not
// t.TempDir or os.TempDir. The tests bind and dial sockets in it with raw
// net.Listen, net.Dial and syscall.Bind, which have no long-path fallback, and
// a Unix socket path is capped at 104 bytes on macOS. There $TMPDIR is already
// about 50 bytes (/var/folders/xx/.../T/), and t.TempDir appends the test name
// and a counter, which pushes the socket path past the cap.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "gitstack-sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func createStaleUnixSocket(t *testing.T, sock string) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd) //nolint:errcheck
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: sock}); err != nil {
		t.Fatal(err)
	}
}

func hashBlobForHookTest(t *testing.T, bare string, body []byte) string {
	t.Helper()
	cmd := exec.Command("git", "--git-dir", bare, "hash-object", "-w", "--stdin")
	cmd.Stdin = bytes.NewReader(body)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hash-object: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func gitBareForHookTest(t *testing.T, bare string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"--git-dir", bare}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git --git-dir %s %v: %v\n%s", bare, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A socket path exactly at macOS's sun_path size (104) has no room for the
// trailing NUL, so it must take the basename fallback like any longer path.
// 104 used to be treated as fitting, and a sandbox in a worktree whose path
// came out at exactly 104 characters failed to start.
func TestListenAndDialAtEveryPathLength(t *testing.T) {
	for _, n := range []int{unixsock.MaxPath, unixsock.MaxPath + 1, unixsock.MaxPath + 2, 130} {
		dir := shortTempDir(t)
		// Pad a subdirectory so dir/<pad>/s.sock is exactly n bytes.
		padLen := n - len(dir) - len("/") - len("/s.sock")
		if padLen < 1 {
			t.Fatalf("temp dir %q too long to build a %d-byte path", dir, n)
		}
		sub := filepath.Join(dir, strings.Repeat("p", padLen))
		if err := os.Mkdir(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		sock := filepath.Join(sub, "s.sock")
		if len(sock) != n {
			t.Fatalf("built a %d-byte path; want %d", len(sock), n)
		}
		ln, err := Listen(sock)
		if err != nil {
			t.Fatalf("listen at %d bytes: %v", n, err)
		}
		conn, err := unixsock.Dial(context.Background(), sock)
		if err != nil {
			ln.Close()
			t.Fatalf("dial at %d bytes: %v", n, err)
		}
		_ = conn.Close()
		ln.Close()
	}
}
