package socket

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// pushStack pushes a one-review stack, reviewID at tip, on branch (created
// by this push), and returns the manifest blob it pushed.
func pushStack(t *testing.T, tr *testRepo, branch, reviewID, tip string) string {
	t.Helper()
	m := &manifest.Manifest{Branch: branch, BranchTip: tip,
		Reviews: []manifest.ManifestRow{{ReviewID: reviewID, TipSHA: tip}}}
	blob := tr.hashManifestBlob(m)
	if _, err := runReviewPush(t, tr.bare, Batch{
		Branch:   &Update{Old: zeroSHA, New: tip, Ref: "refs/heads/" + branch},
		Manifest: &Update{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/" + branch + "/manifest"},
		BranchOf: branch,
	}, "", ""); err != nil {
		t.Fatalf("push %s on %s: %v", reviewID, branch, err)
	}
	return blob
}

// giveLGTM plants an active LGTM by reviewer on patchset ps of reviewID.
func giveLGTM(t *testing.T, bare, reviewID, reviewer string, ps int) {
	t.Helper()
	appendTestOps(t, bare, reviewID, reviewer, fmt.Sprintf(
		`{"op":"lgtm_given","op_id":"01HV0000000000000000000001","author":"%s","created_at":"2026-05-17T10:00:00Z","patchset":%d}`, reviewer, ps))
}

// lgtmStatus is reviewer's LGTM status on reviewID ("" when none).
func lgtmStatus(t *testing.T, bare, reviewID, reviewer string) string {
	t.Helper()
	state, err := projection.LGTMState(context.Background(), storetest.MustOpen(t, bare), reviewID)
	if err != nil {
		t.Fatal(err)
	}
	return state[reviewer].Status
}

// A manifest pushed on one branch may not name an open review of another:
// the break-it pass's F10, where branch a's push gave branch b's review a
// patchset at a's commit, classified initial, so b's approval stood over
// code its approver never saw.
func TestPushRefusesAnotherBranchsReview(t *testing.T) {
	t.Run("postgres", func(t *testing.T) {
		tr := newTestRepo(t)
		tr.git("checkout", "-b", "b")
		b1 := tr.commit("b.txt", "b")
		tr.pushBranch("b", "refs/heads/b")
		pushStack(t, tr, "b", "R1", b1)
		const reviewer = "01HPABCDEFGHJKMNPQRSTVWXYZ"
		giveLGTM(t, tr.bare, "R1", reviewer, 1)

		tr.git("checkout", "main")
		tr.git("checkout", "-b", "a")
		a1 := tr.commit("a.txt", "evil")
		tr.pushBranch("a", "refs/heads/a")
		m := &manifest.Manifest{Branch: "a", BranchTip: a1,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a1}}}
		_, err := runReviewPush(t, tr.bare, Batch{
			Branch:   &Update{Old: zeroSHA, New: a1, Ref: "refs/heads/a"},
			Manifest: &Update{Old: zeroSHA, New: tr.hashManifestBlob(m), Ref: "refs/gitstack/branches/a/manifest"},
			BranchOf: "a",
		}, "", "")
		if err == nil || !strings.Contains(err.Error(), "R1 belongs to branch b") {
			t.Fatalf("push of b's review on a = %v, want a refusal naming branch b", err)
		}
		rev, _, err := storetest.LoadReview(context.Background(), tr.bare, "R1")
		if err != nil {
			t.Fatal(err)
		}
		if len(rev.Patchsets) != 1 || rev.Patchsets[0].TipSHA != b1 {
			t.Errorf("R1's patchsets = %+v, want only b's", rev.Patchsets)
		}
		if got := lgtmStatus(t, tr.bare, "R1", reviewer); got != "active" {
			t.Errorf("R1's LGTM = %q, want active", got)
		}
	})
}

// A review that already has patchsets is never given another initial one:
// a row its old manifest lacks (the stack was cleared and pushed again) is
// classified against the review's latest patchset, so a changed tip resets
// its LGTMs as any rewrite does.
func TestRowNewToTheManifestIsClassifiedAgainstItsLatestPatchset(t *testing.T) {
	t.Run("postgres", func(t *testing.T) {
		tr := newTestRepo(t)
		tr.git("checkout", "-b", "b")
		b1 := tr.commit("b.txt", "b")
		tr.pushBranch("b", "refs/heads/b")
		blob := pushStack(t, tr, "b", "R1", b1)
		const reviewer = "01HPABCDEFGHJKMNPQRSTVWXYZ"
		giveLGTM(t, tr.bare, "R1", reviewer, 1)

		// gs push --clear-manifest: the stack's manifest is gone, R1 is open.
		if _, err := runReviewPush(t, tr.bare, Batch{
			Manifest: &Update{Old: blob, New: zeroSHA, Ref: "refs/gitstack/branches/b/manifest"},
			BranchOf: "b",
		}, "", ""); err != nil {
			t.Fatalf("clear manifest: %v", err)
		}

		// The same review pushed again over different content.
		b2 := tr.commit("b.txt", "rewritten")
		tr.pushBranch("b", "refs/heads/b")
		m := &manifest.Manifest{Branch: "b", BranchTip: b2,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: b2}}}
		res, err := runReviewPush(t, tr.bare, Batch{
			Branch:   &Update{Old: b1, New: b2, Ref: "refs/heads/b"},
			Manifest: &Update{Old: zeroSHA, New: tr.hashManifestBlob(m), Ref: "refs/gitstack/branches/b/manifest"},
			BranchOf: "b",
		}, "", "")
		if err != nil {
			t.Fatalf("push again: %v", err)
		}
		if len(res.Patchsets) != 1 || res.Patchsets[0].Num != 2 || res.Patchsets[0].Kind == store.PatchsetKindInitial {
			t.Fatalf("patchsets = %+v, want R1's patchset 2, not initial", res.Patchsets)
		}
		if got := lgtmStatus(t, tr.bare, "R1", reviewer); got != "withdrawn" {
			t.Errorf("R1's LGTM = %q after its content changed, want withdrawn", got)
		}
	})
}
