package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Repo is the local clone the deploy reads history from.
type Repo struct {
	Dir    string
	Remote string
	Branch string
}

// trackingRef is where Fetch puts the remote branch.
func (g Repo) trackingRef() string {
	return "refs/remotes/" + g.Remote + "/" + g.Branch
}

func (g Repo) git(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = g.Dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// Fetch brings the branch up to date from the remote, with full history:
// the ancestry checks need every commit between production and the target.
func (g Repo) Fetch(ctx context.Context) error {
	args := []string{"fetch", "--quiet", "--no-tags"}
	shallow, err := g.git(ctx, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if shallow == "true" {
		args = append(args, "--unshallow")
	}
	args = append(args, g.Remote, "+refs/heads/"+g.Branch+":"+g.trackingRef())
	_, err = g.git(ctx, args...)
	return err
}

// Resolve is the full SHA of a commit-ish, or an error naming it.
func (g Repo) Resolve(ctx context.Context, rev string) (string, error) {
	sha, err := g.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	if err != nil || sha == "" {
		return "", fmt.Errorf("%q is not a commit in this repository", rev)
	}
	return sha, nil
}

// Has reports whether the clone has commit sha.
func (g Repo) Has(ctx context.Context, sha string) bool {
	_, err := g.git(ctx, "cat-file", "-e", "--end-of-options", sha+"^{commit}")
	return err == nil
}

// IsAncestor reports whether a is b or one of b's ancestors.
func (g Repo) IsAncestor(ctx context.Context, a, b string) (bool, error) {
	_, err := g.git(ctx, "merge-base", "--is-ancestor", "--end-of-options", a, b)
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// maxTipMoves bounds how many times Gather follows main to a newer tip.
const maxTipMoves = 5

// Gather collects the Facts for deploying target ("" means the branch tip):
// production's commit from Railway first, then a fresh fetch, so the tip it
// compares against is as new as it can be, then the target's CI result.
//
// With target "" it follows the branch: if the tip's CI did not pass and
// the branch has moved on since, it gathers again for the new tip. A land
// cancels the CI run of the tip before it, so without this a deploy asked
// for right after one land and before the next would refuse a commit
// nobody asked for by name, when the tip that includes it is on its way.
func Gather(ctx context.Context, g Repo, prodCommit func(context.Context) (string, error), ciPassed func(context.Context, string) (bool, error), target string, rollback bool) (Facts, error) {
	var passed []string
	for moves := 0; ; moves++ {
		f, err := gather(ctx, g, prodCommit, ciPassed, target, rollback)
		f.Passed = passed
		if err != nil || target != "" || f.CIPassed || moves == maxTipMoves {
			return f, err
		}
		if err := g.Fetch(ctx); err != nil {
			return f, err
		}
		tip, err := g.Resolve(ctx, g.trackingRef())
		if err != nil {
			return f, err
		}
		if tip == f.Target {
			return f, nil
		}
		passed = append(passed, f.Target)
	}
}

// gather is Gather for one target.
func gather(ctx context.Context, g Repo, prodCommit func(context.Context) (string, error), ciPassed func(context.Context, string) (bool, error), target string, rollback bool) (Facts, error) {
	f := Facts{Rollback: rollback}
	prod, err := prodCommit(ctx)
	if err != nil {
		return f, fmt.Errorf("reading production's commit from Railway: %w", err)
	}
	f.Prod = prod
	if err := g.Fetch(ctx); err != nil {
		return f, err
	}
	if f.MainTip, err = g.Resolve(ctx, g.trackingRef()); err != nil {
		return f, err
	}
	if target == "" {
		target = f.MainTip
	}
	if f.Target, err = g.Resolve(ctx, target); err != nil {
		return f, err
	}
	if f.TargetInMain, err = g.IsAncestor(ctx, f.Target, f.MainTip); err != nil {
		return f, err
	}
	if f.Prod != "" && g.Has(ctx, f.Prod) {
		f.ProdInRepo = true
		if f.ProdBehind, err = g.IsAncestor(ctx, f.Prod, f.Target); err != nil {
			return f, err
		}
	}
	if f.TargetInMain {
		if f.CIPassed, err = ciPassed(ctx, f.Target); err != nil {
			return f, fmt.Errorf("looking up %s's ci runs on GitHub: %w", short(f.Target), err)
		}
	}
	return f, nil
}
