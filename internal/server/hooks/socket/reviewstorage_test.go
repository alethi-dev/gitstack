package socket

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestPreReceiveRefusesAManifestPushWithoutReviewStorage: when the review
// data handle cannot be opened (a Postgres that has not answered), a
// manifest push is refused in
// pre-receive with the retry message, leaving no pending record, so no
// accepted push loses its record in post-receive. A plain branch push
// needs no review data and still passes; once the handle opens again the
// manifest push does too.
func TestPreReceiveRefusesAManifestPushWithoutReviewStorage(t *testing.T) {
	f := newPushFixture(t)
	release := store.UseChooser(func(context.Context, store.Repo) (store.Backend, error) {
		return nil, store.ErrUnavailable
	})
	defer release()

	res := preReceive(t, f.srv, f.tr.bare, f.push1)
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "review storage is unavailable, try again") {
		t.Fatalf("manifest push with review storage down: exit %d, stderr %q; want the review storage refusal", res.ExitCode, res.Stderr)
	}
	branchOnly := []Update{f.push1[0]}
	branchOnly[0].Ref = "refs/heads/other"
	if res := preReceive(t, f.srv, f.tr.bare, branchOnly); res.ExitCode != 0 {
		t.Errorf("plain branch push with review storage down: exit %d, stderr %q", res.ExitCode, res.Stderr)
	}

	release()
	if res := preReceive(t, f.srv, f.tr.bare, f.push1); res.ExitCode != 0 {
		t.Fatalf("manifest push once review storage is back: exit %d, stderr %q", res.ExitCode, res.Stderr)
	}
}

// Pre-receive opens the handle with the repo's ID when the transport named
// the repo: the ID keys the repo's review rows.
func TestPreReceiveOpensReviewStorageWithTheRepoID(t *testing.T) {
	f := newPushFixture(t)
	const id = "01HV0000000000000000000REP"
	storetest.UseRepoID(t, f.tr.bare, id)
	storetest.HandOut(t, f.tr.bare, "R1")
	var asked []store.Repo
	inner := reviewdbtest.Chooser(t)
	release := store.UseChooser(func(ctx context.Context, repo store.Repo) (store.Backend, error) {
		asked = append(asked, repo)
		return inner(ctx, repo)
	})
	defer release()
	res := hookCall(t, f.srv, "pre-receive", Request{RepoPath: f.tr.bare, Updates: f.push1,
		GitEnv: map[string]string{RepoIDEnv: id, RepoNameEnv: "alice/site"}})
	if res.ExitCode != 0 {
		t.Fatalf("pre-receive: exit %d, stderr %q", res.ExitCode, res.Stderr)
	}
	if len(asked) == 0 || asked[0].ID != id || asked[0].Bare != f.tr.bare {
		t.Fatalf("chooser asked %+v, want the repo's ID and bare path", asked)
	}
}

// pushFixture is a repo with a feature branch and one manifest push for
// it, R1 at the branch's first commit.
type pushFixture struct {
	tr    *testRepo
	srv   *server
	blob1 string
	push1 []Update
}

func newPushFixture(t *testing.T) *pushFixture {
	t.Helper()
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	srv := newServer(&config.Config{RepoRoot: t.TempDir()}, nil)
	blob1 := tr.hashManifestBlob(&manifest.Manifest{
		Branch: "feature", BranchTip: a,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
	})
	return &pushFixture{tr: tr, srv: srv, blob1: blob1, push1: []Update{
		{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
		{Old: zeroSHA, New: blob1, Ref: "refs/gitstack/branches/feature/manifest"},
	}}
}
