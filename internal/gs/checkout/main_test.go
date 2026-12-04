package checkout

import (
	"os"
	"testing"
)

// TestMain pins a git identity via environment so commit/commit-tree succeed in
// CI, where the runner has no global git config and git cannot auto-detect one.
func TestMain(m *testing.M) {
	for k, v := range map[string]string{
		"GIT_AUTHOR_NAME":     "GitStack Test",
		"GIT_AUTHOR_EMAIL":    "test@gitstack.test",
		"GIT_COMMITTER_NAME":  "GitStack Test",
		"GIT_COMMITTER_EMAIL": "test@gitstack.test",
	} {
		_ = os.Setenv(k, v)
	}
	os.Exit(m.Run())
}
