package httpapi

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// checkRunEvent is GitHub's check_run delivery for a passing GitHub
// Actions "build" run on sha in repo 4242, in check suite <id>00 on
// headBranch. A fork's pull request run comes in this same shape, the
// fork's branch name and no pull requests, so only its workflow run says
// it is a fork's.
func checkRunEvent(id, sha, headBranch string) []byte {
	return []byte(`{"action":"completed","check_run":{"id":` + id + `,"name":"build","head_sha":"` + sha + `",
		"status":"completed","conclusion":"success","completed_at":"2026-11-30T00:00:0` + id + `Z",
		"app":{"slug":"github-actions"},
		"check_suite":{"id":` + id + `00,"head_branch":"` + headBranch + `","pull_requests":[]}},
		"repository":{"id":4242,"name":"demo","owner":{"login":"tester"}}}`)
}

// A contributor who pushes their lane's tip to a fork and opens a pull
// request against the mirror gets GitHub to run the fork's own workflow on
// that commit, with a job named after the required check that passes. The
// run reaches GitStack as a check run on the lane's tip, and it does not
// satisfy the check: the land still answers checks_missing. Under a
// policy.star no reported run does, the repo's own on its CI branch
// included; the builder's result on a request GitStack sent does, and the
// land goes through.
func TestForkCheckRunDoesNotSatisfyRequiredCheck(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	ctx := context.Background()
	recv := githubinbound.NewReceiver("secret", githubinbound.NewPostgresStore(l.db),
		func(context.Context, int64, int64) (string, string, bool) { return "tester", "demo", true })
	// The workflow run lookup: suite 100 ran the fork's commit, suite 200
	// the repo's.
	recv.WithActionsProvenance(func(_ context.Context, _, _, _ string, suiteID int64) (bool, bool) { return suiteID != 200, true })

	if status, err := recv.Process(ctx, "check_run", checkRunEvent("1", l.c1, "ivan/normalize-tmp")); err != nil || status != 200 {
		t.Fatalf("fork check_run = %d %v", status, err)
	}
	status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/land", map[string]any{})
	if status != 409 || outErrCode(out) != "checks_missing" {
		t.Fatalf("land with only a fork's pass = %d %v; want 409 checks_missing", status, out)
	}

	if status, err := recv.Process(ctx, "check_run", checkRunEvent("2", l.c1, "gitstack/ci/R1")); err != nil || status != 200 {
		t.Fatalf("own check_run = %d %v", status, err)
	}
	status, out = l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/land", map[string]any{})
	if status != 409 || outErrCode(out) != "checks_missing" {
		t.Fatalf("land with only reported passes = %d %v; want 409 checks_missing", status, out)
	}

	wireRequested(l.srv, l.db)
	requestedResult(t, l.srv, "tester", "demo", l.c1, "build", checks.OutcomePass)
	status, out = l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/land", map[string]any{})
	if status != 200 {
		t.Fatalf("land with the builder's requested pass = %d %v; want it landed", status, out)
	}
	if rev, _, _ := storetest.LoadReview(ctx, l.bare, "R1"); rev.Status != store.StatusLanded {
		t.Fatalf("R1 = %s; want landed", rev.Status)
	}
}

// A pull request's review whose required checks never reported says why:
// a fork's own workflows never count, so the way through is a writer's
// approval of its CI, which runs the repo's own CI on the tip.
func TestChecksAllowLandPullRequestMissingAction(t *testing.T) {
	t.Parallel()
	policy := checkpolicy.Policy{Enabled: true, Required: []string{"build"}}
	none := ghCheckReader{fakeChecksReader{checks: map[string][]githubinbound.Check{}}}
	pr := &store.Review{ReviewID: "R1", BranchName: "gh-pr/7", Origin: "github-pr", Patchsets: []store.Patchset{{Num: 1, TipSHA: "abc"}}}
	lerr := checksAllowLand(context.Background(), none, policy, "tester", "demo", &landing.Plan{Landing: []*store.Review{pr}})
	if lerr == nil || lerr.Code != "checks_missing" {
		t.Fatalf("land check of a pull request's review = %+v; want checks_missing", lerr)
	}
	if action, _ := lerr.Details["required_action"].(string); !strings.Contains(action, "gs review ci R1") {
		t.Fatalf("required_action = %q; want it to name gs review ci R1", action)
	}
}
