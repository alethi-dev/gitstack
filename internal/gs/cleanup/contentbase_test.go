package cleanup

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// TestContentBasePrefersLandedReviewBase: a fully landed stack has no local
// manifest left, so the branch it landed into comes from the server's
// reviews, landed ones first; with none, the return base is used.
func TestContentBasePrefersLandedReviewBase(t *testing.T) {
	wd := t.TempDir()
	reviews := []reviewclient.ReviewSummary{
		{ReviewID: "R2", Status: "abandoned", BaseBranch: "main"},
		{ReviewID: "R1", Status: "landed", BaseBranch: "release/1.x"},
	}
	if got := contentBase(wd, "feat", "main", reviews); got != "release/1.x" {
		t.Errorf("contentBase = %q, want the landed review's release/1.x", got)
	}
	if got := contentBase(wd, "feat", "main", nil); got != "main" {
		t.Errorf("contentBase with no reviews = %q, want the return base", got)
	}
}
