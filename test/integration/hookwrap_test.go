//go:build integration

package integration_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Hook wrappers let a test hold a server-side receive-pack at a chosen point
// so it can be killed, or the server signalled, deterministically. The
// wrapper replaces the server's real pre-receive stub, runs it, and only when
// the stub accepted (exit 0) publishes receive-pack's pid to a coordination
// directory and blocks until the test drops a "go" file there. So the push is
// held exactly where a deploy restart once killed it: after the pre-receive
// hook returned 0 and before git commits any ref. Coordination is by files,
// never by sleeping, so the point is exact on every run.

// hookCoord is the coordination directory one wrapped hook talks through.
type hookCoord struct {
	dir string
}

// pidFile is where the wrapper publishes the receive-pack pid once the real
// stub has accepted the push.
func (c hookCoord) pidFile() string { return filepath.Join(c.dir, "receive-pack.pid") }

// release lets the held hook return (and receive-pack continue, if it is
// still alive).
func (c hookCoord) release(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(c.dir, "go"), nil, 0o644); err != nil {
		t.Fatalf("release hook: %v", err)
	}
}

// waitHeld blocks until the wrapper reports that the real stub accepted the
// push and receive-pack is now held, and returns receive-pack's pid.
func (c hookCoord) waitHeld(t *testing.T, budget time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(c.pidFile()); err == nil {
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatalf("receive-pack pid file %q: %v", b, err)
			}
			return pid
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pre-receive did not reach the hold point within %s", budget)
	return 0
}

// holdPreReceiveAfterAccept wraps the pre-receive stub of the server whose
// repo cache is bare so an accepted push to that repo is held after the
// hook returned 0. Under the storage core every push runs receive-pack in
// the repo's cache with the server's one hooks folder
// (<scratch>/core/hooks, beside the caches), so the wrapper holds only a
// hook running in bare (git runs a bare repo's hooks in its folder) and
// hands every other repo's push straight to the real stub. The stub is
// replaced and restored by renames, so a push meanwhile never finds no
// hook. The original stub is restored on cleanup and the held hook
// released, so a test failure never leaves the shared server wedged.
func holdPreReceiveAfterAccept(t *testing.T, bare string) hookCoord {
	t.Helper()
	coord := hookCoord{dir: t.TempDir()}
	hook := preReceiveStub(bare)
	real := hook + ".real"
	target, err := filepath.EvalSymlinks(bare)
	if err != nil {
		t.Fatalf("resolve the repo's cache: %v", err)
	}
	stub, err := os.ReadFile(hook)
	if err != nil {
		t.Fatalf("read real pre-receive: %v", err)
	}
	if err := os.WriteFile(real, stub, 0o755); err != nil {
		t.Fatalf("stash real pre-receive: %v", err)
	}
	script := fmt.Sprintf(`#!/bin/sh
# integration-test wrapper: run the real GitStack stub, then hold receive-pack
# after an accept until the test releases it, for one repo's pushes only.
if [ "$(pwd -P)" != %s ]; then
  exec %s
fi
coord=%s
cat > "$coord/stdin"
%s < "$coord/stdin"
rc=$?
if [ "$rc" -eq 0 ]; then
  echo "$PPID" > "$coord/receive-pack.pid.tmp" && mv "$coord/receive-pack.pid.tmp" "$coord/receive-pack.pid"
  while [ ! -e "$coord/go" ]; do sleep 0.05; done
fi
exit "$rc"
`, shellQuote(target), shellQuote(real), shellQuote(coord.dir), shellQuote(real))
	tmp := hook + ".wrap"
	if err := os.WriteFile(tmp, []byte(script), 0o755); err != nil {
		t.Fatalf("write pre-receive wrapper: %v", err)
	}
	if err := os.Rename(tmp, hook); err != nil {
		t.Fatalf("install pre-receive wrapper: %v", err)
	}
	t.Cleanup(func() {
		coord.release(t)
		restorePreReceive(t, bare)
	})
	return coord
}

// preReceiveStub is the pre-receive stub the server whose repo cache is
// bare runs every push with: <scratch>/core/hooks/pre-receive, the hooks
// folder beside its cache root.
func preReceiveStub(bare string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(bare)), "hooks", "pre-receive")
}

// restorePreReceive puts the real stub back, for a test that wants the hooks
// normal again before its next push. Idempotent: once the real stub is back
// in place there is nothing to do, so the wrapper's cleanup can call it too.
func restorePreReceive(t *testing.T, bare string) {
	t.Helper()
	hook := preReceiveStub(bare)
	real := hook + ".real"
	if _, err := os.Stat(real); err != nil {
		return
	}
	if err := os.Rename(real, hook); err != nil {
		t.Fatalf("restore real pre-receive: %v", err)
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
