// Package initrepo initializes a local directory as a GitStack-backed repo.
package initrepo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/reposeed"
)

type Options struct {
	Workdir    string
	CloneURL   string
	Branch     string
	BaseBranch string
	Out        io.Writer
	GitRunner  GitRunner
}

type GitRunner interface {
	Run(ctx context.Context, dir string, args ...string) error
	Output(ctx context.Context, dir string, args ...string) (string, error)
}

type realGitRunner struct{}

func Run(ctx context.Context, opts Options) error {
	if opts.Workdir == "" {
		return errors.New("workdir required")
	}
	if opts.CloneURL == "" {
		return errors.New("clone URL required")
	}
	branch := opts.Branch
	if branch == "" {
		branch = "main"
	}
	baseBranch := opts.BaseBranch
	if baseBranch == "" {
		baseBranch = "main"
	}
	git := opts.GitRunner
	if git == nil {
		git = realGitRunner{}
	}
	abs, err := prepareWorkdir(ctx, git, opts.Workdir)
	if err != nil {
		return err
	}

	if err := git.Run(ctx, abs, "init", "-q", "--initial-branch="+baseBranch); err != nil {
		return err
	}
	if err := git.Run(ctx, abs, "remote", "add", "--", "origin", opts.CloneURL); err != nil {
		return err
	}
	hasBase, err := fetchBaseBranch(ctx, git, abs, baseBranch)
	if err != nil {
		return err
	}
	// A new repo has no base branch, so the first review would have
	// nothing to stack on or land into: give it an empty first commit. Its
	// tree is empty, so the directory's files stay untracked and go up for
	// review like any other change.
	if !hasBase {
		if _, err := reposeed.Push(ctx, abs, "origin", baseBranch); err != nil {
			return err
		}
	}
	if err := git.Run(ctx, abs, "checkout", "-q", "-B", branch, "refs/remotes/origin/"+baseBranch); err != nil {
		return err
	}

	if opts.Out != nil {
		next := "gs add <files> && gs commit -m \"...\" && gs push"
		if branch == baseBranch {
			next = "gs switch -c <branch> && gs add <files> && gs commit -m \"...\" && gs push"
		}
		_, _ = fmt.Fprintf(opts.Out, "initialized %s\norigin: %s\nbranch: %s\nnext: %s\n", abs, opts.CloneURL, branch, next)
	}
	return nil
}

// ValidateBranch checks that branch is a valid git branch name. Callers use
// it to fail fast before side effects such as server-side repo creation;
// workdir must exist but need not be a git repository.
func ValidateBranch(ctx context.Context, workdir, branch string) error {
	if err := (realGitRunner{}).Run(ctx, workdir, "check-ref-format", "--branch", branch); err != nil {
		return fmt.Errorf("invalid branch %q: %w", branch, err)
	}
	return nil
}

func fetchBaseBranch(ctx context.Context, git GitRunner, workdir, baseBranch string) (bool, error) {
	remoteRef := "refs/heads/" + baseBranch + ":refs/remotes/origin/" + baseBranch
	if err := git.Run(ctx, workdir, "fetch", "-q", "origin", remoteRef); err != nil {
		if isMissingRemoteRef(err, baseBranch) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func isMissingRemoteRef(err error, branch string) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	branch = strings.ToLower(branch)
	return strings.Contains(msg, "couldn't find remote ref refs/heads/"+branch) ||
		strings.Contains(msg, "couldn't find remote ref "+branch)
}

func PrepareWorkdir(ctx context.Context, workdir string) (string, error) {
	return prepareWorkdir(ctx, realGitRunner{}, workdir)
}

func prepareWorkdir(ctx context.Context, git GitRunner, workdir string) (string, error) {
	if workdir == "" {
		return "", errors.New("workdir required")
	}
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir %s: %w", workdir, err)
	}
	abs, err := filepath.Abs(workdir)
	if err != nil {
		return "", err
	}
	if insideGit(ctx, git, abs) {
		return "", fmt.Errorf("%s is already inside a git repository", abs)
	}
	return abs, nil
}

func insideGit(ctx context.Context, git GitRunner, dir string) bool {
	out, err := git.Output(ctx, dir, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(out) == "true"
}

func (realGitRunner) Run(ctx context.Context, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

func (realGitRunner) Output(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	return string(out), err
}
