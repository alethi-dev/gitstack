package local

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// serverMovedTop leaves s's stack as a server rebase of its top review
// that stopped before its manifest write leaves it: R3's record has a
// server-rebase patchset at a new commit and the branch is there, while
// the manifest (and the recorded manifest) still name the old tip. It
// returns the new tip.
func serverMovedTop(t *testing.T, s *unitStack) string {
	t.Helper()
	ctx := context.Background()
	tip := gittest.WriteCommits(t, s.bare, gittest.Commit{Parent: s.c2, Message: "three, rebased", Files: map[string]string{"d.txt": "d\n"}})[0]
	if err := storetest.Mutate(ctx, s.bare, "R3", func(r *store.Review) error {
		r.Patchsets = append(r.Patchsets, store.Patchset{Num: 2, Kind: store.PatchsetKindRebase, TipSHA: tip,
			TipTreeSHA: gittest.Git(t, s.bare, "rev-parse", tip+"^{tree}"), BaseSHA: s.c2, CommitSHAs: []string{tip}, OldTipSHA: s.c3,
			Predecessor: "R3/1", BranchPushID: "server-rebase-R3", CreatedAt: "2026-10-21T00:00:00Z", PushedByULID: catchUpPusher})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := refs.ForceUpdateRef(ctx, s.bare, "refs/heads/feat", tip); err != nil {
		t.Fatal(err)
	}
	sendToCore(t, s.bare, "refs/heads/feat")
	return tip
}

// A land over records the server moved past the manifest says so, and
// how to get out, instead of "push again" (records_behind), which does
// nothing for this case.
func TestLandOverRecordsAheadOfTheManifestSaysSo(t *testing.T) {
	s := newUnitStack(t)
	serverMovedTop(t, s)
	_, err := s.stacks().Land(context.Background(), gitserver.LandRequest{Repo: s.repo, Branch: "feat", TargetReviewID: "R3",
		LanderULID: catchUpPusher, DefaultBranch: "main"})
	var serr *gitserver.StackError
	if !errors.As(err, &serr) || serr.Code != "records_ahead" ||
		!strings.Contains(serr.Message, "ahead of the branch's manifest") || !strings.Contains(serr.Message, "gs review rebase --stack --onto main") {
		t.Fatalf("land = %v; want records_ahead with the way out", err)
	}
}

// The catch-up job brings the manifest level with records the server moved
// past it when the stack they make is whole, and the land then goes
// through. A rebase stopped between reviews (a lower review moved, the
// ones above not) is left alone: the stack is not whole.
func TestCatchUpJobSyncsAManifestTheServerMovedPast(t *testing.T) {
	s := newUnitStack(t)
	ctx := context.Background()
	tip := serverMovedTop(t, s)
	j := &catchUpJob{srv: New(s.root), cb: catchUpCallbacks{&fakeCallbacks{}}, now: time.Now}
	j.runOnce(ctx, []gitserver.RepoID{s.repo})
	m, _, err := readManifest(ctx, s.dir(t), "feat")
	if err != nil {
		t.Fatal(err)
	}
	if m.BranchTip != tip || len(m.Reviews) != 3 || m.Reviews[2].TipSHA != tip {
		t.Fatalf("manifest after the job = %+v; want R3 at %s", m, tip)
	}
	if rb, err := storetest.MustOpen(t, s.bare).RecordedBranch(ctx, "feat"); err != nil || rb.Manifest == "" {
		t.Errorf("recorded manifest = %+v, %v", rb, err)
	}
	if _, err := s.stacks().Land(ctx, gitserver.LandRequest{Repo: s.repo, Branch: "feat", TargetReviewID: "R3",
		LanderULID: catchUpPusher, DefaultBranch: "main"}); err != nil {
		t.Fatalf("land after the job: %v", err)
	}
}

func TestCatchUpJobLeavesADisconnectedStack(t *testing.T) {
	s := newUnitStack(t)
	ctx := context.Background()
	// R2 rebased onto a new commit, pinned as a server rebase pins its
	// patchset; R3 still on the old R2.
	tip := gittest.WriteCommits(t, s.bare, gittest.Commit{Ref: "refs/gitstack/reviews/R2/patchsets/2", Parent: s.c1b, Message: "two, rebased",
		Files: map[string]string{"c.txt": "c\n"}})[0]
	sendToCore(t, s.bare, "refs/gitstack/reviews/R2/patchsets/2")
	if err := storetest.Mutate(ctx, s.bare, "R2", func(r *store.Review) error {
		r.Patchsets = append(r.Patchsets, store.Patchset{Num: 2, Kind: store.PatchsetKindRebase, TipSHA: tip,
			BaseSHA: s.c1b, CommitSHAs: []string{tip}, OldTipSHA: s.c2, BranchPushID: "server-rebase-R2", CreatedAt: "2026-10-21T00:00:00Z"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, before, err := readManifest(ctx, s.dir(t), "feat")
	if err != nil {
		t.Fatal(err)
	}
	j := &catchUpJob{srv: New(s.root), cb: catchUpCallbacks{&fakeCallbacks{}}, now: time.Now}
	j.runOnce(ctx, []gitserver.RepoID{s.repo})
	if _, after, err := readManifest(ctx, s.dir(t), "feat"); err != nil || after != before {
		t.Errorf("manifest moved from %s to %s (%v); want it left alone", before, after, err)
	}
}
