package repolocktest

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

// On a storage core the git side runs a repo's git in the repo's cache,
// not in the folder a fixture built (on a test's core,
// repocachetest.Root, that folder is a workbench the router copies in).
// A test that counts what a request costs settles the repo first, so the
// count holds the request's own work and not the copy of the fixture,
// and counts the git run where the git side runs it.

// Settle copies repo into the backend's truth and fills its cache, as a
// read of it would (repolock.OpenRead).
func Settle(t testing.TB, repo repolock.Repo) {
	t.Helper()
	v, err := repolock.OpenRead(context.Background(), repo)
	if err != nil {
		t.Fatalf("settle %s: %v", repo.Bare, err)
	}
	v.Close()
}

// CountGit is gittest.CountGit for the git the git side runs in repo: in
// its cache, which it settles first (Settle).
func CountGit(t *testing.T, repo repolock.Repo) func() []string {
	t.Helper()
	Settle(t, repo)
	dir, err := repolock.Dir(repo)
	if err != nil {
		t.Fatalf("the cache of %s: %v", repo.Bare, err)
	}
	return gittest.CountGit(t, dir)
}
