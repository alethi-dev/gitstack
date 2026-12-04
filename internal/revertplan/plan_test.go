package revertplan

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestOrder_NewestOnBaseFirst(t *testing.T) {
	// c is the tip-most landed commit (rank 0), a is oldest (rank 2). Reverting
	// must peel from the top: R3 (c), then R2 (b), then R1 (a).
	targets := []Target{
		{ReviewID: "R1", LandedSHA: "a"},
		{ReviewID: "R2", LandedSHA: "b"},
		{ReviewID: "R3", LandedSHA: "c"},
	}
	rank := map[string]int{"c": 0, "b": 1, "a": 2}

	got := Order(targets, rank)
	want := []string{"R3", "R2", "R1"}
	var gotIDs []string
	for _, tg := range got {
		gotIDs = append(gotIDs, tg.ReviewID)
	}
	if !reflect.DeepEqual(gotIDs, want) {
		t.Fatalf("order = %v; want %v", gotIDs, want)
	}
}

func TestOrder_UnknownSHASortsLastDeterministically(t *testing.T) {
	targets := []Target{
		{ReviewID: "R9", LandedSHA: "z"}, // not in rank
		{ReviewID: "R2", LandedSHA: "b"},
	}
	rank := map[string]int{"b": 5}
	got := Order(targets, rank)
	if got[0].ReviewID != "R2" || got[1].ReviewID != "R9" {
		t.Fatalf("order = %v; want [R2 R9]", []string{got[0].ReviewID, got[1].ReviewID})
	}
}

func TestValidate_Empty(t *testing.T) {
	if err := Validate(nil); err == nil {
		t.Fatal("expected error for empty target set")
	}
}

func TestValidate_RefusesNotLanded(t *testing.T) {
	err := Validate([]Target{
		{ReviewID: "R1", Status: "open", MergeKind: "squash", LandedSHA: ""},
	})
	if err == nil || !strings.Contains(err.Error(), "R1") {
		t.Fatalf("expected error naming R1 as not landed; got %v", err)
	}
}

func TestValidate_RefusesRebaseLandWithUnknownBase(t *testing.T) {
	err := Validate([]Target{
		{ReviewID: "R7", Status: "landed", MergeKind: "rebase", LandedSHA: "abc"},
	})
	if err == nil || !strings.Contains(err.Error(), "R7") || !strings.Contains(err.Error(), "rebase") || !errors.Is(err, ErrBaseUnknown) {
		t.Fatalf("expected ErrBaseUnknown naming R7 and rebase; got %v", err)
	}
	// The sentence stands alone: the sentinel's own text is not appended.
	if msg := err.Error(); !strings.HasSuffix(msg, "revert it manually") {
		t.Fatalf("message = %q; want it to end with the advice", msg)
	}
}

func TestValidate_AcceptsRebaseLandWithBase(t *testing.T) {
	err := Validate([]Target{
		{ReviewID: "R7", Status: "landed", MergeKind: "rebase", LandedSHA: "abc", LandedBaseSHA: "def"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// A rebase land of several reviews: each review's range ends at its top,
// so ordering by the top still peels the newest range first.
func TestOrder_RebaseRangesNewestFirst(t *testing.T) {
	targets := []Target{
		{ReviewID: "R1", MergeKind: "rebase", LandedBaseSHA: "base", LandedSHA: "a2"},
		{ReviewID: "R2", MergeKind: "rebase", LandedBaseSHA: "a2", LandedSHA: "b2"},
		{ReviewID: "R3", MergeKind: "squash", LandedSHA: "c"},
	}
	rank := map[string]int{"c": 0, "b2": 1, "b1": 2, "a2": 3, "a1": 4, "base": 5}
	got := Order(targets, rank)
	if got[0].ReviewID != "R3" || got[1].ReviewID != "R2" || got[2].ReviewID != "R1" {
		t.Fatalf("order = %v; want [R3 R2 R1]", []string{got[0].ReviewID, got[1].ReviewID, got[2].ReviewID})
	}
}

func TestRangeMessage(t *testing.T) {
	got := RangeMessage(Target{Title: "add billing", LandedBaseSHA: "aaa", LandedSHA: "bbb"})
	want := "Revert \"add billing\"\n\nThis reverts commits aaa..bbb.\n"
	if got != want {
		t.Fatalf("RangeMessage = %q; want %q", got, want)
	}
}

func TestValidate_AcceptsSquashAndMerge(t *testing.T) {
	err := Validate([]Target{
		{ReviewID: "R1", Status: "landed", MergeKind: "squash", LandedSHA: "a"},
		{ReviewID: "R2", Status: "landed", MergeKind: "merge", LandedSHA: "b"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestBranchName_JoinsIDsSortedAndLowercased(t *testing.T) {
	got := BranchName([]Target{{ReviewID: "R3"}, {ReviewID: "R1"}})
	if got != "revert-r1-r3" {
		t.Fatalf("branch name = %q; want revert-r1-r3", got)
	}
}

func TestBranchName_Single(t *testing.T) {
	if got := BranchName([]Target{{ReviewID: "R5"}}); got != "revert-r5" {
		t.Fatalf("branch name = %q; want revert-r5", got)
	}
}
