package aggregate

import (
	"os"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// emptyRoot is a repo root of t's own holding an empty tester/demo bare
// repository, on t's storage core (repocachetest.Root). Capability tests
// that stub the repo record point Deps.RepoRoot at it, so the landing
// policy reads as absent (the default rules) rather than unreadable, which
// the review page shows as policy_unavailable.
func emptyRoot(t testing.TB) string {
	t.Helper()
	dir := repocachetest.Root(t)
	if err := repotest.Create(dir, "tester", "demo"); err != nil {
		t.Fatal(err)
	}
	return dir
}

// requireOneLGTM pins deps to a landing policy of min_lgtms = 1, for tests
// about the LGTM gate: the default policy needs no LGTM at all.
func requireOneLGTM(deps Deps) Deps {
	f := reviewpolicy.DefaultFile()
	f.Approvals.MinLGTMs = 1
	f.HasApprovals = true
	deps.landingPolicy = &f
	return deps
}

// TestMain gives each test's repos a storage core of its own
// (repocachetest.Route), with review data and app tables on Postgres.
func TestMain(m *testing.M) {
	os.Exit(reviewdbtest.Run(func() int { return dbtest.Run(func() int { return repocachetest.Route(m.Run) }) }))
}
