package socket

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func TestPickStackBase(t *testing.T) {
	cases := []struct {
		name, stored, manifestBase, want string
		wantErr                          bool
	}{
		{name: "new stack, no base", want: "main"},
		{name: "new stack names its base", manifestBase: "release/1.x", want: "release/1.x"},
		{name: "stored base wins over an absent one", stored: "release/1.x", want: "release/1.x"},
		{name: "manifest agrees with stored", stored: "release/1.x", manifestBase: "release/1.x", want: "release/1.x"},
		{name: "manifest disagrees with stored", stored: "release/1.x", manifestBase: "release/2.x", wantErr: true},
		{name: "manifest names the default over a stored base", stored: "release/1.x", manifestBase: "main", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pickStackBase(tc.stored, tc.manifestBase, "main")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("pickStackBase = %q, want a refusal", got)
				}
				if !strings.Contains(err.Error(), "run gs sync") {
					t.Errorf("refusal %q does not point at gs sync", err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("pickStackBase = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// releaseStack builds main (seed) <- release/1.x (rel.txt) <- feature (f.txt)
// in the bare repo and returns the release-only commit and the feature
// commit.
func releaseStack(t *testing.T, tr *testRepo) (rel, feat string) {
	t.Helper()
	tr.git("checkout", "-b", "release/1.x")
	rel = tr.commit("rel.txt", "rel")
	tr.pushBranch("release/1.x", "refs/heads/release/1.x")
	tr.git("checkout", "-b", "feature")
	feat = tr.commit("f.txt", "f")
	tr.pushBranch("feature", "refs/heads/feature")
	return rel, feat
}

func saveOpenReview(t *testing.T, bare, id, branch, base string) {
	t.Helper()
	rec := &store.Review{
		ReviewID: id, BranchName: branch, BaseBranch: base, Status: store.StatusOpen,
		PositionInStack: 1, AuthorULID: "01H0000000000000000000000A", DefaultMergeKind: store.MergeKindSquash,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if _, err := storetest.SaveReview(context.Background(), bare, rec, ""); err != nil {
		t.Fatalf("save %s: %v", id, err)
	}
}

func featureBatch(tr *testRepo, tip string, m *manifest.Manifest) Batch {
	return Batch{
		Branch:   &Update{Old: zeroSHA, New: tip, Ref: "refs/heads/feature"},
		Manifest: &Update{Old: zeroSHA, New: tr.hashManifestBlob(m), Ref: "refs/gitstack/branches/feature/manifest"},
		BranchOf: "feature",
	}
}

// TestPushOnNonDefaultBaseMeasuresAgainstIt pins bug 1 of the stack-base
// work: the bottom review of a stack that lands into release/1.x must cover
// only its own commits, not release/1.x's commits that main lacks.
func TestPushOnNonDefaultBaseMeasuresAgainstIt(t *testing.T) {
	t.Run("manifest names the base", func(t *testing.T) {
		tr := newTestRepo(t)
		_, feat := releaseStack(t, tr)
		m := &manifest.Manifest{Branch: "feature", BranchTip: feat, Base: "release/1.x",
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: feat}}}
		if _, err := runReviewPush(t, tr.bare, featureBatch(tr, feat, m), "main", ""); err != nil {
			t.Fatalf("push: %v", err)
		}
		rev, _, err := storetest.LoadReview(context.Background(), tr.bare, "R1")
		if err != nil {
			t.Fatal(err)
		}
		if rev.BaseBranch != "release/1.x" {
			t.Errorf("auto-created BaseBranch = %q, want release/1.x", rev.BaseBranch)
		}
		if got := rev.Patchsets[0].CommitSHAs; !slices.Equal(got, []string{feat}) {
			t.Errorf("CommitSHAs = %v, want only the feature commit %s", got, feat)
		}
	})
	t.Run("old client drops the base", func(t *testing.T) {
		tr := newTestRepo(t)
		_, feat := releaseStack(t, tr)
		saveOpenReview(t, tr.bare, "R1", "feature", "release/1.x")
		m := &manifest.Manifest{Branch: "feature", BranchTip: feat,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: feat}}}
		if _, err := runReviewPush(t, tr.bare, featureBatch(tr, feat, m), "main", ""); err != nil {
			t.Fatalf("push: %v", err)
		}
		rev, _, err := storetest.LoadReview(context.Background(), tr.bare, "R1")
		if err != nil {
			t.Fatal(err)
		}
		if rev.BaseBranch != "release/1.x" {
			t.Errorf("BaseBranch = %q after a push without base, want release/1.x (never retarget)", rev.BaseBranch)
		}
		if got := rev.Patchsets[0].CommitSHAs; !slices.Equal(got, []string{feat}) {
			t.Errorf("CommitSHAs = %v, want only the feature commit %s", got, feat)
		}
	})
}

func TestPushRefusesBadStackBase(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, tr *testRepo)
		base  string
		want  string
	}{
		{name: "missing base", base: "release/9.x", want: "does not exist"},
		{name: "self", base: "feature", want: "own branch"},
		{
			name: "base carries a stack",
			setup: func(t *testing.T, tr *testRepo) {
				saveOpenReview(t, tr.bare, "R7", "release/1.x", "main")
			},
			base: "release/1.x", want: "open reviews of its own",
		},
		{
			name: "base differs from the stored one",
			setup: func(t *testing.T, tr *testRepo) {
				saveOpenReview(t, tr.bare, "R1", "feature", "release/1.x")
			},
			base: "main", want: "run gs sync",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTestRepo(t)
			_, feat := releaseStack(t, tr)
			if tc.setup != nil {
				tc.setup(t, tr)
			}
			m := &manifest.Manifest{Branch: "feature", BranchTip: feat, Base: tc.base,
				Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: feat}}}
			err := ValidateReviewPush(context.Background(), storetest.MustOpen(t, tr.bare), tr.bare, featureBatch(tr, feat, m), "main", nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateReviewPush = %v, want a refusal containing %q", err, tc.want)
			}
		})
	}
}

// TestPushRefusesTrunkCommitsOnReleaseStack pins the server guard against a
// client that ignores the stack's base: a release stack whose bottom review
// is built on main would carry main's commits into release/1.x.
func TestPushRefusesTrunkCommitsOnReleaseStack(t *testing.T) {
	tr := newTestRepo(t)
	tr.git("checkout", "-b", "release/1.x")
	tr.commit("rel.txt", "rel")
	tr.pushBranch("release/1.x", "refs/heads/release/1.x")
	tr.git("checkout", "main")
	tr.commit("main-only.txt", "m")
	tr.pushBranch("main", "refs/heads/main")
	tr.git("checkout", "-b", "feature")
	feat := tr.commit("f.txt", "f")
	tr.pushBranch("feature", "refs/heads/feature")

	m := &manifest.Manifest{Branch: "feature", BranchTip: feat, Base: "release/1.x",
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: feat}}}
	err := ValidateReviewPush(context.Background(), storetest.MustOpen(t, tr.bare), tr.bare, featureBatch(tr, feat, m), "main", nil)
	if err == nil || !strings.Contains(err.Error(), "R1 would carry 1 commits from main that are not on release/1.x") {
		t.Fatalf("ValidateReviewPush = %v, want the trunk-commits refusal", err)
	}
}

// TestPushRefusesStackOnAnotherStacksBase pins the reverse of the base rule:
// a branch that open reviews land into cannot carry a stack of its own.
func TestPushRefusesStackOnAnotherStacksBase(t *testing.T) {
	tr := newTestRepo(t)
	rel, _ := releaseStack(t, tr)
	saveOpenReview(t, tr.bare, "R1", "feature", "release/1.x")
	m := &manifest.Manifest{Branch: "release/1.x", BranchTip: rel,
		Reviews: []manifest.ManifestRow{{ReviewID: "R2", TipSHA: rel}}}
	b := Batch{
		Manifest: &Update{Old: zeroSHA, New: tr.hashManifestBlob(m), Ref: "refs/gitstack/branches/release/1.x/manifest"},
		BranchOf: "release/1.x",
	}
	err := ValidateReviewPush(context.Background(), storetest.MustOpen(t, tr.bare), tr.bare, b, "main", nil)
	if err == nil || !strings.Contains(err.Error(), "base of the open stack on feature") {
		t.Fatalf("ValidateReviewPush = %v, want the stack-home refusal naming feature", err)
	}
}

// TestPushKeepsStoredBaseThatGainedReviews: a base that passed the full
// check when it was set is only re-checked for existence, so a stack keeps
// pushing after its base gains reviews (the land step refuses that base),
// and is refused with retarget advice once the base is gone.
func TestPushKeepsStoredBaseThatGainedReviews(t *testing.T) {
	tr := newTestRepo(t)
	_, feat := releaseStack(t, tr)
	saveOpenReview(t, tr.bare, "R1", "feature", "release/1.x")
	saveOpenReview(t, tr.bare, "R7", "release/1.x", "main")
	m := &manifest.Manifest{Branch: "feature", BranchTip: feat, Base: "release/1.x",
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: feat}}}
	if err := ValidateReviewPush(context.Background(), storetest.MustOpen(t, tr.bare), tr.bare, featureBatch(tr, feat, m), "main", nil); err != nil {
		t.Fatalf("push to a stack whose stored base gained reviews: %v", err)
	}
	tr.git("--git-dir", tr.bare, "update-ref", "-d", "refs/heads/release/1.x")
	err := ValidateReviewPush(context.Background(), storetest.MustOpen(t, tr.bare), tr.bare, featureBatch(tr, feat, m), "main", nil)
	if err == nil || !strings.Contains(err.Error(), "base release/1.x no longer exists; retarget with gs review rebase --stack --onto <branch>") {
		t.Fatalf("ValidateReviewPush = %v, want the missing-base refusal", err)
	}
}

// TestRecordedStackBaseNeverRefuses: post-receive runs after the refs are
// committed, so a retarget that changed the stored base in between makes it
// fall back to the stored base instead of refusing.
func TestRecordedStackBaseNeverRefuses(t *testing.T) {
	tr := newTestRepo(t)
	_, feat := releaseStack(t, tr)
	saveOpenReview(t, tr.bare, "R1", "feature", "release/1.x")
	m := &manifest.Manifest{Branch: "feature", BranchTip: feat, Base: "release/2.x",
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: feat}}}
	if got := recordedStackBase(context.Background(), storetest.MustOpen(t, tr.bare), tr.bare, "feature", m, "main"); got != "release/1.x" {
		t.Errorf("recordedStackBase = %q, want the stored release/1.x", got)
	}
}

// TestPushAfterPartialServerRebase pins what a push records after a server
// rebase that moved R1 and stopped at a conflicting R2: R1's row carries the
// tip the server already recorded (no second patchset), and R2's row, now on
// that tip, gets a patchset and loses its needs_rebase flag.
func TestPushAfterPartialServerRebase(t *testing.T) {
	ctx := context.Background()
	tr := newTestRepo(t)
	tr.git("checkout", "-b", "feature")
	a := tr.commit("a.txt", "a")
	b := tr.commit("b.txt", "b")
	tr.pushBranch("feature", "refs/heads/feature")
	old := &manifest.Manifest{Branch: "feature", BranchTip: b,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}, {ReviewID: "R2", TipSHA: b}}}
	oldBatch := featureBatch(tr, b, old)
	if _, err := runReviewPush(t, tr.bare, oldBatch, "main", ""); err != nil {
		t.Fatalf("first push: %v", err)
	}

	// The server rebased R1 onto a moved main and flagged R2.
	tr.git("checkout", "main")
	tr.commit("m.txt", "m")
	tr.pushBranch("main", "refs/heads/main")
	tr.git("checkout", "-b", "rebased")
	tr.git("cherry-pick", a)
	a2 := tr.revParse("HEAD")
	if err := storetest.AppendPatchset(ctx, tr.bare, "R1", store.Patchset{Num: 2, Kind: store.PatchsetKindRebase,
		TipSHA: a2, CommitSHAs: []string{a2}, BranchPushID: "server-rebase-R1", CreatedAt: "2026-10-01T00:00:00Z", PushedByULID: "server"}); err != nil {
		t.Fatal(err)
	}
	if err := storetest.Mutate(ctx, tr.bare, "R2", func(r *store.Review) error {
		r.NeedsRebase, r.RebaseOntoSHA = true, a2
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The client replays R2 onto R1's server tip and pushes.
	tr.git("cherry-pick", b)
	b2 := tr.revParse("HEAD")
	tr.pushBranch("rebased", "refs/heads/feature")
	m := &manifest.Manifest{Branch: "feature", BranchTip: b2,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a2}, {ReviewID: "R2", TipSHA: b2}}}
	batch := Batch{
		Branch:   &Update{Old: b, New: b2, Ref: "refs/heads/feature"},
		Manifest: &Update{Old: oldBatch.Manifest.New, New: tr.hashManifestBlob(m), Ref: "refs/gitstack/branches/feature/manifest"},
		BranchOf: "feature",
	}
	if _, err := runReviewPush(t, tr.bare, batch, "main", ""); err != nil {
		t.Fatalf("push after the partial rebase: %v", err)
	}
	r1, _, _ := storetest.LoadReview(ctx, tr.bare, "R1")
	if len(r1.Patchsets) != 2 {
		t.Errorf("R1 patchsets = %d, want 2 (the push re-recorded the server's tip)", len(r1.Patchsets))
	}
	r2, _, _ := storetest.LoadReview(ctx, tr.bare, "R2")
	if len(r2.Patchsets) != 2 || r2.Patchsets[1].TipSHA != b2 {
		t.Errorf("R2 patchsets = %+v, want a second one at %s", r2.Patchsets, b2)
	}
	if r2.NeedsRebase || r2.RebaseOntoSHA != "" {
		t.Errorf("R2 still flagged after the push: %+v", r2)
	}
}
