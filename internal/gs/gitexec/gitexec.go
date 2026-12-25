// Package gitexec runs git in the user's clone for the gs commands. Git
// starts with the user's own environment, config, credential helpers and
// hooks, unlike internal/gitcmd, which isolates the server's git from them.
//
// Only behavior that several commands share is here. A command that needs its
// own error text, environment or stdin builds its own exec.Cmd.
package gitexec

import (
	"context"
	"os/exec"
	"strings"
)

// Output runs git in wd and returns its stdout without surrounding
// whitespace. The error is exec's own: git's stderr is not in its text, only
// in the *exec.ExitError.
func Output(ctx context.Context, wd string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", wd}, args...)...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
