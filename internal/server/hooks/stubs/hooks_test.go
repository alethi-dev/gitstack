package stubs

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

func TestInstallBareStubsWritesExecutables(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := InstallBareStubs(dir); err != nil {
		t.Fatalf("InstallBareStubs: %v", err)
	}
	for _, name := range []string{"pre-receive", "post-receive"} {
		p := filepath.Join(dir, "hooks", name)
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Errorf("%s not executable: %v", name, info.Mode())
		}
		body, _ := os.ReadFile(p)
		if strings.Contains(string(body), "@GITSTACK_SERVER_BIN@") {
			t.Errorf("%s body still has placeholder: %s", name, body)
		}
		if !strings.Contains(string(body), "hook "+name) {
			t.Errorf("%s body missing hook command: %s", name, body)
		}
		if !strings.Contains(string(body), "gitstack-server hook "+name) {
			t.Errorf("%s body missing PATH fallback: %s", name, body)
		}
	}
}

// leaseCall is one call of the lease's reference-transaction hook as the
// server got it.
type leaseCall struct {
	path   string
	header http.Header
	body   string
}

// leaseHooks installs the lease's hooks folder for a hook socket served
// by h (none when h is nil), in a folder whose name holds a quote, and
// returns the folder and the calls h saw.
func leaseHooks(t *testing.T, h http.HandlerFunc) (hooks string, calls chan leaseCall) {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "gs'lease")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "h.sock")
	calls = make(chan leaseCall, 8)
	if h != nil {
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			calls <- leaseCall{r.URL.Path, r.Header, string(b)}
			h(w, r)
		})}
		go srv.Serve(ln) //nolint:errcheck
		t.Cleanup(func() { srv.Close() })
	}
	hooks = filepath.Join(t.TempDir(), "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := InstallLeaseStubs(hooks, sock); err != nil {
		t.Fatalf("InstallLeaseStubs: %v", err)
	}
	for _, name := range []string{"pre-receive", "post-receive", "reference-transaction"} {
		info, err := os.Stat(filepath.Join(hooks, name))
		if err != nil || info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("%s: %v %v", name, info, err)
		}
	}
	return hooks, calls
}

// runLeaseHook runs the lease's reference-transaction hook as git runs it
// for receive-pack: from the bare repo gitDir with GIT_DIR ".", state as
// its argument and lines on stdin, with env added to a bare environment.
func runLeaseHook(t *testing.T, hooks, gitDir, state, lines string, env ...string) (code int, stderr string) {
	t.Helper()
	cmd := exec.Command(filepath.Join(hooks, "reference-transaction"), state)
	cmd.Dir = gitDir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "GIT_DIR=."}, env...)
	cmd.Stdin = strings.NewReader(lines)
	var errb strings.Builder
	cmd.Stderr = &errb
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, errb.String()
	case errors.As(err, &exit):
		return exit.ExitCode(), errb.String()
	default:
		t.Fatal(err)
		return -1, ""
	}
}

// The lease's hook sends git's lines as they are, quotes in a ref name
// and all, with the state, git dir, lease token, command id and the push's
// environment as headers, and exits 0 on the server's 204.
func TestLeaseHookSendsTheTransaction(t *testing.T) {
	hooks, calls := leaseHooks(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	gitDir := t.TempDir()
	lines := "0000000000000000000000000000000000000000 1111111111111111111111111111111111111111 refs/heads/it's \"q\"\n"
	code, stderr := runLeaseHook(t, hooks, gitDir, "prepared", lines,
		"GITSTACK_LEASE_TOKEN=tok", "GITSTACK_GIT_COMMAND=cmd1", "GITSTACK_RECEIVE_PACK=1",
		"GITSTACK_PUSHER_ULID=pusher", "GITSTACK_PUSHER_AGENT=1", "GITSTACK_PUSHER_TOKEN=scoped",
		"GITSTACK_PUSH_TOKEN=push", "GITSTACK_REPO_ID=repo", "GITSTACK_REPO_NAME=acme/it's")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	c := <-calls
	if c.path != repocache.HookPath || c.body != lines {
		t.Fatalf("call to %s with body %q, want %s and %q", c.path, c.body, repocache.HookPath, lines)
	}
	want := map[string]string{
		"X-Gitstack-State":                     "prepared",
		"X-Gitstack-Lease-Token":               "tok",
		"X-Gitstack-Command":                   "cmd1",
		"X-Gitstack-Receive-Pack":              "1",
		"X-Gitstack-Env-GITSTACK_PUSHER_ULID":  "pusher",
		"X-Gitstack-Env-GITSTACK_PUSHER_AGENT": "1",
		"X-Gitstack-Env-GITSTACK_PUSHER_TOKEN": "scoped",
		"X-Gitstack-Env-GITSTACK_PUSH_TOKEN":   "push",
		"X-Gitstack-Env-GITSTACK_REPO_ID":      "repo",
		"X-Gitstack-Env-GITSTACK_REPO_NAME":    "acme/it's",
	}
	for k, v := range want {
		if got := c.header.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	// "." made absolute against the hook's folder, which git runs it from.
	dir := c.header.Get("X-Gitstack-Git-Dir")
	if a, err := filepath.EvalSymlinks(dir); err != nil || a != mustEval(t, gitDir) {
		t.Errorf("git dir %q, want %s", dir, gitDir)
	}

	// Outside receive-pack none of the push's headers go.
	if code, stderr := runLeaseHook(t, hooks, gitDir, "committed", lines, "GITSTACK_LEASE_TOKEN=tok"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	c = <-calls
	for _, k := range []string{"X-Gitstack-Receive-Pack", "X-Gitstack-Env-GITSTACK_PUSHER_ULID", "X-Gitstack-Command"} {
		if _, ok := c.header[http.CanonicalHeaderKey(k)]; ok {
			t.Errorf("%s sent outside receive-pack: %q", k, c.header.Get(k))
		}
	}
}

func mustEval(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The lease's hook fails closed (rule 6 of
// docs/design/2026-10-17-cloud-storage.md): without curl, without a
// server on the socket, with no answer in time, and with any answer but
// 2xx (a redirect included) it exits non-zero, which makes git abort a prepared transaction.
// A refusal's reason reaches stderr, which a pushing client sees.
func TestLeaseHookFailsClosed(t *testing.T) {
	prev := leaseHookTimeout
	leaseHookTimeout = time.Second
	t.Cleanup(func() { leaseHookTimeout = prev })
	line := "1111111111111111111111111111111111111111 2222222222222222222222222222222222222222 refs/heads/main\n"

	t.Run("no curl", func(t *testing.T) {
		hooks, calls := leaseHooks(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		cmd := exec.Command(filepath.Join(hooks, "reference-transaction"), "prepared")
		cmd.Dir = t.TempDir()
		cmd.Env = []string{"PATH=" + t.TempDir(), "GIT_DIR=."}
		cmd.Stdin = strings.NewReader(line)
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "curl is not installed") {
			t.Fatalf("without curl: %v, %q", err, out)
		}
		if len(calls) != 0 {
			t.Fatal("the server was called")
		}
	})
	t.Run("no socket", func(t *testing.T) {
		hooks, _ := leaseHooks(t, nil)
		if code, stderr := runLeaseHook(t, hooks, t.TempDir(), "prepared", line); code == 0 {
			t.Fatalf("with no server: exit 0, %q", stderr)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		hooks, _ := leaseHooks(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		})
		start := time.Now()
		code, stderr := runLeaseHook(t, hooks, t.TempDir(), "prepared", line)
		if code == 0 || time.Since(start) > 5*time.Second {
			t.Fatalf("with a hanging server: exit %d after %s, %q", code, time.Since(start), stderr)
		}
	})
	t.Run("409", func(t *testing.T) {
		hooks, _ := leaseHooks(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "gitstack: commit step refused: ref moved", http.StatusConflict)
		})
		code, stderr := runLeaseHook(t, hooks, t.TempDir(), "prepared", line)
		if code == 0 || !strings.Contains(stderr, "gitstack: commit step refused: ref moved") {
			t.Fatalf("with a refusal: exit %d, %q", code, stderr)
		}
	})
	t.Run("redirect", func(t *testing.T) {
		hooks, _ := leaseHooks(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		})
		if code, stderr := runLeaseHook(t, hooks, t.TempDir(), "prepared", line); code == 0 {
			t.Fatalf("with a redirect: exit 0, %q", stderr)
		}
	})
	t.Run("500", func(t *testing.T) {
		hooks, _ := leaseHooks(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		})
		if code, stderr := runLeaseHook(t, hooks, t.TempDir(), "prepared", line); code == 0 {
			t.Fatalf("with a 500: exit 0, %q", stderr)
		}
	})
}

// The stub names the variables and headers the server reads
// (repocache.HookRequestOf): a name that drifts apart would send a push's
// environment, or its lease token, nowhere.
func TestLeaseHookNamesWhatTheServerReads(t *testing.T) {
	body, err := fs.ReadFile("embed/reference-transaction.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(body)
	pairs := [][2]string{
		{repocache.HookTokenHeader, gitcmd.LeaseTokenEnv},
		{repocache.HookCommandHeader, gitcmd.CommandIDEnv},
		{repocache.HookReceivePackHeader, repocache.ReceivePackEnv},
	}
	for _, k := range repocache.PushEnv {
		pairs = append(pairs, [2]string{repocache.HookEnvHeader + k, k})
	}
	for _, p := range pairs {
		if want := `-H "` + p[0] + `: ${` + p[1] + `:-}"`; !strings.Contains(script, want) {
			t.Errorf("the stub does not send %s", want)
		}
	}
	for _, h := range []string{repocache.HookStateHeader, repocache.HookGitDirHeader} {
		if !strings.Contains(script, `-H "`+h+`: `) {
			t.Errorf("the stub does not send %s", h)
		}
	}
}

// zeroOID is git's all-zero object id.
const zeroOID = "0000000000000000000000000000000000000000"

// A transaction that names no ref the truth stores (repocache.Stored) is
// accepted by the stub itself, in every state, with no call to the
// server: there is no server on the socket here, so a call would fail.
// So is any state but prepared, committed and aborted (newer gits'
// "preparing"), which the commit step ignores.
func TestLeaseHookAnswersUnstoredTransactionsItself(t *testing.T) {
	hooks, _ := leaseHooks(t, nil)
	zero := zeroOID
	c1 := "1111111111111111111111111111111111111111"
	unstored := zero + " " + c1 + " HEAD\n" +
		zero + " " + zero + " ORIG_HEAD\n" +
		c1 + " " + zero + " REBASE_HEAD\n" +
		zero + " " + c1 + " refs/worktree/x\n" +
		zero + " " + c1 + " refs/rewritten/onto\n" +
		zero + " " + c1 + " refs/bisect/bad\n"
	for _, state := range []string{"prepared", "committed", "aborted"} {
		if code, stderr := runLeaseHook(t, hooks, t.TempDir(), state, unstored); code != 0 {
			t.Errorf("%s with no stored ref: exit %d, %q", state, code, stderr)
		}
	}
	if code, stderr := runLeaseHook(t, hooks, t.TempDir(), "prepared", ""); code != 0 {
		t.Errorf("an empty transaction: exit %d, %q", code, stderr)
	}
	stored := zero + " " + c1 + " refs/heads/main\n"
	if code, stderr := runLeaseHook(t, hooks, t.TempDir(), "preparing", stored); code != 0 {
		t.Errorf("preparing: exit %d, %q", code, stderr)
	}
	// A stored ref still goes to the server, which is not there.
	if code, _ := runLeaseHook(t, hooks, t.TempDir(), "prepared", unstored+stored); code == 0 {
		t.Error("a transaction naming a stored ref was accepted without the server")
	}
}

// A transaction that names a stored ref anywhere goes to the server
// whole, as git sent it: the lines before the first stored name, which
// the stub has read, and every line after it.
func TestLeaseHookSendsATransactionWithAStoredRefWhole(t *testing.T) {
	hooks, calls := leaseHooks(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	c1 := "1111111111111111111111111111111111111111"
	var b strings.Builder
	b.WriteString(zeroOID + " " + c1 + " HEAD\n")
	b.WriteString(zeroOID + " " + c1 + " refs/worktree/x\n")
	b.WriteString(zeroOID + " " + c1 + " refs/heads/main\n")
	for i := range 3000 {
		fmt.Fprintf(&b, "%s %s refs/gitstack/reviews/R%d/patchsets/1\n", zeroOID, c1, i)
	}
	b.WriteString(zeroOID + " " + c1 + " ORIG_HEAD\n")
	lines := b.String()
	for _, state := range []string{"prepared", "committed", "aborted"} {
		if code, stderr := runLeaseHook(t, hooks, t.TempDir(), state, lines, "GITSTACK_LEASE_TOKEN=tok"); code != 0 {
			t.Fatalf("%s: exit %d, %q", state, code, stderr)
		}
		c := <-calls
		if c.header.Get("X-Gitstack-State") != state || c.body != lines {
			t.Fatalf("%s: sent state %q and %d bytes, want the transaction's %d bytes as they were",
				state, c.header.Get("X-Gitstack-State"), len(c.body), len(lines))
		}
	}
}

// The stub and the commit step agree on what is stored: a one-line
// transaction reaches the server exactly when repocache.Stored says the
// ref is stored. A line the stub cannot split into three fields goes to
// the server too, which refuses it.
func TestLeaseHookAgreesWithStored(t *testing.T) {
	hooks, calls := leaseHooks(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	_, unstored := repocache.StoredNamespaces()
	names := []string{
		"HEAD", "ORIG_HEAD", "FETCH_HEAD", "AUTO_MERGE", "CHERRY_PICK_HEAD", "main", "heads/main",
		"refs", "refs/", "refs/heads/main", "refs/tags/v1", "refs/gitstack/branches/feat/manifest",
		"refs/heads/worktree/x", "refs/worktreex/a", "refs/worktree", "refs/rewritten", "refs/bisectx",
		"refs/heads/it's", `refs/heads/a"b`, "refs/heads/$x", "refs/heads/*", "refs/heads/a b",
		"REFS/heads/main", "xrefs/heads/main", " refs/heads/main",
	}
	for _, p := range unstored {
		names = append(names, p, p+"x", p+"x/y", strings.TrimSuffix(p, "/"), strings.TrimSuffix(p, "/")+"x/y")
	}
	c1 := "1111111111111111111111111111111111111111"
	for _, name := range names {
		code, stderr := runLeaseHook(t, hooks, t.TempDir(), "prepared", zeroOID+" "+c1+" "+name+"\n")
		if code != 0 {
			t.Fatalf("%q: exit %d, %q", name, code, stderr)
		}
		if sent := len(calls) > 0; sent != repocache.Stored(name) {
			t.Errorf("%q: sent to the server %v, repocache.Stored %v", name, sent, repocache.Stored(name))
		}
		for len(calls) > 0 {
			<-calls
		}
	}
	for _, l := range []string{c1 + "\n", zeroOID + " " + c1 + "\n", zeroOID + " " + c1 + " \n"} {
		if code, stderr := runLeaseHook(t, hooks, t.TempDir(), "prepared", l); code != 0 || len(calls) != 1 {
			t.Errorf("unsplittable line %q: exit %d, %d calls, %q", l, code, len(calls), stderr)
		}
		for len(calls) > 0 {
			<-calls
		}
	}
}
