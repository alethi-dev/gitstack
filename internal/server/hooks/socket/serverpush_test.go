package socket

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock/repolocktest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// acceptServerPush runs p through AcceptServerPush under the repo lock and
// publishes its events, as gitserver/local's CommitFiles does.
func (f *meterFixture) acceptServerPush(t *testing.T, p ServerPush) (ServerPushResult, error) {
	t.Helper()
	p.Bare = f.bare
	p.Repo = repotest.RepoID("acme", "proj")
	unlock := repolocktest.HoldWrite(f.bare)
	res, err := AcceptServerPush(context.Background(), f.srv.cb, p)
	unlock()
	if err == nil {
		res.Publish(context.Background())
	}
	return res, err
}

func (f *meterFixture) refTip(t *testing.T, ref string) string {
	t.Helper()
	tip, _ := readRefTip(context.Background(), f.bare, ref)
	return tip
}

// A server push that creates a branch with a one-review manifest records
// what the same receive-pack push records: the refs, patchset 1 of the
// review, and one metered sync op.
func TestAcceptServerPushRecordsLikeAPush(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	base := f.commit(t, "a.txt", "a")
	f.seedBranch(t, "main")
	f.git("checkout", "-b", "feature")
	tip := f.commit(t, "b.txt", "b")
	f.seedBranch(t, "feature")
	// The seed pushed the branch ref; take it back so the server push
	// creates it, as an API commit on a new branch does.
	f.git("--git-dir", f.bare, "update-ref", "-d", "refs/heads/feature")

	blob := f.hashManifest(t, &manifest.Manifest{
		Branch: "feature", BranchTip: tip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}},
	})
	res, err := f.acceptServerPush(t, ServerPush{
		Branch:   Update{Ref: "refs/heads/feature", New: tip},
		Manifest: &Update{Ref: "refs/gitstack/branches/feature/manifest", New: blob},
	})
	if err != nil {
		t.Fatalf("AcceptServerPush: %v", err)
	}
	if len(res.Patchsets) != 1 || res.Patchsets[0].ReviewID != "R1" || res.Patchsets[0].Num != 1 || res.Patchsets[0].Kind != store.PatchsetKindInitial {
		t.Fatalf("patchsets = %+v; want R1 patchset 1 initial", res.Patchsets)
	}
	if got := f.refTip(t, "refs/heads/feature"); got != tip {
		t.Errorf("branch at %s; want %s", got, tip)
	}
	if got := f.refTip(t, "refs/gitstack/branches/feature/manifest"); got != blob {
		t.Errorf("manifest at %s; want %s", got, blob)
	}
	rec, _, err := storetest.LoadReview(context.Background(), f.bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	// The first review's base is the merge-base with main, recorded as
	// its commits rather than a base id.
	if ps := rec.Patchsets[0]; ps.TipSHA != tip || len(ps.CommitSHAs) != 1 || ps.CommitSHAs[0] != tip {
		t.Errorf("patchset tip %s commits %v; want tip %s, commits [%s] (above main at %s)", ps.TipSHA, ps.CommitSHAs, tip, tip, base)
	}
	if got := f.used(t); got != 1 {
		t.Errorf("metered %d sync ops; want 1", got)
	}
}

// Every refusal leaves the refs alone and names its condition.
func TestAcceptServerPushRefusals(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	a := f.commit(t, "a.txt", "a")
	f.seedBranch(t, "main")
	b := f.commit(t, "b.txt", "b")

	_, err := f.acceptServerPush(t, ServerPush{Branch: Update{Ref: "refs/heads/main", Old: a, New: b}})
	var refused *PushRefusal
	if !errors.As(err, &refused) || refused.Code != "base_branch" {
		t.Fatalf("push to main: %v; want base_branch", err)
	}
	if got := f.refTip(t, "refs/heads/main"); got != a {
		t.Errorf("main moved to %s", got)
	}

	_, err = f.acceptServerPush(t, ServerPush{Branch: Update{Ref: "refs/heads/gitstack/ci/R1", New: b}})
	if !errors.As(err, &refused) || refused.Code != "invalid_push" {
		t.Fatalf("CI branch: %v; want invalid_push", err)
	}

	// A branch whose tip is no longer the push's old value.
	f.git("push", f.bare, b+":refs/heads/topic")
	_, err = f.acceptServerPush(t, ServerPush{Branch: Update{Ref: "refs/heads/topic", Old: a, New: b}})
	if !errors.Is(err, ErrRefMoved) {
		t.Fatalf("stale old: %v; want ErrRefMoved", err)
	}

	if got := f.used(t); got != 0 {
		t.Errorf("metered %d sync ops for refused pushes; want 0", got)
	}
}

// A caller that hangs up once the refs moved still gets the push recorded
// and metered, as post-receive records a push whatever the client does.
func TestAcceptServerPushIgnoresCancelAfterRefMove(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	f.commit(t, "a.txt", "a")
	f.seedBranch(t, "main")
	f.git("checkout", "-b", "feature")
	tip := f.commit(t, "b.txt", "b")
	f.seedBranch(t, "feature")
	f.git("--git-dir", f.bare, "update-ref", "-d", "refs/heads/feature")
	blob := f.hashManifest(t, &manifest.Manifest{
		Branch: "feature", BranchTip: tip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer SetAfterRefMoveHook(cancel)()
	unlock := repolocktest.HoldWrite(f.bare)
	res, err := AcceptServerPush(ctx, f.srv.cb, ServerPush{
		Bare: f.bare, Repo: repotest.RepoID("acme", "proj"),
		Branch:   Update{Ref: "refs/heads/feature", New: tip},
		Manifest: &Update{Ref: "refs/gitstack/branches/feature/manifest", New: blob},
	})
	unlock()
	if err != nil || len(res.Patchsets) != 1 {
		t.Fatalf("AcceptServerPush after a hang-up = %+v, %v", res, err)
	}
	res.Publish(ctx)
	if got := f.used(t); got != 1 {
		t.Errorf("metered %d sync ops; want 1", got)
	}
}
