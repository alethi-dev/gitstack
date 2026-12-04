package fixtures

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock/repolocktest"
)

// A test's repos live on a storage core of the test's own
// (repocachetest.Root): the fixture writes the repo's folder, the core
// copies it into its truth before the git side's next call, and the git
// side runs its git in the repo's cache. Settle and CountGit find the
// repo a fixture placed and hand it to repolocktest's.

// coreRepo is the repo the backend in use knows the fixture at bare by:
// the placed folder for a repo LocalAt placed, else bare with the repo id
// the caller names.
func coreRepo(t testing.TB, id, bare string) repolock.Repo {
	t.Helper()
	if p, ok := placements.Load(bare); ok {
		pl := p.(placed)
		return repolock.Repo{ID: pl.repo.ID, Bare: pl.at}
	}
	return repolock.Repo{ID: id, Bare: bare}
}

// Settle is repolocktest.Settle for the repo id at bare.
func Settle(t testing.TB, id, bare string) {
	t.Helper()
	repolocktest.Settle(t, coreRepo(t, id, bare))
}

// CountGit is repolocktest.CountGit for the repo id at bare: it counts
// the git run in its cache on a test's core, else in bare itself.
func CountGit(t *testing.T, id, bare string) func() []string {
	t.Helper()
	return repolocktest.CountGit(t, coreRepo(t, id, bare))
}
