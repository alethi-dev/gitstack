//go:build integration

package integration_test

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestShutdownDrainsInFlightPush pins the trigger fix for the killed-push
// incident: a deploy's SIGTERM must let a push that is already running
// finish, refuse pushes that start after it, and exit cleanly once the
// running one is done. It boots a dedicated server (the shared suite server
// has to survive the test), holds a push inside pre-receive, sends SIGTERM,
// and asserts:
//
//  1. a new git request during the drain gets 503 with Retry-After;
//  2. the held push completes and its ref is in the truth;
//  3. the server exits 0 after the push, logging a clean drain.
func TestShutdownDrainsInFlightPush(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	dataDir := filepath.Join(home, ".local", "share", "gs")
	dbURL := serverDB(t, dataDir)

	var url, ownerToken string
	proc, err := bootOnFreePort(func(port int) ([]string, string, error) {
		url = fmt.Sprintf("http://127.0.0.1:%d", port)
		env := append(append(os.Environ(), storageEnv(dataDir)...),
			"HOME="+home,
			"GITSTACK_ENV_FILE=",
			"GITSTACK_LISTEN=127.0.0.1:"+fmt.Sprint(port),
			"GITSTACK_SOCKET="+filepath.Join(dataDir, "server.sock"),
			"GITSTACK_PUBLIC_URL="+url,
			"GITSTACK_SECRET_KEY=drain-test-secret-key",
			"GITSTACK_DATABASE_URL="+dbURL,
			"GITSTACK_DEV_AUTH=true",
			"GITSTACK_SIGNUP_MODE=open",
			"GITSTACK_SEED_DEMO=false",
		)
		var err error
		ownerToken, err = mintToken(env, "owner")
		if err != nil {
			return nil, "", err
		}
		return env, url, nil
	})
	if err != nil {
		t.Fatalf("dedicated server not ready: %v", err)
	}
	t.Cleanup(proc.stop)

	// A repo and a local commit to push to it.
	req, _ := http.NewRequest("POST", url+"/api/v1/repos", strings.NewReader(`{"namespace":"owner","name":"site","visibility":"private"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+ownerToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("create repo: %d", res.StatusCode)
	}
	srv := gitServer{dataDir: dataDir, url: url, token: ownerToken}
	bare := serverBare(t, srv, "owner", "site")
	work := t.TempDir()
	mustRunLocal(t, work, "git", "init", "-q", "--initial-branch=main")
	mustRunLocal(t, work, "git", "config", "user.email", "owner@gitstack.test")
	mustRunLocal(t, work, "git", "config", "user.name", "owner")
	writeFile(t, work, "a.txt", "a\n")
	mustRunLocal(t, work, "git", "add", "a.txt")
	mustRunLocal(t, work, "git", "commit", "-q", "-m", "a")
	tip := strings.TrimSpace(mustRunLocal(t, work, "git", "rev-parse", "HEAD"))
	pushURL := strings.Replace(url, "http://", "http://gs:"+ownerToken+"@", 1) + "/owner/site.git"

	coord := holdPreReceiveAfterAccept(t, bare)
	type pushOut struct {
		out string
		err error
	}
	done := make(chan pushOut, 1)
	go func() {
		// A plain git push (no gs config for this server is needed): the
		// branch push runs both hooks and moves a ref, which is all the drain
		// has to protect.
		cmd := exec.Command("git", "-c", "credential.helper=", "push", "-q", pushURL, "HEAD:refs/heads/feat")
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.CombinedOutput()
		done <- pushOut{string(out), err}
	}()
	coord.waitHeld(t, 30*time.Second)

	// The deploy restart arrives while the push is in flight.
	if err := proc.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM: %v", err)
	}

	// 1. New git requests are refused during the drain. The flag flips a
	// moment after the signal, so poll for the first refusal.
	advertise := func() (int, string) {
		req, _ := http.NewRequest("GET", url+"/owner/site.git/info/refs?service=git-receive-pack", nil)
		req.Header.Set("Authorization", "Bearer "+ownerToken)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, ""
		}
		defer res.Body.Close()
		return res.StatusCode, res.Header.Get("Retry-After")
	}
	deadline := time.Now().Add(10 * time.Second)
	status, retryAfter := 0, ""
	for time.Now().Before(deadline) {
		status, retryAfter = advertise()
		if status == http.StatusServiceUnavailable {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if status != http.StatusServiceUnavailable {
		t.Fatalf("info/refs during drain = %d; want 503\nserver output:\n%s", status, proc.tail())
	}
	if retryAfter == "" {
		t.Error("drain 503 without Retry-After")
	}
	select {
	case res := <-done:
		t.Fatalf("held push returned during the drain before being released: err=%v\n%s", res.err, res.out)
	default:
	}

	// 2. Let the held push finish: it must complete, not be killed.
	coord.release(t)
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatalf("in-flight push failed during shutdown: %v\n%s\nserver output:\n%s", res.err, res.out, proc.tail())
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("held push did not finish after release\nserver output:\n%s", proc.tail())
	}
	// The draining server refuses the read that would sync its cache, so
	// the ref is read from the truth, where the push committed it.
	if got := truthRefs(t, dataDir, serverRepoID(t, dataDir, "owner", "site"))["refs/heads/feat"]; got != tip {
		t.Errorf("feat in the truth = %q after the drained push; want %s", got, tip)
	}

	// 3. The server exits cleanly once the push is done.
	select {
	case <-proc.exited:
	case <-time.After(30 * time.Second):
		t.Fatalf("server did not exit after the drained push\nserver output:\n%s", proc.tail())
	}
	if proc.waitErr != nil {
		t.Errorf("server exit = %v; want 0\nserver output:\n%s", proc.waitErr, proc.tail())
	}
	if out := proc.tail(); !strings.Contains(out, "git drain complete") {
		t.Errorf("server output lacks 'git drain complete':\n%s", out)
	}
}
