// Package gitexec runs git in the user's clone for the gs commands. Git
// starts with the user's own environment, config, credential helpers and
// hooks, unlike internal/gitcmd, which isolates the server's git from them.
//
// Only behavior that several commands share is here. A command that needs its
// own error text, environment or stdin builds its own exec.Cmd.
package gitexec

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/commithooks"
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

// RunNoHooks runs a git command that moves HEAD, the index or a branch
// (checkout, reset, rebase, revert, cherry-pick) with every hook off and no
// editor, and puts git's output in the error. Hooks are off because gs's own
// rewrites never run the user's: a rebase that restacks reviews would
// otherwise run prepare-commit-msg and post-commit on every commit it
// replays. The editor is off so that no command blocks on a message prompt.
func RunNoHooks(ctx context.Context, wd string, args ...string) error {
	full := append(append([]string{"-C", wd}, commithooks.OffArgs()...), args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(cmd.Environ(), "GIT_EDITOR=true", "GIT_SEQUENCE_EDITOR=true")
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(output.String()); msg != "" {
			return fmt.Errorf("git %s: %w\n%s", args[0], err, msg)
		}
		return fmt.Errorf("git %s: %w", args[0], err)
	}
	return nil
}

// RefExists reports whether ref resolves to a commit in wd.
func RefExists(ctx context.Context, wd, ref string) bool {
	return exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--verify", "--quiet", ref+"^{commit}").Run() == nil
}

// CommitID is the full id of the commit rev names. git reset and git
// checkout take it in place of --end-of-options, which they refuse in an
// older git, such as Debian 12's 2.39: an id is never read as an option.
func CommitID(ctx context.Context, wd, rev string) (string, error) {
	return Output(ctx, wd, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
}
