// Package commithooks runs a repository's commit hooks for the commits a
// user authors with gs commit and gs amend, the way git commit runs them,
// and holds the switch that keeps every hook off for the commits gs builds
// itself (restacks, syncs, reverts, autostack carves).
//
// gs builds the user's commit with git commit-tree, which runs no hooks, so
// commitop calls this package at the points where git commit would:
// pre-commit before the tree is written, prepare-commit-msg and commit-msg
// on the message file, and post-commit once the commit is in place.
//
// Hooks run through `git hook run` (git 2.36 and newer), which finds them
// exactly as git commit does (core.hooksPath, a linked worktree's common git
// dir) and gives them git's environment (cwd at the worktree root, GIT_DIR in
// a linked worktree, GIT_PREFIX). gs supports older git, so on git before
// 2.36 the hook is found with `git rev-parse --git-path hooks` and executed
// directly from the worktree root.
package commithooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// Mode says which of the repo's commit hooks a commit runs. The zero value,
// None, runs none, so a commit-building call runs hooks only when its caller
// asks for them.
type Mode int

const (
	// None runs no hooks: every commit gs builds itself.
	None Mode = iota
	// All runs pre-commit, prepare-commit-msg, commit-msg and post-commit,
	// as git commit does.
	All
	// NoVerify runs prepare-commit-msg and post-commit only, as
	// git commit --no-verify does.
	NoVerify
)

// OffArgs returns git's global options that turn every hook off for one git
// command: `git <OffArgs()...> rebase ...`. Every git command gs runs to
// build, replay or rewrite commits on its own takes them, so a restack
// never runs the user's hooks (git rebase alone runs pre-rebase,
// prepare-commit-msg, post-commit, post-checkout and post-rewrite).
func OffArgs() []string {
	return []string{"-c", "core.hooksPath=" + os.DevNull}
}

// HookError is a hook that exited non-zero.
type HookError struct {
	Hook string
	Err  error
}

func (e *HookError) Error() string {
	var ee *exec.ExitError
	if errors.As(e.Err, &ee) && ee.ExitCode() > 0 {
		return fmt.Sprintf("the %s hook failed (exit status %d)", e.Hook, ee.ExitCode())
	}
	return fmt.Sprintf("the %s hook failed: %v", e.Hook, e.Err)
}

func (e *HookError) Unwrap() error { return e.Err }

// Runner runs one commit's hooks in one worktree.
type Runner struct {
	mode    Mode
	workdir string
	top     string
	index   string
	msgFile string
	// Out receives the hooks' stdout and stderr, as git sends both to its
	// stderr. Defaults to os.Stderr.
	Out io.Writer
}

// New returns a Runner for a commit in the worktree that holds workdir, or
// nil when mode is None (a nil Runner runs nothing).
func New(ctx context.Context, workdir string, mode Mode) (*Runner, error) {
	if mode == None {
		return nil, nil
	}
	top, err := gitOut(ctx, workdir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("hooks: find the worktree root: %w", err)
	}
	// --git-path prints paths relative to the directory git runs in, so ask
	// from the worktree root and resolve against it.
	paths, err := gitOut(ctx, top, "rev-parse", "--git-path", "index", "--git-path", "COMMIT_EDITMSG")
	if err != nil {
		return nil, fmt.Errorf("hooks: find the index: %w", err)
	}
	lines := strings.Split(paths, "\n")
	if len(lines) != 2 {
		return nil, fmt.Errorf("hooks: rev-parse --git-path printed %q", paths)
	}
	return &Runner{
		mode:    mode,
		workdir: workdir,
		top:     top,
		index:   absUnder(top, lines[0]),
		msgFile: absUnder(top, lines[1]),
		Out:     os.Stderr,
	}, nil
}

// PreCommit runs the pre-commit hook. It runs before the commit's tree is
// written, so whatever the hook stages is committed. NoVerify skips it.
func (r *Runner) PreCommit(ctx context.Context) error {
	if r == nil || r.mode != All {
		return nil
	}
	return r.run(ctx, "pre-commit")
}

// Message runs prepare-commit-msg and then commit-msg (skipped under
// NoVerify) on the message file, .git/COMMIT_EDITMSG as for git commit, and
// returns the message the commit takes. source and sha are
// prepare-commit-msg's second and third arguments ("message" for a message
// given on the command line, "commit" and "HEAD" for an amend that keeps
// HEAD's message). A message no hook changed comes back exactly as given; one
// a hook changed is cleaned up as git commit -m cleans it (trailing
// whitespace and runs of blank lines removed), and an empty result is an
// error.
func (r *Runner) Message(ctx context.Context, msg, source, sha string) (string, error) {
	if r == nil {
		return msg, nil
	}
	written := msg
	if !strings.HasSuffix(written, "\n") {
		written += "\n"
	}
	if err := os.WriteFile(r.msgFile, []byte(written), 0o644); err != nil {
		return "", fmt.Errorf("hooks: write %s: %w", r.msgFile, err)
	}
	args := []string{r.msgFile}
	if source != "" {
		args = append(args, source)
		if sha != "" {
			args = append(args, sha)
		}
	}
	if err := r.run(ctx, "prepare-commit-msg", args...); err != nil {
		return "", err
	}
	if r.mode == All {
		if err := r.run(ctx, "commit-msg", r.msgFile); err != nil {
			return "", err
		}
	}
	body, err := os.ReadFile(r.msgFile)
	if err != nil {
		return "", fmt.Errorf("hooks: read %s: %w", r.msgFile, err)
	}
	if string(body) == written {
		return msg, nil
	}
	cleaned := CleanupWhitespace(string(body))
	if cleaned == "" {
		return "", errors.New("a commit hook left the commit message empty")
	}
	return cleaned, nil
}

// PostCommit runs the post-commit hook once the commit is in place. Its exit
// status is ignored, as git commit ignores it.
func (r *Runner) PostCommit(ctx context.Context) {
	if r == nil {
		return
	}
	_ = r.run(ctx, "post-commit")
}

func (r *Runner) run(ctx context.Context, hook string, args ...string) error {
	if useHookRun() {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", r.workdir, "hook", "run", "--ignore-missing", hook, "--"}, args...)...)
		if err := r.exec(cmd); err != nil {
			return &HookError{Hook: hook, Err: err}
		}
		return nil
	}
	path, ok, err := r.find(ctx, hook)
	if err != nil || !ok {
		return err
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = r.top
	err = r.exec(cmd)
	if errors.Is(err, syscall.ENOEXEC) {
		// A hook with no #! line: the kernel will not run it, but git's
		// run_command falls back to the shell, so do the same.
		sh := exec.CommandContext(ctx, "/bin/sh", append([]string{path}, args...)...)
		sh.Dir = r.top
		err = r.exec(sh)
	}
	if err != nil {
		return &HookError{Hook: hook, Err: err}
	}
	return nil
}

// exec runs a hook command with git commit's environment and output.
func (r *Runner) exec(cmd *exec.Cmd) error {
	// git commit's own additions to a hook's environment: the index it
	// commits, and ":" for the editor because no editor will open.
	cmd.Env = append(cmd.Environ(), "GIT_INDEX_FILE="+r.index, "GIT_EDITOR=:")
	out := r.Out
	if out == nil {
		out = os.Stderr
	}
	cmd.Stdout = out
	cmd.Stderr = out
	return cmd.Run()
}

// find resolves a hook the way git does, for git without `git hook run`:
// core.hooksPath (relative to the worktree root) or the common git dir's
// hooks folder. A hook that is not executable is ignored, as git ignores it.
func (r *Runner) find(ctx context.Context, hook string) (string, bool, error) {
	p, err := gitOut(ctx, r.top, "rev-parse", "--git-path", "hooks/"+hook)
	if err != nil {
		return "", false, fmt.Errorf("hooks: find %s: %w", hook, err)
	}
	p = absUnder(r.top, p)
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		return "", false, nil
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o111 == 0 {
		return "", false, nil
	}
	return p, true, nil
}

// CleanupWhitespace tidies a commit message as git commit's "whitespace"
// cleanup does: trailing whitespace goes from every line, runs of blank
// lines become one, and leading and trailing blank lines go. The result has
// no trailing newline.
func CleanupWhitespace(msg string) string {
	var b strings.Builder
	blank := false
	for _, line := range strings.Split(msg, "\n") {
		line = strings.TrimRight(line, " \t\r\f\v")
		if line == "" {
			blank = b.Len() > 0
			continue
		}
		if blank {
			b.WriteString("\n")
			blank = false
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(line)
	}
	return b.String()
}

// useHookRun reports whether the git on PATH has `git hook run`, which
// arrived in git 2.36. Tests swap it to drive the direct-execution path.
var useHookRun = sync.OnceValue(func() bool {
	out, err := exec.Command("git", "version").Output()
	return err == nil && hasHookRun(string(out))
})

var gitVersionRE = regexp.MustCompile(`git version (\d+)\.(\d+)`)

// hasHookRun reports whether `git version` output names git 2.36 or newer.
func hasHookRun(version string) bool {
	m := gitVersionRE.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return major > 2 || (major == 2 && minor >= 36)
}

func absUnder(dir, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(dir, p)
}

func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
