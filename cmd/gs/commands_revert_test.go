package main

import (
	"strings"
	"testing"
)

// The landed ids a revert hands to git are refused when they are not object
// ids.
func TestRevertTargetRefusesInvalidLandedIDs(t *testing.T) {
	ok := strings.Repeat("a", 40)
	for _, r := range []apiReviewLite{
		{ReviewID: "R1", LandedCommitSHA: "--output=x"},
		{ReviewID: "R1", LandedCommitSHA: ok, LandedBaseSHA: "HEAD~1"},
	} {
		if _, err := r.target(); err == nil || !strings.Contains(err.Error(), "the server sent") {
			t.Errorf("target(%+v) = %v; want a refusal", r, err)
		}
	}
	if _, err := (apiReviewLite{ReviewID: "R1", LandedCommitSHA: ok, LandedBaseSHA: ok}).target(); err != nil {
		t.Errorf("well-formed target refused: %v", err)
	}
	if _, err := (apiReviewLite{ReviewID: "R1", Status: "open"}).target(); err != nil {
		t.Errorf("unlanded review (no ids) refused: %v", err)
	}
}
