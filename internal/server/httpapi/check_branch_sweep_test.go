package httpapi

import (
	"context"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	okulid "github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// stubCIBranches answers ListCIBranches from the local GitHub's refs, as
// GitHub's matching-refs API would, and counts the listings.
type stubCIBranches struct {
	githubapp.Provider
	target string
	calls  *int
}

func (s stubCIBranches) ListCIBranches(context.Context, registry.GitHubLink) ([]githubapp.CIBranch, error) {
	*s.calls++
	out, err := newGitCmd(s.target, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/"+githubapp.CIBranchPrefix).Output()
	if err != nil {
		return nil, err
	}
	var branches []githubapp.CIBranch
	for line := range strings.Lines(string(out)) {
		ref, sha, _ := strings.Cut(strings.TrimSpace(line), " ")
		branches = append(branches, githubapp.CIBranch{Name: strings.TrimPrefix(ref, "refs/heads/"+githubapp.CIBranchPrefix), SHA: sha})
	}
	return branches, nil
}

// The check-deadlines job's sweep deletes the gitstack/ci/ branches a lost
// deletion left on GitHub: a cancelled request's, one naming no request
// once it is a day old, and an older server's review branch. An open
// request's branch and a fresh unknown one stay. A repo is listed at most
// once an hour.
func TestCheckBranchSweep(t *testing.T) {
	t.Parallel()
	g := newGitHubCITest(t)
	ctx := context.Background()
	calls := 0
	g.srv.ghAppProvider = stubCIBranches{Provider: g.srv.ghAppProvider, target: g.target, calls: &calls}
	branch := func(name string) string {
		t.Helper()
		ref := "refs/heads/" + githubapp.CIBranchPrefix + name
		mustUpdateRef(t, g.target, ref, g.c2)
		return ref
	}
	ulidAt := func(at time.Time) string { return okulid.MustNew(okulid.Timestamp(at), rand.Reader).String() }

	open := g.request(t, g.c2)
	cancelled := g.request(t, g.c2)
	if _, err := g.srv.CancelChecks(ctx, cancelled.ID); err != nil {
		t.Fatal(err)
	}
	keep := []string{branch(open.ID), branch(ulidAt(time.Now().Add(-time.Hour)))}
	drop := []string{branch(cancelled.ID), branch(ulidAt(time.Now().Add(-48 * time.Hour))), branch("R7")}

	now := time.Now()
	g.srv.sweepCheckBranches(ctx, now)
	for _, ref := range drop {
		waitMirrorRefGone(t, g.target, ref)
	}
	for _, ref := range keep {
		if got := mirrorRef(g.target, ref); got != g.c2 {
			t.Fatalf("%s = %q after the sweep; want it kept", ref, got)
		}
	}
	if calls != 1 {
		t.Fatalf("listings = %d, want 1", calls)
	}

	// Within the hour the repo is not listed again; after it, it is.
	g.srv.sweepCheckBranches(ctx, now.Add(30*time.Minute))
	if calls != 1 {
		t.Fatalf("listings within the hour = %d, want 1", calls)
	}
	g.srv.sweepCheckBranches(ctx, now.Add(checkBranchSweepEvery))
	if calls != 2 {
		t.Fatalf("listings after the hour = %d, want 2", calls)
	}
}
