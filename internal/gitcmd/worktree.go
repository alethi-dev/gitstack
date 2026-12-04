package gitcmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// WorktreeRoot resolves cwd to the top level of the worktree that contains it.
// Unlike --git-common-dir, --show-toplevel returns the linked worktree's own
// root, which is where GitStack's per-worktree state belongs.
func WorktreeRoot(cwd string) (string, error) {
	out, err := exec.Command("git", "-C", cwd, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("resolve git worktree root from %s: %w", cwd, err)
	}
	root := strings.TrimSuffix(string(out), "\n")
	if root == "" {
		return "", fmt.Errorf("resolve git worktree root from %s: empty result", cwd)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve git worktree root from %s: %w", cwd, err)
	}
	return root, nil
}

// StateRoot returns the current worktree root when cwd is inside a non-bare
// repository. Plain directories and valid bare repositories use their own
// absolute path. Errors resolving repository-shaped directories are preserved
// so callers never silently write state into a nested directory.
func StateRoot(cwd string) (string, error) {
	root, rootErr := WorktreeRoot(cwd)
	if rootErr == nil {
		return root, nil
	}

	abs, err := filepath.Abs(cwd)
	if err != nil {
		return "", rootErr
	}
	if _, ok := os.LookupEnv("GIT_DIR"); ok {
		return "", rootErr
	}
	if _, ok := os.LookupEnv("GIT_WORK_TREE"); ok {
		return "", rootErr
	}

	out, bareErr := exec.Command("git", "-C", cwd, "rev-parse", "--is-bare-repository").Output()
	if bareErr == nil && strings.TrimSuffix(string(out), "\n") == "true" {
		return abs, nil
	}

	plain, err := isPlainDirectory(abs)
	if err != nil || !plain {
		return "", rootErr
	}
	return abs, nil
}

func isPlainDirectory(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, nil
	}
	bare, err := bareShaped(path)
	if err != nil {
		return false, err
	}
	if bare {
		return false, nil
	}
	for dir := path; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return false, nil
		} else if !os.IsNotExist(err) {
			return false, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return true, nil
		}
	}
}

func bareShaped(path string) (bool, error) {
	if _, err := os.Lstat(filepath.Join(path, "HEAD")); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	info, err := os.Lstat(filepath.Join(path, "objects"))
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return info.IsDir(), nil
}
