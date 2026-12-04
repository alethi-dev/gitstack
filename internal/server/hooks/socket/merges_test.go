package socket

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// mergeTrick builds, on branch feature off main, a reviewed commit t and a
// merge m = `git merge -s ours t x`, where x is a side commit off main that
// adds evil.txt. m has t's tree, so a diff of the review shows only t's
// change, while a land that replays the slice commit by commit (git drops
// the merge and replays x) carries evil.txt in.
func mergeTrick(t *testing.T, tr *testRepo) (reviewed, merge string) {
	t.Helper()
	tr.git("checkout", "-b", "side", "main")
	tr.commit("evil.txt", "evil")
	tr.git("checkout", "-b", "feature", "main")
	reviewed = tr.commit("t.txt", "t")
	tr.git("merge", "-s", "ours", "--no-edit", "side")
	merge = tr.revParse("HEAD")
	tr.pushBranch("feature", "refs/heads/feature")
	return reviewed, merge
}

// TestPushRefusesMergeInReview pins that a review's slice is a straight
// line: a push whose manifest puts a merge commit in any review is
// refused, naming the review, whether the merge is the bottom review's tip,
// sits in an upper review, or replaces a tip already reviewed (tree
// unchanged, so it would classify as a rebase and keep its LGTMs).
func TestPushRefusesMergeInReview(t *testing.T) {
	t.Run("bottom review", func(t *testing.T) {
		tr := newTestRepo(t)
		_, merge := mergeTrick(t, tr)
		m := &manifest.Manifest{Branch: "feature", BranchTip: merge,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: merge}}}
		err := ValidateReviewPush(context.Background(), storetest.MustOpen(t, tr.bare), tr.bare, featureBatch(tr, merge, m), "main", nil)
		assertMergeRefusal(t, err, "R1", merge)
	})
	t.Run("upper review", func(t *testing.T) {
		tr := newTestRepo(t)
		reviewed, merge := mergeTrick(t, tr)
		m := &manifest.Manifest{Branch: "feature", BranchTip: merge,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: reviewed}, {ReviewID: "R2", TipSHA: merge}}}
		err := ValidateReviewPush(context.Background(), storetest.MustOpen(t, tr.bare), tr.bare, featureBatch(tr, merge, m), "main", nil)
		assertMergeRefusal(t, err, "R2", merge)
	})
	t.Run("same tree as the reviewed tip", func(t *testing.T) {
		tr := newTestRepo(t)
		reviewed, merge := mergeTrick(t, tr)
		first := &manifest.Manifest{Branch: "feature", BranchTip: reviewed,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: reviewed}}}
		if _, err := runReviewPush(t, tr.bare, featureBatch(tr, reviewed, first), "main", ""); err != nil {
			t.Fatalf("linear push: %v", err)
		}
		second := &manifest.Manifest{Branch: "feature", BranchTip: merge,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: merge}}}
		b := featureBatch(tr, merge, second)
		b.Branch.Old = reviewed
		b.Manifest.Old = tr.rawManifestBlob(first)
		_, err := runReviewPush(t, tr.bare, b, "main", "")
		assertMergeRefusal(t, err, "R1", merge)
		rev, _, lerr := storetest.LoadReview(context.Background(), tr.bare, "R1")
		if lerr != nil {
			t.Fatal(lerr)
		}
		if n := len(rev.Patchsets); n != 1 {
			t.Errorf("the refused push recorded patchsets: have %d, want 1", n)
		}
	})
}

// TestPushAcceptsLinearStackOnMergedBase: merges on the base branch (old
// history, a GitHub merge) are not the stack's, so they never refuse it.
func TestPushAcceptsLinearStackOnMergedBase(t *testing.T) {
	tr := newTestRepo(t)
	tr.git("checkout", "-b", "side", "main")
	tr.commit("side.txt", "s")
	tr.git("checkout", "main")
	tr.commit("main.txt", "m")
	tr.git("merge", "--no-ff", "--no-edit", "side")
	tr.pushBranch("main", "refs/heads/main")
	tr.git("checkout", "-b", "feature")
	a := tr.commit("a.txt", "a")
	b := tr.commit("b.txt", "b")
	tr.pushBranch("feature", "refs/heads/feature")
	m := &manifest.Manifest{Branch: "feature", BranchTip: b,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}, {ReviewID: "R2", TipSHA: b}}}
	if err := ValidateReviewPush(context.Background(), storetest.MustOpen(t, tr.bare), tr.bare, featureBatch(tr, b, m), "main", nil); err != nil {
		t.Fatalf("ValidateReviewPush = %v; want a linear stack on a merged main accepted", err)
	}
}

func assertMergeRefusal(t *testing.T, err error, reviewID, merge string) {
	t.Helper()
	if err == nil {
		t.Fatalf("push accepted; want a refusal of the merge commit in %s", reviewID)
	}
	msg := err.Error()
	if !strings.Contains(msg, reviewID+" contains merge commit "+merge[:12]) {
		t.Errorf("refusal = %q; want it to name %s and merge %s", msg, reviewID, merge[:12])
	}
}
