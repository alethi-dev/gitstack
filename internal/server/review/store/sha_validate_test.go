package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

const (
	validSHA1   = "0123456789abcdef0123456789abcdef01234567"
	validSHA256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func TestValidSHA(t *testing.T) {
	for _, s := range []string{validSHA1, validSHA256} {
		if !store.ValidSHA(s) {
			t.Errorf("ValidSHA(%q) = false; want true", s)
		}
	}
	for _, s := range []string{
		"", "abc", "deadbeef",
		strings.ToUpper(validSHA1),
		validSHA1[:39], validSHA1 + "0",
		"--exec=touch /tmp/pwned",
		"--onto=" + validSHA1,
		" " + validSHA1,
		validSHA1 + "\n",
	} {
		if store.ValidSHA(s) {
			t.Errorf("ValidSHA(%q) = true; want false", s)
		}
	}
}

func validReviewWithPatchset() *store.Review {
	r := newReview("R1", store.StatusOpen)
	r.Patchsets = []store.Patchset{{
		Num: 1, Kind: store.PatchsetKindInitial,
		TipSHA: validSHA1, TipTreeSHA: validSHA1, BaseSHA: "", BaseTreeSHA: validSHA1,
		CommitSHAs: []string{validSHA1}, BranchPushID: "P1",
		CreatedAt: "2026-05-17T10:01:00Z", PushedByULID: r.AuthorULID,
	}}
	return r
}

// TestSaveReviewRejectsOptionShapedSHAs: every SHA field is checked before
// the record is written, so a value that git would parse as an option can
// never be persisted through the store.
func TestSaveReviewRejectsOptionShapedSHAs(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		edit  func(*store.Review)
		field string
	}{
		{"base_sha", func(r *store.Review) { r.Patchsets[0].BaseSHA = "--exec=true" }, "base_sha"},
		{"tip_sha", func(r *store.Review) { r.Patchsets[0].TipSHA = "--onto=main" }, "tip_sha"},
		{"tip_sha empty", func(r *store.Review) { r.Patchsets[0].TipSHA = "" }, "tip_sha"},
		{"old_tip_sha", func(r *store.Review) { r.Patchsets[0].OldTipSHA = "HEAD" }, "old_tip_sha"},
		{"tip_tree_sha", func(r *store.Review) { r.Patchsets[0].TipTreeSHA = "abc" }, "tip_tree_sha"},
		{"base_tree_sha", func(r *store.Review) { r.Patchsets[0].BaseTreeSHA = "-x" }, "base_tree_sha"},
		{"commit_shas", func(r *store.Review) { r.Patchsets[0].CommitSHAs = []string{validSHA1, "--x"} }, "commit_shas[1]"},
		{"landed_commit_sha", func(r *store.Review) { r.LandedCommitSHA = "--x" }, "landed_commit_sha"},
		{"rebase_onto_sha", func(r *store.Review) { r.RebaseOntoSHA = "--x" }, "rebase_onto_sha"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bare := newBare(t)
			r := validReviewWithPatchset()
			tc.edit(r)
			_, err := store.SaveReview(ctx, openBare(bare), r, "")
			if err == nil {
				t.Fatal("SaveReview accepted a non-hex sha")
			}
			if !strings.Contains(err.Error(), "R1") || !strings.Contains(err.Error(), tc.field) {
				t.Errorf("error %q should name the review and the field %q", err, tc.field)
			}
			if _, _, err := openBare(bare).LoadReview(ctx, "R1"); err != store.ErrNotFound {
				t.Errorf("rejected save still wrote the ref: load err = %v", err)
			}
		})
	}
}

// TestSaveReviewAcceptsValidSHAs: a real record round-trips, with the empty
// bottom-of-stack base and both SHA-1 and SHA-256 ids accepted.
func TestSaveReviewAcceptsValidSHAs(t *testing.T) {
	ctx := context.Background()
	bare := newBare(t)
	r := validReviewWithPatchset()
	r.Patchsets = append(r.Patchsets, store.Patchset{
		Num: 2, Kind: store.PatchsetKindForcePush,
		TipSHA: validSHA256, TipTreeSHA: validSHA256, BaseSHA: validSHA256, BaseTreeSHA: validSHA256,
		CommitSHAs: []string{validSHA256}, OldTipSHA: validSHA1,
		BranchPushID: "P2", CreatedAt: "2026-05-17T10:02:00Z", PushedByULID: r.AuthorULID,
	})
	if _, err := store.SaveReview(ctx, openBare(bare), r, ""); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}
	got, _, err := openBare(bare).LoadReview(ctx, "R1")
	if err != nil {
		t.Fatalf("LoadReview: %v", err)
	}
	if len(got.Patchsets) != 2 || got.Patchsets[0].BaseSHA != "" || got.Patchsets[1].TipSHA != validSHA256 {
		t.Errorf("round-trip patchsets = %+v", got.Patchsets)
	}
}

// TestLoadReviewRejectsOptionShapedSHAs writes a meta blob behind the
// store's back (the way an imported foreign ref would arrive) and proves
// both the single-record load and the list scan refuse it, so a crafted
// base_sha can never reach a git rebase as a positional argument.
func TestLoadReviewRejectsOptionShapedSHAs(t *testing.T) {
	ctx := context.Background()
	bare := newBare(t)
	good := validReviewWithPatchset()
	if _, err := store.SaveReview(ctx, openBare(bare), good, ""); err != nil {
		t.Fatal(err)
	}
	bad := validReviewWithPatchset()
	bad.ReviewID = "R2"
	bad.Patchsets[0].BaseSHA = "--exec=touch pwned"
	bad.BranchName = "foreign-branch"
	writeMetaBlobRaw(t, bare, bad)

	if _, _, err := openBare(bare).LoadReview(ctx, "R2"); err == nil {
		t.Fatal("LoadReview accepted an option-shaped base_sha")
	} else if !strings.Contains(err.Error(), "R2") || !strings.Contains(err.Error(), "base_sha") {
		t.Errorf("LoadReview error %q should name the review and field", err)
	}
	if _, _, err := openBare(bare).LoadReview(ctx, "R1"); err != nil {
		t.Errorf("the untouched review must still load: %v", err)
	}
	if _, err := store.ListReviews(ctx, openBare(bare), store.Filter{}); err == nil {
		t.Fatal("ListReviews returned a list containing an invalid record")
	} else if !strings.Contains(err.Error(), "base_sha") {
		t.Errorf("ListReviews error %q should name the field", err)
	}
	// A filter that excludes the bad record on its header does not decode
	// it at all, so unrelated reads keep working.
	got, err := store.ListReviews(ctx, openBare(bare), store.Filter{Branch: good.BranchName})
	if err != nil {
		t.Fatalf("ListReviews filtered to the good branch: %v", err)
	}
	if len(got) != 1 || got[0].ReviewID != "R1" {
		t.Fatalf("ListReviews filtered to the good branch = %+v; want just R1", got)
	}
	// ListReviewIDs reads no bodies, so it still lists both ids.
	ids, err := openBare(bare).ListReviewIDs(ctx)
	if err != nil || len(ids) != 2 {
		t.Errorf("ListReviewIDs = %v, %v; want both ids", ids, err)
	}
}

// writeMetaBlobRaw stores r as its record without SaveReview's
// validation, simulating a record that reached the store by some path
// other than SaveReview (one written before a check it fails existed).
func writeMetaBlobRaw(t *testing.T, bare string, r *store.Review) {
	t.Helper()
	body, err := store.MarshalReview(r)
	if err != nil {
		t.Fatal(err)
	}
	reviewdbtest.PlantRecord(t, bare, r.ReviewID, body)
}
