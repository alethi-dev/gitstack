package gitcmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// waitFor waits until path exists.
func waitFor(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	t.Fatalf("%s never appeared", path)
}

// A git whose context ends in the middle of a ref transaction leaves no
// lock behind: the lock would fail every later change of the ref.
func TestACanceledGitLeavesNoRefLock(t *testing.T) {
	dir, hooks := filepath.Join(t.TempDir(), "r.git"), t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out, err := Command(context.Background(), Options{Env: []string{
			"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com",
		}}, args...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", "--bare", dir)
	tree := run("--git-dir", dir, "hash-object", "-t", "tree", "-w", os.DevNull)
	commit := run("--git-dir", dir, "commit-tree", tree, "-m", "one")
	ready := filepath.Join(hooks, "ready")
	stub := "#!/bin/sh\n[ \"$1\" = prepared ] || exit 0\n: > '" + ready + "'\nexec sleep 3\n"
	if err := os.WriteFile(filepath.Join(hooks, "reference-transaction"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := Command(ctx, Options{GitDir: dir, Hooks: HooksEnabled, HooksDir: hooks}, "update-ref", "refs/heads/main", commit)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ready)
	lock := filepath.Join(dir, "refs", "heads", "main.lock")
	if _, err := os.Stat(lock); err != nil {
		t.Fatalf("git holds no lock in its prepared hook: %v", err)
	}
	cancel()
	if err := cmd.Wait(); err == nil {
		t.Fatal("the canceled git succeeded")
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the canceled git left its lock: %v", err)
	}
}

// A process that ignores SIGTERM is killed once the grace is over.
func TestStopGentlyKillsAfterTheGrace(t *testing.T) {
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command("sh", "-c", `trap "" TERM; : > "$0"; while :; do sleep 0.05; done`, ready)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	waitFor(t, ready)
	if err := stopGently(cmd.Process, 50*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) {
		t.Fatalf("Wait = %v, want a killed process", err)
	}
	if sig := exit.Sys().(syscall.WaitStatus).Signal(); sig != syscall.SIGKILL {
		t.Fatalf("ended on %v, want SIGKILL", sig)
	}
	if err := stopGently(cmd.Process, time.Second); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("stopping a finished process = %v, want ErrProcessDone", err)
	}
}
