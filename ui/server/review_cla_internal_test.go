package server

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
)

// TestReviewCLAForOthers: anyone but the lane's contributor gets the
// read-only CLA notice while the contributor has not agreed, from the
// aggregate's CLA status the bar reads too; none once they agreed.
func TestReviewCLAForOthers(t *testing.T) {
	t.Parallel()
	s := &Server{}
	agg := &aggregate.Aggregate{ReviewID: "R4", Status: "open", CLA: &aggregate.CLAStatus{
		Path: "CLA.md", URL: "/dev/sandbox/blob/main/CLA.md", Owner: "dev3", Waiting: true, State: "failing",
	}}
	got := s.reviewCLA(context.Background(), "dev", "sandbox", agg, "U-DEV", false)
	if got == nil || got.CanAgree || got.Agreed || got.Owner != "dev3" || got.Path != "CLA.md" {
		t.Fatalf("reviewCLA for a maintainer = %+v", got)
	}
	agg.CLA.Agreed = true
	if got := s.reviewCLA(context.Background(), "dev", "sandbox", agg, "U-DEV", false); got != nil {
		t.Errorf("reviewCLA once agreed = %+v, want nil", got)
	}
}
