package local

import (
	"context"
	"strconv"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// An older patchset of a lane review, held only by its pin once the lane
// moved on, is the contributor's too: the owner's reported size leaves it
// out. An owner review's pins stay the owner's.
func TestOwnerBytesLeaveOutOldLanePatchsets(t *testing.T) {
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "pins"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", "pins")
	repo := repotest.RepoID("acme", "pins")
	lane := refs.LaneStack(laneULID, "fix")
	big := ""
	for i := 0; i < 3000; i++ {
		big += strconv.Itoa(i*7919) + "\n"
	}
	ids := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "one", Files: map[string]string{"a.txt": "a\n"}},
		gittest.Commit{Parent: ":1", Message: "old lane patchset", Files: map[string]string{"big.txt": big}},
		gittest.Commit{Ref: lane.TipRef(), Parent: ":1", Message: "new lane patchset", Files: map[string]string{"small.txt": "s\n"}},
		gittest.Commit{Parent: ":1", Message: "old owner patchset", Files: map[string]string{"big2.txt": big + "x\n"}},
	)
	ctx := context.Background()
	for _, r := range []struct{ id, branch, tip string }{{"R1", lane.Key(), ids[1]}, {"R2", "feat", ids[3]}} {
		if _, err := storetest.SaveReview(ctx, bare, &store.Review{
			ReviewID: r.id, Repo: "acme/pins", BranchName: r.branch, BaseBranch: "main", PositionInStack: 1,
			Status: store.StatusOpen, CreatedAt: "2026-10-31T10:00:00Z", DefaultMergeKind: "squash",
			Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: r.tip}},
		}, ""); err != nil {
			t.Fatal(err)
		}
		pin, _ := refs.PatchsetRef(r.id, 1)
		bareGit(t, bare, "update-ref", pin, r.tip)
	}
	withPins := laneBytesOf(ctx, repo, bare)
	bareGit(t, bare, "update-ref", "-d", "refs/gitstack/reviews/R1/patchsets/1")
	tipOnly := laneBytesOf(ctx, repo, bare)
	if withPins <= tipOnly || tipOnly <= 0 {
		t.Fatalf("laneBytes with the old lane pin = %d, tip only = %d; want the pin's objects counted for the lane", withPins, tipOnly)
	}
	// The owner review's pinned objects never count as the lane's.
	bareGit(t, bare, "update-ref", "-d", "refs/gitstack/reviews/R2/patchsets/1")
	if got := laneBytesOf(ctx, repo, bare); got != tipOnly {
		t.Errorf("laneBytes after dropping an owner pin = %d; want %d", got, tipOnly)
	}
}
