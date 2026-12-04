//go:build integration

package integration_test

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Everything a suite run writes to disk lives under one root directory,
// os.MkdirTemp(os.TempDir(), suiteDirPrefix+"run-"): the built binaries, the
// suite HOME, and a tmp/ that TestMain exports as TMPDIR, so every t.TempDir
// and every temp file a gs, git or server child makes lands inside it too.
//
// A deferred RemoveAll is not enough on its own. Deferred calls do not run
// when the test binary dies from a `go test -timeout` panic or a signal, and
// killed runs used to leave their binaries (about 10 MB each) and their
// t.TempDir trees in $TMPDIR for good. Two things cover that now:
//   - cleanupOnSignal stops every server and removes the root on SIGINT or
//     SIGTERM before exiting.
//   - sweepStaleSuiteDirs removes roots that earlier killed runs left behind.
//     A timeout panic cannot be intercepted, so this is the only cleanup for
//     that case.
const (
	// suiteDirPrefix names every directory this suite creates directly in
	// $TMPDIR. Older layouts used gs-integration-bin-* and
	// gs-integration-home-*; the sweep matches those too.
	suiteDirPrefix = "gs-integration-"

	// staleSuiteDirAge is how old a suite directory must be before the sweep
	// deletes it. Other worktrees may be running this suite concurrently on
	// the same machine, and their roots look exactly like a leftover one. A
	// full run takes minutes, so nothing this old belongs to a live run.
	staleSuiteDirAge = 6 * time.Hour
)

// sweepStaleSuiteDirs removes directories in tmp named with suiteDirPrefix
// whose modification time is older than staleSuiteDirAge, and returns the
// paths it removed. It never touches anything else in tmp.
func sweepStaleSuiteDirs(tmp string, now time.Time) []string {
	entries, err := os.ReadDir(tmp)
	if err != nil {
		return nil
	}
	var removed []string
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), suiteDirPrefix) {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < staleSuiteDirAge {
			continue
		}
		path := filepath.Join(tmp, e.Name())
		if err := os.RemoveAll(path); err == nil {
			removed = append(removed, path)
		}
	}
	return removed
}

// liveServers is every server started through startServerProc and not yet
// stopped, so a signal can stop the per-test servers too, not only the shared
// one. An orphaned server would keep writing into the root being removed.
var liveServers = struct {
	sync.Mutex
	procs map[*serverProc]struct{}
}{procs: map[*serverProc]struct{}{}}

func trackServer(p *serverProc) {
	liveServers.Lock()
	defer liveServers.Unlock()
	liveServers.procs[p] = struct{}{}
}

func untrackServer(p *serverProc) {
	liveServers.Lock()
	defer liveServers.Unlock()
	delete(liveServers.procs, p)
}

// stopAllServers kills every tracked server at once, then waits for them
// together, so the total wait is one stopGrace rather than one per server.
func stopAllServers() {
	liveServers.Lock()
	procs := make([]*serverProc, 0, len(liveServers.procs))
	for p := range liveServers.procs {
		procs = append(procs, p)
	}
	liveServers.Unlock()

	var wg sync.WaitGroup
	for _, p := range procs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.stop()
		}()
	}
	wg.Wait()
}

// cleanupOnSignal installs a SIGINT/SIGTERM handler that stops every server,
// removes root and exits with the conventional 128+signal status. Tests may
// still be running when it fires; they are about to die anyway.
func cleanupOnSignal(root string) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	go func() {
		sig := <-ch
		fmt.Fprintf(os.Stderr, "integration: caught %v; stopping servers and removing %s\n", sig, root)
		stopAllServers()
		removeAllRetry(root)
		code := 1
		if s, ok := sig.(syscall.Signal); ok {
			code = 128 + int(s)
		}
		os.Exit(code)
	}()
}

// removeAllRetry is os.RemoveAll with a few retries: a test or child process
// still writing into the tree can make one pass fail with "directory not
// empty".
func removeAllRetry(path string) {
	for range 5 {
		if err := os.RemoveAll(path); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err := os.RemoveAll(path); err != nil {
		fmt.Fprintf(os.Stderr, "integration: could not remove %s: %v\n", path, err)
	}
}

func TestSweepStaleSuiteDirs(t *testing.T) {
	tmp := t.TempDir()
	now := time.Now()
	old := now.Add(-staleSuiteDirAge - time.Minute)
	fresh := now.Add(-staleSuiteDirAge + time.Minute)
	for name, mtime := range map[string]time.Time{
		"gs-integration-run-1":  old,   // killed run: swept
		"gs-integration-bin-2":  old,   // pre-root layout: swept
		"gs-integration-home-3": fresh, // may be a live run elsewhere: kept
		"tui-integration-4":     old,   // not ours: kept
	} {
		dir := filepath.Join(tmp, name)
		if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dir, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	// A regular file with the prefix is never ours to remove.
	file := filepath.Join(tmp, "gs-integration-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}

	removed := sweepStaleSuiteDirs(tmp, now)
	slices.Sort(removed)
	want := []string{filepath.Join(tmp, "gs-integration-bin-2"), filepath.Join(tmp, "gs-integration-run-1")}
	if !slices.Equal(removed, want) {
		t.Fatalf("removed %v, want %v", removed, want)
	}
	for _, keep := range []string{"gs-integration-home-3", "tui-integration-4", "gs-integration-file"} {
		if _, err := os.Stat(filepath.Join(tmp, keep)); err != nil {
			t.Errorf("%s should survive the sweep: %v", keep, err)
		}
	}
}
