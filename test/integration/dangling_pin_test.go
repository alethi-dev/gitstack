//go:build integration

package integration_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestPhantomPatchsetIsRepairedOnTheNextPush is the healing half of issue
// #263 (#266, the fourth step of #267). A repository is seeded with the
// review data the incident left on alethi-dev/gitstack: a phantom patchset
// row on the review naming an object the server never received. Now the
// next push succeeds first time and numbers its patchset after the last
// real one, not after the phantom.
//
// The incident's other leftover, a patchset pin at that missing object,
// cannot exist under the storage core: a ref reaches the truth only after
// the objects it names are in the store (the commit step), and every cache
// is synced to the truth, so the pin's half of the test (planting a loose
// pin file in the repo's folder, and seeing the push remove it) went with
// the volume.
func TestPhantomPatchsetIsRepairedOnTheNextPush(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)
	bare := suiteBare(t, repo)
	m := loadManifest(t, clone)
	r3 := m.Reviews[2].ReviewID
	realBefore := len(reviewPatchsets(t, repo, r3))

	// The next push: an amend of the top review from the same clone. Its
	// commit exists only in the clone, which is exactly the object the killed
	// push's records pointed at.
	writeFile(t, clone, "r3.txt", "r3 revised\n")
	mustGS(t, clone, "add", "r3.txt")
	mustGS(t, clone, "amend", "--no-edit")
	tip := revParse(t, clone, "HEAD")

	// The incident's leftover: a phantom row numbered past the real ones
	// naming that unreceived tip.
	phantom := realBefore + 7
	ctx := context.Background()
	if err := storetest.AppendPatchset(ctx, bare, r3, store.Patchset{
		Num: phantom, Kind: store.PatchsetKindForcePush, TipSHA: tip, CommitSHAs: []string{tip},
		BranchPushID: "P999", CreatedAt: "2026-09-23T01:08:50Z", PushedByULID: refs.SystemULID,
	}); err != nil {
		t.Fatal(err)
	}

	// The client sees the incident's symptom first: the server's view of the
	// review already names the tip the client is about to push, so gs push
	// reports the manifest as diverged and gs sync finds nothing to change.
	// Then the push itself must go through, first time.
	if out, err := runGS(clone, "push"); err == nil {
		t.Logf("first push went through without a sync:\n%s", out)
	} else if !strings.Contains(out, "diverged") {
		t.Fatalf("first push failed for an unexpected reason: %v\n%s", err, out)
	} else if out, err := runGS(clone, "sync"); err != nil {
		t.Fatalf("gs sync after the diverged report: %v\n%s", err, out)
	}
	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("push into a repo with a dangling pin was refused: %v\n%s", err, out)
	}

	if got := bareRef(t, bare, "refs/heads/feat"); got != tip {
		t.Errorf("feat = %s after push; want %s", got, tip)
	}
	ps := reviewPatchsets(t, repo, r3)
	if len(ps) != realBefore+1 {
		t.Fatalf("%s patchsets = %+v; want the %d real ones plus the new one and no phantom", r3, ps, realBefore)
	}
	last := ps[len(ps)-1]
	if last.Num != realBefore+1 || last.TipSHA != tip {
		t.Errorf("new patchset = %+v; want num %d at %s (numbering continues from the last real patchset)", last, realBefore+1, tip)
	}
	if strings.Contains(out, "patchset "+strconv.Itoa(phantom+1)) {
		t.Errorf("push numbered its patchset after the phantom:\n%s", out)
	}
	// Any other client can push again too.
	fresh := cloneExistingRepo(t, repo)
	mustGitIn(t, fresh, "checkout", "-q", "-b", "probe")
	commitNewFile(t, fresh, "probe.txt", "probe\n", "probe")
	if out, err := runGS(fresh, "push"); err != nil {
		t.Errorf("probe push from a fresh clone refused: %v\n%s", err, out)
	}
}
