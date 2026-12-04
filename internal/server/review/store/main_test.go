package store_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestMain serves the package's review data from a Postgres of its own
// (reviewdbtest), as the server serves every repo's.
// It also pins a git identity via environment so commit-tree succeeds in
// CI, where the runner has no global git config.
func TestMain(m *testing.M) {
	for k, v := range map[string]string{
		"GIT_AUTHOR_NAME":     "GitStack Test",
		"GIT_AUTHOR_EMAIL":    "test@gitstack.test",
		"GIT_COMMITTER_NAME":  "GitStack Test",
		"GIT_COMMITTER_EMAIL": "test@gitstack.test",
	} {
		_ = os.Setenv(k, v)
	}
	reviewdbtest.Main(m)
}

// newBare makes an empty bare repo named for a repo id, as the server
// places repos, so its handles are keyed as the server's are.
func newBare(t testing.TB) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), repotest.ID("acme", "store")+".git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return bare
}

// openBare is a handle on the repo at bare (storetest.Open). It is left
// open: a test handle holds nothing.
func openBare(bare string) *store.Handle {
	h, err := storetest.Open(context.Background(), bare)
	if err != nil {
		panic(err)
	}
	return h
}
