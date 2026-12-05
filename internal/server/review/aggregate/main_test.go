package aggregate

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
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

// requireOneLGTM pins deps to a policy.star asking for lgtms(1), for
// tests about the LGTM gate: the default policy needs no LGTM at all.
func requireOneLGTM(deps Deps) Deps {
	f := reviewpolicy.FileFromConfig(map[string][]byte{policyscript.Path: []byte(oneLGTMScript)}, deps.repo)
	deps.landingPolicy = &f
	return withEmptyChanges(deps)
}

// oneLGTMScript is a policy.star that asks every review for one LGTM.
const oneLGTMScript = "def review(r):\n    return [lgtms(1)]\n"

// withEmptyChanges gives reviews R1 to R9 an empty change for their
// policy.star to run on, the facts a snapshot would carry.
func withEmptyChanges(deps Deps) Deps {
	deps.policyChanges = map[string]gitserver.PolicyChange{}
	for i := 1; i <= 9; i++ {
		deps.policyChanges[fmt.Sprintf("R%d", i)] = gitserver.PolicyChange{}
	}
	return deps
}

// ownersBypassOff makes the policy.star result for revs read as setting
// OWNERS_BYPASS = False, as the engine reads it from the script.
func ownersBypassOff(deps Deps, revs ...*store.Review) Deps {
	plain := deps
	plain.scripts = nil
	deps.scripts = map[string]reviewpolicy.ScriptFns{}
	for _, rev := range revs {
		fns := scriptFuncsOf(context.Background(), plain, *deps.landingPolicy, rev)
		inner := fns.Script
		fns.Script = func() (policyscript.Result, error) {
			res, err := inner()
			res.OwnersBypass = new(bool)
			return res, err
		}
		deps.scripts[rev.ReviewID] = fns
	}
	return deps
}

// TestMain gives each test's repos a storage core of its own
// (repocachetest.Route), with review data and app tables on Postgres.
func TestMain(m *testing.M) {
	os.Exit(reviewdbtest.Run(func() int { return dbtest.Run(func() int { return repocachetest.Route(m.Run) }) }))
}
