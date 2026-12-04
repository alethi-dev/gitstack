package httpapi

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
)

// The response ETag covers the land targets' check state too, so a lower
// review's CI result moving invalidates a cached aggregate; with no targets it
// is unchanged from the review-only form.
func TestReviewResponseETagCoversLandTargets(t *testing.T) {
	t.Parallel()
	own := checkpolicy.Result{State: checkpolicy.StateSuccess}
	base := reviewResponseETag(`"git"`, own)
	if got := reviewResponseETag(`"git"`, own, []checkpolicy.Result{}...); got != base {
		t.Fatalf("no targets should not change the ETag: %s != %s", got, base)
	}
	passing := reviewResponseETag(`"git"`, own, checkpolicy.Result{State: checkpolicy.StateSuccess})
	failing := reviewResponseETag(`"git"`, own, checkpolicy.Result{State: checkpolicy.StateFailure, Failing: []string{"e2e"}})
	if passing == failing || passing == base {
		t.Fatalf("target check state must move the ETag: base %s passing %s failing %s", base, passing, failing)
	}
}
