//go:build integration

package integration_test

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

// A deploy with no volume runs the old and the new server together for a
// few minutes (docs/design/2026-11-15-no-volume.md, "The one hard part: two
// servers at once"). Two real servers on the storage core share one
// Postgres and one store: a stack pushed and landed on the old one while
// the new one boots is on both, a push to the new one is on the old one,
// a sign-in on either works on the other and a sign-out on one holds on
// the other, and when the old one stops, the new one takes its cluster
// jobs.
func TestTwoServersOverOneTruth(t *testing.T) {
	home := t.TempDir()
	db := pgtest.Standalone(t)
	shared := []string{
		"HOME=" + home,
		"GITSTACK_ENV_FILE=",
		"GITSTACK_SECRET_KEY=two-servers-secret-key",
		"GITSTACK_DEV_AUTH=true",
		"GITSTACK_SIGNUP_MODE=open",
		"GITSTACK_SEED_DEMO=false",
		"GITSTACK_DATABASE_URL=" + db,
		"GITSTACK_OBJSTORE=file://" + filepath.Join(home, "bucket"),
	}
	oldSrv := newPeerServer(t, home, "old", shared)
	token := mintPeerToken(t, oldSrv.env, "owner")
	oldSrv.start(t)
	if out, err := runEnv(oldSrv.env, "", binServer, "dev", "persist-gs-creds", "--server", oldSrv.url, "--token", token); err != nil {
		t.Fatalf("persist-gs-creds: %v\n%s", err, out)
	}

	// A repo and a two-review stack, on the old server.
	peerAPI(t, oldSrv.url, token, "POST", "/repos", map[string]any{"namespace": "owner", "name": "two", "seed": true}, nil)
	clone := filepath.Join(home, "clone")
	if out, err := runEnv(oldSrv.env, "", "git", "clone", "-q", oldSrv.url+"/owner/two.git", clone); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	mustGitIn(t, clone, "config", "user.email", "owner@gitstack.test")
	mustGitIn(t, clone, "config", "user.name", "owner")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	var reviews []string
	for i := 1; i <= 2; i++ {
		name := fmt.Sprintf("r%d.txt", i)
		writeFile(t, clone, name, name+"\n")
		mustGitIn(t, clone, "add", name)
		created, err := runGSHome(home, clone, "commit", "-m", fmt.Sprintf("R%d commit", i), "--review", "-t", fmt.Sprintf("review %d", i))
		if err != nil {
			t.Fatalf("review create: %v\n%s", err, created)
		}
		id := regexp.MustCompile(`\bR\d+\b`).FindString(created)
		if id == "" {
			t.Fatalf("no review id in:\n%s", created)
		}
		reviews = append(reviews, id)
	}

	// The new server boots while the old one lands the stack.
	newSrv := newPeerServer(t, home, "new", shared)
	booting := make(chan error, 1)
	go func() { booting <- newSrv.startErr() }()
	if out, err := runGSHome(home, clone, "submit", "--stack"); err != nil {
		t.Fatalf("land on the old server: %v\n%s", err, out)
	}
	if err := <-booting; err != nil {
		t.Fatalf("the new server: %v", err)
	}
	t.Cleanup(newSrv.proc.stop)

	landed := lsRemote(t, home, oldSrv.url, token, "refs/heads/main")
	if got := lsRemote(t, home, newSrv.url, token, "refs/heads/main"); got == "" || got != landed {
		t.Fatalf("main on the new server %q; the old one landed %q", got, landed)
	}
	for _, id := range reviews {
		var rev struct {
			Status string `json:"status"`
		}
		peerAPI(t, newSrv.url, token, "GET", "/repos/owner/two/reviews/"+id, nil, &rev)
		if rev.Status != "landed" {
			t.Errorf("%s on the new server is %q; want landed", id, rev.Status)
		}
	}

	// A push to the new server is on the old one.
	mustGitIn(t, clone, "checkout", "-q", "-b", "after", landed)
	writeFile(t, clone, "after.txt", "after\n")
	mustGitIn(t, clone, "add", "after.txt")
	mustGitIn(t, clone, "commit", "-q", "-m", "pushed to the new server")
	pushed := revParse(t, clone, "HEAD")
	if out, err := runEnv(oldSrv.env, clone, "git", "push", "-q", tokenURL(newSrv.url, token)+"/owner/two.git", "after"); err != nil {
		t.Fatalf("push to the new server: %v\n%s", err, out)
	}
	if got := lsRemote(t, home, oldSrv.url, token, "refs/heads/after"); got != pushed {
		t.Fatalf("the old server has after at %q; the new one took %q", got, pushed)
	}

	// Sessions: a sign-in on the old server works on the new one, and a
	// sign-out on the old one holds on the new one.
	cookie := peerSignIn(t, oldSrv.url, "owner")
	if code := meStatus(t, newSrv.url, cookie); code != http.StatusOK {
		t.Fatalf("the new server answers %d to a session the old one minted; want 200", code)
	}
	req, _ := http.NewRequest(http.MethodPost, oldSrv.url+"/logout", nil)
	req.AddCookie(cookie)
	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	waitForPeer(t, "the sign-out to reach the new server", 10*time.Second, func() bool {
		return meStatus(t, newSrv.url, cookie) == http.StatusUnauthorized
	})

	// The old server stops as Railway stops it: it gives its cluster jobs'
	// leases up, and the new one takes every one of them.
	if err := oldSrv.proc.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-oldSrv.proc.exited:
	case <-time.After(60 * time.Second):
		t.Fatalf("the old server did not stop on SIGTERM:\n%s", oldSrv.proc.tail())
	}
	newPID := "-" + strconv.Itoa(newSrv.proc.cmd.Process.Pid) + "-"
	waitForPeer(t, "the new server to hold every cluster job", 30*time.Second, func() bool {
		held, all := jobLeases(t, db, newPID)
		return all > 0 && held == all
	})
}

// peerServer is one server of the pair: its own port, data dir, scratch
// and hook socket over the shared truth.
type peerServer struct {
	url  string
	env  []string
	proc *serverProc
}

func newPeerServer(t *testing.T, home, name string, shared []string) *peerServer {
	t.Helper()
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, name)
	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	env := append(append(os.Environ(), shared...),
		"GITSTACK_PUBLIC_URL="+url,
		"GITSTACK_LISTEN=127.0.0.1:"+strconv.Itoa(port),
		"GITSTACK_SOCKET="+filepath.Join(dir, "s.sock"),
		"GITSTACK_STORAGE_SCRATCH="+filepath.Join(dir, "scratch"),
	)
	return &peerServer{url: url, env: env}
}

func (p *peerServer) startErr() error {
	proc, err := startServerProc(p.env)
	if err != nil {
		return err
	}
	p.proc = proc
	if err := waitReady(p.url, readyBudget, proc); err != nil {
		return fmt.Errorf("%w\n%s", err, proc.tail())
	}
	return nil
}

func (p *peerServer) start(t *testing.T) {
	t.Helper()
	err := p.startErr()
	if p.proc != nil {
		t.Cleanup(p.proc.stop)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func mintPeerToken(t *testing.T, env []string, handle string) string {
	t.Helper()
	token, err := mintToken(env, handle, "--admin")
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func runEnv(env []string, dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Env = env
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func tokenURL(base, token string) string {
	return strings.Replace(base, "http://", "http://owner:"+token+"@", 1)
}

func lsRemote(t *testing.T, home, base, token, ref string) string {
	t.Helper()
	cmd := exec.Command("git", "ls-remote", tokenURL(base, token)+"/owner/two.git", ref)
	cmd.Env = append(os.Environ(), "HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ls-remote %s: %v\n%s", base, err, out)
	}
	sha, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\t")
	return sha
}

// peerAPI calls base's /api/v1+path with token and decodes the answer.
func peerAPI(t *testing.T, base, token, method, path string, body, out any) {
	t.Helper()
	apiAt(t, base+"/api/v1", method, token, path, body, out)
}

var noRedirect = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// devSignIn signs handle in on base and returns its session cookie.
func peerSignIn(t *testing.T, base, handle string) *http.Cookie {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+"/auth/dev/login", strings.NewReader(`{"handle":"`+handle+`"}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	for _, c := range res.Cookies() {
		if c.Name == "gs_session" && c.Value != "" {
			return &http.Cookie{Name: c.Name, Value: c.Value}
		}
	}
	t.Fatalf("dev sign-in on %s set no session (status %d)", base, res.StatusCode)
	return nil
}

func meStatus(t *testing.T, base string, cookie *http.Cookie) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+"/api/v1/me", nil)
	req.AddCookie(cookie)
	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

// jobLeases counts the live cluster job leases and those whose holder
// contains holderPart. It reads them as the rows a no-op update matches:
// only the storage and app packages open Postgres connections.
func jobLeases(t *testing.T, db, holderPart string) (held, all int) {
	t.Helper()
	const live = `UPDATE job_leases SET holder = holder WHERE expires_at > now()`
	held = int(pgtest.Exec(t, db, live+` AND holder LIKE '%' || $1 || '%'`, holderPart))
	all = int(pgtest.Exec(t, db, live))
	return held, all
}

func waitForPeer(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", within, what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
