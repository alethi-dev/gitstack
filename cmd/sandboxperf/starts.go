package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// starts times the process starts of the storage core's commit-step hook
// stub on this machine, alone: the plan's biggest push cost on macOS
// (docs/design/2026-10-24-storage-performance.md, "Where the time goes").
// It prints the medians of `sh` starting the server binary, of the
// one-curl stub against a socket that is not there, so the run ends where
// the server's part would begin, of `git rev-parse` alone and of
// `sh -c :`.
func starts(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("starts", flag.ContinueOnError)
	server := fs.String("server", "", "the gitstack-server binary the stub starts")
	runs := fs.Int("runs", 30, "runs of each")
	work := fs.String("work", "", "scratch folder for a bare repo")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *server == "" || *work == "" {
		return fmt.Errorf("starts: --server and --work are required")
	}
	bare := filepath.Join(*work, "starts.git")
	if _, err := os.Stat(bare); err != nil {
		if out, err := exec.CommandContext(ctx, "git", "init", "--bare", "-q", bare).CombinedOutput(); err != nil {
			return fmt.Errorf("git init: %w\n%s", err, out)
		}
	}
	env := append(os.Environ(), "GIT_DIR="+bare, "GITSTACK_HOOK_SOCKET="+filepath.Join(*work, "no.sock"))
	serverStart := func() *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", `exec "$0" --version </dev/null >/dev/null 2>&1`, *server)
	}
	cases := []struct {
		name    string
		cmd     func() *exec.Cmd
		failing bool
	}{
		// The stub before P1 ran the server binary: what one start of it
		// costs. gitstack-server has no --version flag, so it prints its
		// usage and exits 1; the case times the start, not the answer.
		{"server binary start (sh, the server binary)", serverStart, true},
		// The stub as P1 built it (one curl to the socket), to the same
		// missing socket.
		{"curl stub (sh, curl --unix-socket)", func() *exec.Cmd {
			return exec.CommandContext(ctx, "sh", "-c", `exec curl -sf --unix-socket "$GITSTACK_HOOK_SOCKET" http://hook/ </dev/null >/dev/null 2>&1`)
		}, true},
		{"git rev-parse --git-dir", func() *exec.Cmd { return exec.CommandContext(ctx, "git", "rev-parse", "--git-dir") }, false},
		{"sh -c :", func() *exec.Cmd { return exec.CommandContext(ctx, "sh", "-c", ":") }, false},
	}
	for _, c := range cases {
		ms := make([]float64, 0, *runs)
		for i := 0; i <= *runs; i++ {
			cmd := c.cmd()
			cmd.Env = env
			start := time.Now()
			err := cmd.Run()
			d := time.Since(start)
			if err != nil && !c.failing {
				return fmt.Errorf("%s: %w", c.name, err)
			}
			if i > 0 { // the first run warms the page cache
				ms = append(ms, float64(d.Microseconds())/1000)
			}
		}
		fmt.Printf("| %s | %s |\n", c.name, num(median(ms)))
	}
	return nil
}
