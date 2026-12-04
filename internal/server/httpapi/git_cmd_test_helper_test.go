package httpapi

import "os/exec"

// newGitCmd constructs `git --git-dir <bare> <args...>` for test helpers
// that need to manipulate a bare repo directly.
func newGitCmd(bare string, args ...string) *exec.Cmd {
	return exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
}
