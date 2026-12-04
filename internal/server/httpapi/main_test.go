package httpapi

import (
	"os"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// TestMain pins a git identity via environment so commit/commit-tree succeed in
// CI, where the runner has no global git config and git cannot auto-detect one,
// removes the fixture templates after the run, and wires review data to a
// Postgres database of the package's own, as the server
// wires it (reviewdbtest).
func TestMain(m *testing.M) {
	for k, v := range map[string]string{
		"GIT_AUTHOR_NAME":     "GitStack Test",
		"GIT_AUTHOR_EMAIL":    "test@gitstack.test",
		"GIT_COMMITTER_NAME":  "GitStack Test",
		"GIT_COMMITTER_EMAIL": "test@gitstack.test",
	} {
		_ = os.Setenv(k, v)
	}
	os.Exit(reviewdbtest.Run(func() int {
		return dbtest.Run(func() int { return repocachetest.Route(func() int { return gittest.Run(m) }) })
	}))
}
