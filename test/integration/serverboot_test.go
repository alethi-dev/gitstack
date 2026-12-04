//go:build integration

package integration_test

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Every server this suite starts goes through startServerProc + waitReady, so
// a boot that goes wrong reports what the server said instead of a bare
// stopwatch reading.
//
// The failure this replaces: the old helper pointed http.DefaultClient (no
// per-request timeout) at the health endpoint on a loop, discarded the
// server's stderr, and never looked at the child process. A server that died
// at startup, or a single probe that hung, produced the same message a slow
// boot did - "timed out after 1m0s", with every byte of evidence thrown away
// - after burning the whole budget. That is unreadable as a CI failure and it
// trains people to re-run rather than look.
const (
	// readyBudget is the readiness budget for every server the suite starts.
	// It is generous on purpose and no longer expensive: a dead server is
	// reported the moment it exits, so the budget is only ever spent on a
	// server that is alive and still working through its startup.
	// It replaces three per-call-site budgets, two of which were 30s; a
	// server that is merely slow is worth waiting for, and this is now the
	// single knob to turn if the suite should give up on a wedged one sooner.
	readyBudget = 60 * time.Second

	// readyProbe bounds one health probe. Without it a single request that
	// connects but never answers consumes the entire budget in one call and
	// the loop never gets to retry.
	readyProbe = 2 * time.Second

	// readyPoll is the gap between probes.
	readyPoll = 20 * time.Millisecond

	// serverLogTail caps how much captured server output a failure prints.
	serverLogTail = 4000

	// stopGrace bounds how long stop waits for the server to be reaped.
	// The wait is not just waitpid: exec.Cmd.Wait also waits for the stderr
	// copy goroutine, which ends only when every copy of the pipe's write
	// end is closed. git-upload-pack and git-receive-pack inherit that fd
	// (internal/server/httpapi/git.go:101 and :225 set cmd.Stderr =
	// os.Stderr) and SIGKILL to the server never reaches them, so an
	// unbounded receive would hang teardown behind an orphaned child.
	stopGrace = 10 * time.Second

	// bootAttempts bounds how many times a caller re-reserves a port and
	// tries again after losing the race for it.
	bootAttempts = 3
)

// serverLog collects a server's stderr. os/exec fills it from its own
// copy goroutine while the test goroutine reads it, so it needs the mutex.
type serverLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *serverLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *serverLog) tail() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := strings.TrimSpace(l.buf.String())
	if s == "" {
		return "(server produced no output)"
	}
	if len(s) > serverLogTail {
		s = "...(earlier output truncated)...\n" + s[len(s)-serverLogTail:]
	}
	return s
}

// serverProc is a running gitstack-server subprocess with its stderr captured
// and its exit observable.
type serverProc struct {
	cmd     *exec.Cmd
	log     *serverLog
	exited  chan struct{}
	waitErr error // valid once exited is closed
}

// startServerProc launches `gitstack-server serve`. A nil env inherits the
// current process environment, which is how the shared suite server is
// configured (TestMain exports GITSTACK_ENV_FILE); the dedicated per-test
// servers pass their own.
func startServerProc(env []string) (*serverProc, error) {
	cmd := exec.Command(binServer, "serve")
	cmd.Env = env
	out := &serverLog{}
	cmd.Stdout = io.Discard
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &serverProc{cmd: cmd, log: out, exited: make(chan struct{})}
	trackServer(p)
	go func() {
		p.waitErr = cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

// stop kills the server and reaps it. Safe to call more than once.
func (p *serverProc) stop() {
	if p == nil || p.cmd.Process == nil {
		return
	}
	untrackServer(p)
	_ = p.cmd.Process.Kill()
	select {
	case <-p.exited:
	case <-time.After(stopGrace):
	}
}

// tail returns the server's captured output for an error message.
func (p *serverProc) tail() string {
	if p == nil {
		return "(server output not captured)"
	}
	return p.log.tail()
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// portTaken reports whether a dead server's output says something else already
// held its listen address. The string is the kernel's, surfaced unwrapped by
// the server's bind error; TestWaitReadyReportsDeadServer pins that it reaches
// us, which is why that assertion is load-bearing rather than a nicety.
func portTaken(out string) bool {
	return strings.Contains(out, "address already in use")
}

// bootOnFreePort reserves a port, calls prepare to materialise the server's
// configuration on it, starts the server and waits for it to answer.
//
// freePort closes its listener before returning the number, and every caller
// then spends seconds minting device tokens before the server binds. Anything
// on the machine can claim the port in between, and something routinely might:
// `go test -tags integration ./...` runs this package alongside 130 others, 20
// of which bind ephemeral ports in their own tests, and a second worktree's
// suite can be running on the same box. When we lose that race the server
// exits at once and the answer is a different port, not a failed suite.
//
// Only a bind collision is retried. A server that dies for any other reason is
// reported immediately, with its own output, exactly as before.
func bootOnFreePort(prepare func(port int) (env []string, base string, err error)) (*serverProc, error) {
	return bootWith(freePort, prepare)
}

// bootWith is bootOnFreePort with the port source injected, so the retry can
// be tested without waiting for a real collision.
func bootWith(reserve func() (int, error), prepare func(port int) ([]string, string, error)) (*serverProc, error) {
	var lastErr error
	for attempt := 1; attempt <= bootAttempts; attempt++ {
		port, err := reserve()
		if err != nil {
			return nil, fmt.Errorf("free port: %w", err)
		}
		env, base, err := prepare(port)
		if err != nil {
			return nil, err
		}
		proc, err := startServerProc(env)
		if err != nil {
			return nil, fmt.Errorf("start server: %w", err)
		}
		readyErr := waitReady(base, readyBudget, proc)
		if readyErr == nil {
			return proc, nil
		}
		out := proc.tail()
		proc.stop()
		if !portTaken(out) {
			return nil, readyErr
		}
		lastErr = fmt.Errorf("attempt %d/%d on port %d: %w", attempt, bootAttempts, port, readyErr)
	}
	return nil, lastErr
}

// waitReady polls proc's health endpoint until it answers 200 or the budget
// runs out. proc may be nil, in which case the process is not watched.
//
// /api/v1/health is ungated on purpose (internal/server/httpapi/routes.go:132-134,
// pinned by TestHealthIsAnonymous), so readiness never needs a credential.
func waitReady(base string, timeout time.Duration, proc *serverProc) error {
	client := &http.Client{Timeout: readyProbe}
	defer client.CloseIdleConnections()

	start := time.Now()
	deadline := start.Add(timeout)
	var (
		probes     int
		lastErr    error
		lastStatus int
	)
	for {
		probes++
		req, err := http.NewRequest(http.MethodPost, base+"/api/v1/health", strings.NewReader("{}"))
		if err != nil {
			return fmt.Errorf("build health request: %w", err)
		}
		res, err := client.Do(req)
		if err != nil {
			lastErr = err
		} else {
			_, _ = io.Copy(io.Discard, res.Body)
			res.Body.Close()
			lastErr = nil
			lastStatus = res.StatusCode
			if res.StatusCode == http.StatusOK {
				return nil
			}
		}

		// A server that has exited is never going to become ready. Report its
		// own diagnosis now rather than spending the rest of the budget on a
		// corpse and then blaming the clock.
		if proc != nil {
			select {
			case <-proc.exited:
				return fmt.Errorf("server exited %s into startup (%v); server output:\n%s",
					time.Since(start).Round(time.Millisecond), proc.waitErr, proc.tail())
			default:
			}
		}

		if !time.Now().Before(deadline) {
			return fmt.Errorf("not ready after %s (%d probes, budget %s; last transport error: %v; last status: %d); server output:\n%s",
				time.Since(start).Round(time.Millisecond), probes, timeout, lastErr, lastStatus, proc.tail())
		}
		time.Sleep(readyPoll)
	}
}

// TestWaitReadyReportsDeadServer pins the behaviour the readiness helper
// exists for. A server whose port is already taken exits at once, and the
// address it collided on is the whole diagnosis - but the port keeps
// accepting connections (something else is listening on it), so the probe
// connects and then hangs. The old helper handled neither case: it had no
// per-probe timeout and never looked at the child, so it spent the full
// budget and reported the stopwatch.
func TestWaitReadyReportsDeadServer(t *testing.T) {
	t.Parallel()

	// Hold the port ourselves. The listener accepts but never answers, which
	// is what makes a probe hang.
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold port: %v", err)
	}
	defer blocker.Close()
	port := blocker.Addr().(*net.TCPAddr).Port
	url := fmt.Sprintf("http://127.0.0.1:%d", port)

	home := t.TempDir()
	dataDir := filepath.Join(home, ".local", "share", "gs")
	proc, err := startServerProc(append(append(os.Environ(), storageEnv(dataDir)...),
		"HOME="+home,
		"GITSTACK_ENV_FILE=", // never inherit the shared suite's dotenv file
		"GITSTACK_LISTEN=127.0.0.1:"+strconv.Itoa(port),
		"GITSTACK_SOCKET="+filepath.Join(dataDir, "server.sock"),
		"GITSTACK_PUBLIC_URL="+url,
		"GITSTACK_SECRET_KEY=dead-server-test-secret-key",
		"GITSTACK_DATABASE_URL="+serverDB(t, dataDir),
		"GITSTACK_DEV_AUTH=true",
		"GITSTACK_SIGNUP_MODE=open",
		"GITSTACK_SEED_DEMO=false",
	))
	if err != nil {
		t.Fatalf("start server: %v", err)
	}
	defer proc.stop()

	start := time.Now()
	err = waitReady(url, readyBudget, proc)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("waitReady succeeded against a server that could not bind its port")
	}
	// Generous, but far below the budget: the point is that the budget is not
	// what ends the wait.
	if elapsed > 30*time.Second {
		t.Errorf("waitReady took %s to notice a dead server; want a fast exit well inside the %s budget", elapsed, readyBudget)
	}
	if !strings.Contains(err.Error(), "exited") {
		t.Errorf("error does not report the process exit: %v", err)
	}
	// Naming the port pins that the server we started is the one that died,
	// on the address we made it collide on, rather than some other bind
	// failure that happens to read the same.
	//
	// Load-bearing, not decoration: portTaken keys the boot retry on this
	// same string, so this assertion is what stops it silently going dead.
	if !strings.Contains(err.Error(), "address already in use") ||
		!strings.Contains(err.Error(), strconv.Itoa(port)) {
		t.Errorf("error does not carry the server's own diagnosis for port %d: %v", port, err)
	}
}

// TestBootRetriesAfterLosingItsPort pins that a boot which loses the race for
// its reserved port tries another one instead of failing the suite.
func TestBootRetriesAfterLosingItsPort(t *testing.T) {
	// Hold a port for the whole test so the first attempt is guaranteed to
	// lose it, exactly as another process on the machine would.
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold port: %v", err)
	}
	defer blocker.Close()
	taken := blocker.Addr().(*net.TCPAddr).Port

	home := t.TempDir()
	dataDir := filepath.Join(home, ".local", "share", "gs")
	dbURL := serverDB(t, dataDir)

	reserves := 0
	reserve := func() (int, error) {
		reserves++
		if reserves == 1 {
			return taken, nil
		}
		return freePort()
	}

	proc, err := bootWith(reserve, func(port int) ([]string, string, error) {
		url := fmt.Sprintf("http://127.0.0.1:%d", port)
		return append(append(os.Environ(), storageEnv(dataDir)...),
			"HOME="+home,
			"GITSTACK_ENV_FILE=", // never inherit the shared suite's dotenv file
			"GITSTACK_LISTEN=127.0.0.1:"+strconv.Itoa(port),
			"GITSTACK_SOCKET="+filepath.Join(dataDir, "server.sock"),
			"GITSTACK_PUBLIC_URL="+url,
			"GITSTACK_SECRET_KEY=boot-retry-test-secret-key",
			"GITSTACK_DATABASE_URL="+dbURL,
			"GITSTACK_DEV_AUTH=true",
			"GITSTACK_SIGNUP_MODE=open",
			"GITSTACK_SEED_DEMO=false",
		), url, nil
	})
	if err != nil {
		t.Fatalf("boot did not recover from losing its reserved port: %v", err)
	}
	if proc == nil {
		t.Fatal("boot reported success but returned no server process")
	}
	t.Cleanup(proc.stop)
	if reserves != 2 {
		t.Errorf("reserved %d ports; want exactly 2 (the one we squatted, then one that worked)", reserves)
	}
}

// mintToken runs gitstack-server dev mint-device-token for handle (plus
// extra flags such as --admin or --email) and returns the device token. A
// nil env inherits this process's environment, as startServerProc does.
func mintToken(env []string, handle string, extra ...string) (string, error) {
	args := append([]string{"dev", "mint-device-token", "--handle", handle, "--name", handle + "-test"}, extra...)
	cmd := exec.Command(binServer, args...)
	if env != nil {
		cmd.Env = env
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("mint-device-token %s: %w\n%s", handle, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}
