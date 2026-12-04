// Package automerge holds a stack's automerge request until the server can
// act on it. The flag itself is server state keyed by branch: when on, the
// server lands the whole stack once every review is approved and CI is green.
//
// Turning it on waits for the stack to be pushed. Before then the server only
// knows the reviews already pushed, and could land those before the rest of
// the stack arrives. Until the push, the request is a pending entry in the
// branch's git config (branch.<name>.gs-automerge): machine-local, shared by
// every worktree of the clone, and dropped when the branch is deleted.
package automerge

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

func configKey(branch string) string {
	return "branch." + branch + ".gs-automerge"
}

// Pending reports whether automerge is waiting to turn on for branch.
func Pending(ctx context.Context, wd, branch string) bool {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "config", "--bool", "--get", configKey(branch)).Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// SetPending records that automerge should turn on for branch at its next
// successful push.
func SetPending(ctx context.Context, wd, branch string) error {
	if out, err := exec.CommandContext(ctx, "git", "-C", wd, "config", configKey(branch), "true").CombinedOutput(); err != nil {
		return fmt.Errorf("record pending automerge for %s: %v: %s", branch, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ClearPending drops a pending automerge request for branch. No request is
// not an error.
func ClearPending(ctx context.Context, wd, branch string) error {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "config", "--unset", configKey(branch)).CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 5 { // key not set
		return nil
	}
	if err != nil {
		return fmt.Errorf("clear pending automerge for %s: %v: %s", branch, err, strings.TrimSpace(string(out)))
	}
	return nil
}
