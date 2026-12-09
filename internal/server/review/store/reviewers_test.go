package store_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

const (
	dana     = "01HPDANA000000000000000000"
	mateo    = "01HPMATE000000000000000000"
	security = "policy:security"
)

// editStack applies e to the open reviews of branch feat in one unit of
// work, as the git side does.
func editStack(t *testing.T, h *store.Handle, bare string, e store.ReviewerEdit) (store.ReviewerEditResult, error) {
	t.Helper()
	ctx := context.Background()
	var res store.ReviewerEditResult
	err := store.Apply(ctx, h, func(w store.Writer) error {
		stack, _, err := store.OpenStackRecords(ctx, w, bare, "acme/store", "feat")
		if err != nil {
			return err
		}
		res, err = store.EditReviewers(ctx, w, stack, e)
		return err
	})
	return res, err
}

func reviewersOf(t *testing.T, h *store.Handle, id string) *store.Review {
	t.Helper()
	r, _, err := h.LoadReview(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func newOpenReview(t *testing.T, h *store.Handle, id string, pos int) {
	t.Helper()
	r := &store.Review{ReviewID: id, Repo: "acme/store", BranchName: "feat", BaseBranch: "main", PositionInStack: pos,
		AuthorULID: "01HPAUTH000000000000000000", Title: id, Status: store.StatusOpen, CreatedAt: "2026-12-09T10:00:00Z",
		DefaultMergeKind: store.MergeKindSquash}
	if _, err := store.SaveReview(context.Background(), h, r, ""); err != nil {
		t.Fatal(err)
	}
}

// TestEditReviewersStackAndOverrides walks the design's stack example:
// stack-wide changes reach every review but those overriding the key, a
// review's own change is an override, a stack change made on a review
// clears its override, and a removal the actor may not make on a review
// keeps the reviewer there as an override.
func TestEditReviewersStackAndOverrides(t *testing.T) {
	bare := newBare(t)
	h := openBare(bare)
	ctx := context.Background()
	for i, id := range []string{"R1", "R2", "R3"} {
		newOpenReview(t, h, id, i+1)
	}
	has := func(id, key string) bool { return reviewersOf(t, h, id).HasReviewer(key) }

	if _, err := editStack(t, h, bare, store.ReviewerEdit{ReviewID: "R1", Scope: store.ScopeStack, Add: []string{security}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"R1", "R2", "R3"} {
		if !has(id, security) {
			t.Fatalf("%s lacks security after a stack add", id)
		}
	}

	// Not on R2.
	if _, err := editStack(t, h, bare, store.ReviewerEdit{ReviewID: "R2", Scope: store.ScopeReview, Remove: []string{security}}); err != nil {
		t.Fatal(err)
	}
	if has("R2", security) || reviewersOf(t, h, "R2").ReviewerOverrides[security] != store.OverrideRemove {
		t.Fatalf("R2 after a review removal: %+v", reviewersOf(t, h, "R2"))
	}

	// dana on the whole stack, made on R3: R2's override of security stays.
	if _, err := editStack(t, h, bare, store.ReviewerEdit{ReviewID: "R3", Scope: store.ScopeStack, Add: []string{dana}}); err != nil {
		t.Fatal(err)
	}
	if !has("R2", dana) || has("R2", security) {
		t.Fatalf("R2 after a stack add on R3: %+v", reviewersOf(t, h, "R2"))
	}

	// dana off the whole stack by someone who may not remove her from R3.
	res, err := editStack(t, h, bare, store.ReviewerEdit{ReviewID: "R1", Scope: store.ScopeStack, Remove: []string{dana},
		MayRemove: func(r *store.Review) bool { return r.ReviewID != "R3" }})
	if err != nil {
		t.Fatal(err)
	}
	if has("R1", dana) || has("R2", dana) || !has("R3", dana) {
		t.Fatalf("after the stack removal: R1 %v R2 %v R3 %v", has("R1", dana), has("R2", dana), has("R3", dana))
	}
	if len(res.Skipped) != 1 || res.Skipped[0] != (store.SkippedReviewer{ReviewID: "R3", Key: dana, Reason: store.SkipReviewersPolicy}) {
		t.Fatalf("skipped = %+v", res.Skipped)
	}
	if reviewersOf(t, h, "R3").ReviewerOverrides[dana] != store.OverrideAdd {
		t.Fatalf("R3 keeps dana as an override: %+v", reviewersOf(t, h, "R3").ReviewerOverrides)
	}

	// security on the whole stack again, made on R2: R2's override goes.
	if _, err := editStack(t, h, bare, store.ReviewerEdit{ReviewID: "R2", Scope: store.ScopeStack, Add: []string{security}}); err != nil {
		t.Fatal(err)
	}
	if r2 := reviewersOf(t, h, "R2"); !r2.HasReviewer(security) || len(r2.ReviewerOverrides) != 0 {
		t.Fatalf("R2 after a stack add made on it: %+v", r2)
	}

	// A review carved later starts from the stack's list alone.
	r4 := &store.Review{ReviewID: "R4", BranchName: "feat"}
	if err := store.SeedReviewers(ctx, h, r4); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r4.ReviewerGroups, []string{security}) || len(r4.ReviewerULIDs) != 0 || len(r4.ReviewerOverrides) != 0 {
		t.Fatalf("seeded R4 = %+v", r4)
	}

	// Reset puts R3 back on the stack's list.
	if _, err := editStack(t, h, bare, store.ReviewerEdit{ReviewID: "R3", Scope: store.ScopeReview, Reset: true}); err != nil {
		t.Fatal(err)
	}
	if r3 := reviewersOf(t, h, "R3"); r3.HasReviewer(dana) || len(r3.ReviewerOverrides) != 0 || !r3.HasReviewer(security) {
		t.Fatalf("R3 after reset: %+v", r3)
	}

	// Deleting the stack's data takes its list.
	if err := store.DeleteBranchDescription(ctx, h, "feat"); err != nil {
		t.Fatal(err)
	}
	if list, err := h.StackReviewers(ctx, "feat"); err != nil || len(list) != 0 {
		t.Fatalf("list after delete = %v, %v", list, err)
	}
}

// TestEditReviewersRefusals: a review-scope removal of GitHub's reviewer,
// or one the actor may not make, is refused; a closed review is too.
func TestEditReviewersRefusals(t *testing.T) {
	bare := newBare(t)
	h := openBare(bare)
	ctx := context.Background()
	newOpenReview(t, h, "R1", 1)
	if err := store.Mutate(ctx, h, "R1", func(r *store.Review) error {
		r.ReviewerULIDs, r.GitHubReviewerULIDs = []string{dana, mateo}, []string{dana}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var refused *store.ErrRemoveRefused
	_, err := editStack(t, h, bare, store.ReviewerEdit{ReviewID: "R1", Scope: store.ScopeReview, Remove: []string{dana}})
	if !errors.As(err, &refused) || refused.Reason != store.SkipGitHub {
		t.Fatalf("removing GitHub's reviewer: %v", err)
	}
	_, err = editStack(t, h, bare, store.ReviewerEdit{ReviewID: "R1", Scope: store.ScopeReview, Remove: []string{mateo},
		MayRemove: func(*store.Review) bool { return false }})
	if !errors.As(err, &refused) || refused.Reason != store.SkipReviewersPolicy {
		t.Fatalf("a removal the actor may not make: %v", err)
	}
	if _, err := editStack(t, h, bare, store.ReviewerEdit{ReviewID: "R9", Scope: store.ScopeReview, Add: []string{mateo}}); !errors.Is(err, store.ErrReviewNotOpen) {
		t.Fatalf("a review not in the stack: %v", err)
	}
	// Removing a person stored by handle removes every spelling.
	if err := store.Mutate(ctx, h, "R1", func(r *store.Review) error {
		r.ReviewerULIDs = append(r.ReviewerULIDs, "sam")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const sam = "01HPSAM0000000000000000000"
	if _, err := editStack(t, h, bare, store.ReviewerEdit{ReviewID: "R1", Scope: store.ScopeReview, Remove: []string{sam},
		Spellings: map[string][]string{sam: {"sam"}}}); err != nil {
		t.Fatal(err)
	}
	if r := reviewersOf(t, h, "R1"); slices.Contains(r.ReviewerULIDs, "sam") {
		t.Fatalf("sam still listed: %v", r.ReviewerULIDs)
	}
}

func TestReviewerKeys(t *testing.T) {
	for key, want := range map[string]bool{
		"owners": true, "policy:security": true, "policy:": false, "policy:a\x00b": false,
		dana: true, "dana": false, "": false,
	} {
		if got := store.ValidReviewerKey(key); got != want {
			t.Errorf("ValidReviewerKey(%q) = %v, want %v", key, got, want)
		}
	}
}
