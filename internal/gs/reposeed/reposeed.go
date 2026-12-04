// Package reposeed gives a repo with an empty default branch its first
// commit: one commit with an empty tree, pushed as the repo's first push.
// Reviews stack on the default branch, so until it has a commit the first
// review has nothing to sit on or land into. The server accepts a direct
// push to the default branch only while that branch does not exist and the
// repo holds no review state, so seeding goes through the ordinary push
// path (and the GitHub mirror) like any other first push.
//
// `gs init` seeds every repo it creates; `gs repo seed` seeds one made
// empty, and moves a branch already committed on top of the new commit.
package reposeed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/commithooks"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
)

// Message is the seed commit's message, the same as the server's
// `gs repo create --seed` commit.
const Message = "initial commit"

// fallbackIdent authors the seed commit when git has no identity
// configured, matching the server's seed commit.
var fallbackIdent = []string{"-c", "user.name=gitstack", "-c", "user.email=noreply@gitstack.local"}

// ErrAlreadySeeded is the refusal for a default branch that has commits
// (beyond a seed that needs nothing more done here).
var ErrAlreadySeeded = errors.New("already has commits")

// Push seeds base on remote, a remote of the repository at dir, and
// returns the seed commit. It also sets the remote-tracking ref for base.
func Push(ctx context.Context, dir, remote, base string) (string, error) {
	tree, err := gitOutIn(ctx, dir, "mktree")
	if err != nil {
		return "", fmt.Errorf("seed %s: %w", base, err)
	}
	var global []string
	if _, err := gitOutIn(ctx, dir, "var", "GIT_COMMITTER_IDENT"); err != nil {
		global = fallbackIdent
	}
	args := append(global, "commit-tree", "-m", Message, tree)
	sha, err := gitOutIn(ctx, dir, args...)
	if err != nil {
		return "", fmt.Errorf("seed %s: %w", base, err)
	}
	ref := "refs/heads/" + base
	if _, err := gitOutIn(ctx, dir, "push", "-q", remote, sha+":"+ref); err != nil {
		return "", fmt.Errorf("seed %s: %w", base, err)
	}
	if _, err := gitOutIn(ctx, dir, "update-ref", "refs/remotes/"+remote+"/"+base, sha); err != nil {
		return "", fmt.Errorf("seed %s: %w", base, err)
	}
	return sha, nil
}

// Options configures Run.
type Options struct {
	// Base is the repo's default branch.
	Base string
	// Workdir is a clone of the repo, with Remote (default origin) naming
	// it. Empty seeds the repo at URL without a clone.
	Workdir string
	Remote  string
	URL     string
	Out     io.Writer
}

// Run implements `gs repo seed`. It refuses a default branch that already
// has commits. In a clone it also starts the current branch from the seed:
// a branch with no commits is set to it, and a branch whose commits share
// no history with it is rebased onto it (it has an empty tree, so the
// rebase cannot conflict). Run again on a seeded repo, it does only that.
func Run(ctx context.Context, opts Options) error {
	if opts.Base == "" {
		return errors.New("default branch required")
	}
	if opts.Workdir == "" {
		return seedRemote(ctx, opts)
	}
	if opts.Remote == "" {
		opts.Remote = "origin"
	}
	wd, remote, base := opts.Workdir, opts.Remote, opts.Base
	exists, err := remoteHas(ctx, wd, remote, base)
	if err != nil {
		return err
	}
	seeded := false
	var tip string
	if exists {
		if _, err := gitOutIn(ctx, wd, "fetch", "-q", remote, "+refs/heads/"+base+":refs/remotes/"+remote+"/"+base); err != nil {
			return err
		}
		tip, err = gitOutIn(ctx, wd, "rev-parse", "refs/remotes/"+remote+"/"+base)
		if err != nil {
			return err
		}
		if !emptyTree(ctx, wd, tip) {
			return fmt.Errorf("%s %w; nothing to seed", base, ErrAlreadySeeded)
		}
	} else {
		if tip, err = Push(ctx, wd, remote, base); err != nil {
			return err
		}
		seeded = true
		printf(opts.Out, "seeded %s with an empty first commit %s\n", base, short(tip))
	}
	moved, err := restack(ctx, wd, base, tip, opts.Out)
	if err != nil {
		return err
	}
	if !seeded && !moved {
		return fmt.Errorf("%s %w; nothing to seed", base, ErrAlreadySeeded)
	}
	branch, _ := gitOutIn(ctx, wd, "symbolic-ref", "--quiet", "--short", "HEAD")
	if branch == "" || branch == base {
		printf(opts.Out, "next: gs switch -c <branch> && gs add <files> && gs commit -m \"...\" --review -t \"...\"\n")
	} else {
		printf(opts.Out, "next: gs review create -t \"...\"\n")
	}
	return nil
}

// seedRemote seeds the repo at opts.URL from a scratch bare repository.
func seedRemote(ctx context.Context, opts Options) error {
	if opts.URL == "" {
		return errors.New("repo URL required")
	}
	scratch, err := os.MkdirTemp("", "gs-seed-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	if _, err := gitOutIn(ctx, "", "init", "-q", "--bare", scratch); err != nil {
		return err
	}
	if _, err := gitOutIn(ctx, scratch, "remote", "add", "origin", opts.URL); err != nil {
		return err
	}
	exists, err := remoteHas(ctx, scratch, "origin", opts.Base)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("%s %w; nothing to seed", opts.Base, ErrAlreadySeeded)
	}
	tip, err := Push(ctx, scratch, "origin", opts.Base)
	if err != nil {
		return err
	}
	printf(opts.Out, "seeded %s with an empty first commit %s\n", opts.Base, short(tip))
	return nil
}

// restack starts the checked-out branch from the seed commit tip when it
// does not build on it yet, and reports whether it changed anything.
func restack(ctx context.Context, wd, base, tip string, out io.Writer) (bool, error) {
	branch, err := gitOutIn(ctx, wd, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return false, nil // detached: nothing to move
	}
	head, err := gitOutIn(ctx, wd, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil || head == "" {
		// No commits yet: the branch starts at the seed. Staged and
		// untracked files stay as they are, now relative to an empty tree.
		if _, err := gitOutIn(ctx, wd, "update-ref", "refs/heads/"+branch, tip, ""); err != nil {
			return false, err
		}
		if branch != base {
			printf(out, "started %s at %s\n", branch, base)
		}
		return true, nil
	}
	if _, err := gitOutIn(ctx, wd, "merge-base", head, tip); err == nil {
		return false, nil
	}
	dirty, err := gitOutIn(ctx, wd, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return false, err
	}
	if dirty != "" {
		return false, repostate.RecoveryErr(
			fmt.Sprintf("%s has its first commit, but %s has uncommitted changes, so its commits were not moved onto it", base, branch),
			"commit or stash your changes, then gs repo seed",
		)
	}
	count, _ := gitOutIn(ctx, wd, "rev-list", "--count", head)
	// Hooks off: moving the user's commits onto the seed replays commits
	// they already made.
	off := commithooks.OffArgs()
	if _, err := gitOutIn(ctx, wd, slices.Concat(off, []string{"rebase", "-q", "--onto", tip, "--root"})...); err != nil {
		_, _ = gitOutIn(ctx, wd, slices.Concat(off, []string{"rebase", "--abort"})...)
		return false, fmt.Errorf("move %s onto %s: %w", branch, base, err)
	}
	n, _ := strconv.Atoi(count)
	printf(out, "moved %d commit(s) on %s onto %s\n", n, branch, base)
	return true, nil
}

// remoteHas reports whether remote has refs/heads/<base>.
func remoteHas(ctx context.Context, dir, remote, base string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "ls-remote", "--exit-code", remote, "refs/heads/"+base)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 2:
		return false, nil
	default:
		return false, fmt.Errorf("git ls-remote %s: %w: %s", remote, err, strings.TrimSpace(stderr.String()))
	}
}

// emptyTree reports whether commit's tree is empty.
func emptyTree(ctx context.Context, dir, commit string) bool {
	out, err := gitOutIn(ctx, dir, "ls-tree", commit)
	return err == nil && out == ""
}

func gitOutIn(ctx context.Context, dir string, args ...string) (string, error) {
	full := args
	if dir != "" {
		full = append([]string{"-C", dir}, args...)
	}
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.Stdin = strings.NewReader("")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(stdout.String()), nil
}

func printf(w io.Writer, format string, args ...any) {
	if w != nil {
		_, _ = fmt.Fprintf(w, format, args...)
	}
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
