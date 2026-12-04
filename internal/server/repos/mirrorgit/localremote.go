package mirrorgit

import (
	"context"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// The local GitHub stand-in (githubapp's local provider, for development)
// keeps its "GitHub" repos as bare repos on this machine: the remote side of
// a mirror, never a forge repo.

// InitLocalRemote makes the stand-in's bare repo at path, HEAD naming
// defaultBranch.
func InitLocalRemote(ctx context.Context, path, defaultBranch string) error {
	out, err := gitcmd.Command(ctx, gitcmd.Options{}, "init", "--bare", path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("git init --bare: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return gitcmd.Command(ctx, gitcmd.Options{GitDir: path}, "symbolic-ref", "HEAD", "refs/heads/"+defaultBranch).Run()
}

// LocalRemoteDefaultBranch is the stand-in repo's default branch: the
// branch HEAD names, else main when it exists, else its first branch, else
// main.
func LocalRemoteDefaultBranch(ctx context.Context, bare string) string {
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "symbolic-ref", "--quiet", "--short", "HEAD").Output()
	if err == nil {
		branch := strings.TrimSpace(string(out))
		if branch != "" {
			return branch
		}
	}
	out, err = gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "for-each-ref", "--format=%(refname:short)", "refs/heads").Output()
	if err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if line == "main" {
				return "main"
			}
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if line != "" {
				return line
			}
		}
	}
	return "main"
}
