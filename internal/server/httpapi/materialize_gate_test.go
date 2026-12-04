package httpapi

// Tests for the PR materializer's fetch admission gate installed by
// WithGitHubMaterializer. The materializer's fetchHeadAndBase pulls
// refs/pull/<n>/head (and the PR's base branch) from GitHub into the bare
// repo, so it is an inbound write path exactly like the branch syncs in
// repos_pull.go and must honor the same admission checks; these tests mirror
// TestPullDefaultBranchSkipsRepoOverSizeCap's proof shape (the fetch target
// exists remotely, so an absent local ref proves the skip).

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/storage"

	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// materializeGatePRStore serves one canned PR row and swallows the review-id
// write-back. Everything else panics via the nil embedded Store, surfacing
// any unexpected projection call.
type materializeGatePRStore struct {
	githubinbound.Store
	pr githubinbound.PullRequest
}

func (s *materializeGatePRStore) GetPullRequest(context.Context, string, string, int) (githubinbound.PullRequest, bool, error) {
	return s.pr, true, nil
}

func (s *materializeGatePRStore) SetPullRequestReviewID(context.Context, string, string, int, string) error {
	return nil
}

// materializeGateRunGit is the injected git-exec seam: it targets the bare
// repo directly (mirroring githubinbound's own test seam), so the fetch pulls
// from the fixture's local "GitHub" bare with no network or token plumbing.
func materializeGateRunGit(ctx context.Context, bare string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir", bare}, args...)...)
	cmd.Env = append(cmd.Environ(), branchSyncTestGitIdentity...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("git %v: %v\n%s", args, err, out)
	}
	return out, nil
}

// newMaterializeGateFixture extends newBranchSyncFixture with a PR: the
// GitHub-only "feature" commit is published as refs/pull/9/head on the fake
// remote, a stub projection row points at it, and the materializer is wired
// through s.WithGitHubMaterializer so the fetch gate under test is installed.
func newMaterializeGateFixture(t *testing.T) (s *Server, m func(ctx context.Context, ns, name string, number int) error, gsBare string) {
	t.Helper()
	s, _, gsBare, ghBare, featureSHA := newBranchSyncFixture(t)
	baseSHA, ok := branchSyncLocalRef(t, gsBare, "main")
	if !ok {
		t.Fatal("fixture missing refs/heads/main")
	}
	branchSyncGitCapture(t, ghBare, "update-ref", "refs/pull/9/head", featureSHA)

	st := &materializeGatePRStore{pr: githubinbound.PullRequest{
		Namespace: "acme", Name: "widgets", Number: 9,
		Title: "feature work", State: "open",
		BaseRef: "main", BaseSHA: baseSHA, HeadSHA: featureSHA,
		CreatedAt: "2026-07-01T00:00:00Z",
	}}
	remoteOf := func(context.Context, string, string) (string, error) { return ghBare, nil }
	cb := gitcallbacks.NewPullRequests(st, remoteOf)
	prs := local.NewPullRequests(s.cfg.RepoRoot, refs.SystemULID, cb)
	prs.SetRunGit(materializeGateRunGit)
	s.WithGitHubMaterializer(prs, cb)
	materialize := MaterializeFunc(s.repos, prs, nil)
	return s, func(ctx context.Context, ns, name string, number int) error {
		return materialize(ctx, ns, name, number, nil)
	}, gsBare
}

// TestMaterializePRFetchSkipsRepoOverSizeCap: a PR webhook (or the backfill
// poller) must not fetch objects into a repo already at its size cap (#197);
// the other inbound fetch paths skip, and without this gate a PR head fetch
// could pull arbitrarily large objects past the cap. Raising the cap must
// unblock the same PR on the next cycle, proving the refusal is the gate and
// not a broken fixture.
func TestMaterializePRFetchSkipsRepoOverSizeCap(t *testing.T) {
	t.Parallel()
	s, m, gsBare := newMaterializeGateFixture(t)
	s.cfg.Limits.MaxRepoBytes = 1 // the seeded bare is already far over this

	err := m(context.Background(), "acme", "widgets", 9)
	if err == nil {
		t.Fatal("materialize into an at-cap repo succeeded; the PR-head fetch must be refused")
	}
	if !strings.Contains(err.Error(), "GITSTACK_MAX_REPO_BYTES") {
		t.Errorf("err = %v; want the size-cap refusal naming the operator knob", err)
	}
	if _, exists := branchSyncLocalRef(t, gsBare, "gh-pr/9"); exists {
		t.Fatal("refs/heads/gh-pr/9 fetched into an over-cap repo; the gate must refuse the fetch")
	}

	// The condition clearing unblocks the same PR: raise the cap and retry,
	// as the next webhook or reconcile cycle would.
	s.cfg.Limits.MaxRepoBytes = 0
	if err := m(context.Background(), "acme", "widgets", 9); err != nil {
		t.Fatalf("materialize after raising the cap: %v", err)
	}
	if _, exists := branchSyncLocalRef(t, gsBare, "gh-pr/9"); !exists {
		t.Fatal("refs/heads/gh-pr/9 missing after the cap was raised")
	}
	// The fetch wrote objects, so the cached size the over-cap gate call
	// seeded must be gone: a push admission inside the TTL window has to
	// re-measure, not trust the pre-fetch reading.
	if _, cached := s.sizeCache.CachedRepoBytes(storage.RepoKey("acme", "widgets")); cached {
		t.Error("the size cache still holds the pre-fetch reading; the materializer fetch must invalidate it")
	}
}

// TestMaterializePRFetchSkipsOnLowDisk: the same gate must refuse the
// PR-head fetch while the data volume is below its free-space low-water mark
// (#198); without it, a PR webhook keeps writing fetched objects into a
// volume the rest of the server has already stopped writing to.
func TestMaterializePRFetchSkipsOnLowDisk(t *testing.T) {
	t.Parallel()
	s, m, gsBare := newMaterializeGateFixture(t)
	forceLowDisk(t, s)

	err := m(context.Background(), "acme", "widgets", 9)
	if err == nil {
		t.Fatal("materialize on a low-disk volume succeeded; the PR-head fetch must be refused")
	}
	if !strings.Contains(err.Error(), "free space") {
		t.Errorf("err = %v; want the low-disk refusal", err)
	}
	if _, exists := branchSyncLocalRef(t, gsBare, "gh-pr/9"); exists {
		t.Fatal("refs/heads/gh-pr/9 fetched while the volume was low on space; the gate must refuse the fetch")
	}
}
