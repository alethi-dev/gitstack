//go:build mage

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pkg/errors"
)

// Machine-wide test slots. testProcs caps one run at half the CPUs, but two
// worktrees testing at once take half each, and a third overloads the
// machine. So every heavy run (mage test, mage ui test, mage ui e2e) first
// takes one of a few slots: an flock on a file in a folder every worktree
// of every clone shares. The kernel drops the lock when the process exits,
// so a killed run never strands its slot.

// testSlotsEnv sets how many heavy test runs may run at once on this
// machine; 0 turns the slots off.
const testSlotsEnv = "GITSTACK_TEST_SLOTS"

// defaultTestSlots is two: each run takes half the CPUs.
const defaultTestSlots = 2

// testSlotPoll is how often a waiting run tries the slots again.
const testSlotPoll = 2 * time.Second

// acquireTestSlot waits for a free test slot and returns its release. what
// names the run in the holder line others see while they wait.
func acquireTestSlot(ctx context.Context, root, what string) (func(), error) {
	slots := defaultTestSlots
	if v := os.Getenv(testSlotsEnv); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return nil, errors.Errorf("%s=%q: want a count of 0 or more", testSlotsEnv, v)
		}
		slots = n
	}
	if slots == 0 {
		return func() {}, nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, errors.Wrap(err, "test slots: find the user cache folder")
	}
	label := fmt.Sprintf("%s in %s (pid %d, since %s)", what, root, os.Getpid(), time.Now().Format("15:04:05"))
	return takeTestSlot(ctx, filepath.Join(cache, "gitstack", "test-slots"), slots, label, os.Stdout, testSlotPoll)
}

// takeTestSlot locks the first free file of slot-0 .. slot-<slots-1> in
// dir and writes label into it. When every slot is held it prints the
// holders once to out and tries again every poll until one frees or ctx
// ends.
func takeTestSlot(ctx context.Context, dir string, slots int, label string, out io.Writer, poll time.Duration) (func(), error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, errors.Wrap(err, "test slots")
	}
	var waitingSince time.Time
	for {
		for i := range slots {
			f, err := tryTestSlot(filepath.Join(dir, fmt.Sprintf("slot-%d", i)), label)
			if err != nil {
				return nil, err
			}
			if f == nil {
				continue
			}
			if !waitingSince.IsZero() {
				fmt.Fprintf(out, "mage: got a test slot after %s\n", time.Since(waitingSince).Round(time.Second))
			}
			return func() { _ = f.Close() }, nil
		}
		if waitingSince.IsZero() {
			waitingSince = time.Now()
			fmt.Fprintf(out, "mage: waiting for a test slot (%d in use; $%s changes the count), held by:\n", slots, testSlotsEnv)
			for i := range slots {
				holder, _ := os.ReadFile(filepath.Join(dir, fmt.Sprintf("slot-%d", i)))
				fmt.Fprintf(out, "  %s\n", strings.TrimSpace(string(holder)))
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// tryTestSlot locks path without waiting. It returns the open file holding
// the lock, with label written into it, or nil when another process holds
// it.
func tryTestSlot(path, label string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, errors.Wrap(err, "test slots")
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, errors.Wrapf(err, "lock %s", path)
	}
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(label+"\n"), 0)
	}
	return f, nil
}
