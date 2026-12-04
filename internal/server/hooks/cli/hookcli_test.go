package hookcli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type call struct {
	path string
	body []byte
}

// startHookServer serves a fake /hooks/pre-receive handler on a unix socket
// under a temp dir and returns the socket's absolute path, the bare repo dir
// to report, and the channel the handler records each call on.
func startHookServer(t *testing.T) (absSock, gitDir string, calls chan call) {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "h.sock")
	if len(sock) > 100 {
		// Same chdir trick as socket.listen for macOS path limits.
		oldwd, _ := os.Getwd()
		os.Chdir(dir)
		t.Cleanup(func() { os.Chdir(oldwd) })
		sock = "h.sock"
	}
	gitDir = filepath.Join(dir, "demo.git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}

	calls = make(chan call, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/hooks/pre-receive", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls <- call{r.URL.Path, b}
		json.NewEncoder(w).Encode(map[string]any{"stderr": "ok\n", "exit_code": 0})
	})
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go (&http.Server{Handler: mux}).Serve(ln)
	time.Sleep(20 * time.Millisecond)

	// Use the absolute path for the client (sock is relative now).
	absSock = sock
	if !filepath.IsAbs(sock) {
		wd, _ := os.Getwd()
		absSock = filepath.Join(wd, sock)
	}
	return absSock, gitDir, calls
}

func TestRunPOSTsParsedUpdates(t *testing.T) {
	absSock, gitDir, calls := startHookServer(t)

	stdin := strings.NewReader("aaa bbb refs/for/main\n")
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(),
		WithKind("pre-receive"),
		WithSocket(absSock),
		WithGitDir(gitDir),
		WithStdin(stdin),
		WithStdout(&stdout),
		WithStderr(&stderr),
	)
	if code != 0 {
		t.Errorf("exit code = %d stderr=%q", code, stderr.String())
	}
	if got := stderr.String(); got != "ok\n" {
		t.Errorf("stderr = %q", got)
	}
	c := <-calls
	if c.path != "/hooks/pre-receive" {
		t.Errorf("path %q", c.path)
	}
	var req map[string]any
	if err := json.Unmarshal(c.body, &req); err != nil {
		t.Fatal(err)
	}
	if req["repo_path"] != gitDir {
		t.Errorf("repo_path = %v, want %s", req["repo_path"], gitDir)
	}
	updates, _ := req["updates"].([]any)
	if len(updates) != 1 {
		t.Fatalf("updates = %v", updates)
	}
}

// TestRunResolvesSocketFromEnv: with no WithSocket option the client dials
// the path the serving process handed over in GITSTACK_HOOK_SOCKET, which is
// how the installed stubs reach the listener without loading server config.
func TestRunResolvesSocketFromEnv(t *testing.T) {
	absSock, gitDir, calls := startHookServer(t)
	t.Setenv(SocketEnv, absSock)

	var stderr bytes.Buffer
	code := Run(context.Background(),
		WithKind("pre-receive"),
		WithGitDir(gitDir),
		WithStdin(strings.NewReader("aaa bbb refs/for/main\n")),
		WithStdout(io.Discard),
		WithStderr(&stderr),
	)
	if code != 0 {
		t.Fatalf("exit code = %d stderr=%q", code, stderr.String())
	}
	if c := <-calls; c.path != "/hooks/pre-receive" {
		t.Errorf("path %q", c.path)
	}
}

// TestRunRefusesWithoutSocket: no option and no variable is a client error
// (exit 2) that names the variable, not a dial against an empty path.
func TestRunRefusesWithoutSocket(t *testing.T) {
	t.Setenv(SocketEnv, "")

	var stderr bytes.Buffer
	code := Run(context.Background(),
		WithKind("pre-receive"),
		WithGitDir(t.TempDir()),
		WithStdin(strings.NewReader("")),
		WithStdout(io.Discard),
		WithStderr(&stderr),
	)
	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), SocketEnv) {
		t.Errorf("stderr = %q, want mention of %s", stderr.String(), SocketEnv)
	}
}

// A receive-pack started under a write lease hands its token to the hooks,
// which rejoin that write by it; the stub forwards it with the rest.
func TestCaptureGitEnvForwardsTheLeaseToken(t *testing.T) {
	t.Setenv("GITSTACK_LEASE_TOKEN", "tok")
	if got := captureGitEnv()["GITSTACK_LEASE_TOKEN"]; got != "tok" {
		t.Fatalf("lease token forwarded as %q", got)
	}
}
