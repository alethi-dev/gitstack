package httpapi

import (
	"context"
	"strconv"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// A pull request's review (gh-pr/<n>) from a fork is an outsider's code
// that GitHub moves under GitHub's rules, so it is held to a lane's CI
// gate: its checks are asked for only on a writer's approval of one tip.
// One from the repo itself is planned like any ready review.

// newPRCITest is newLaneCITest with R1 the review of pull request #7, on
// gh-pr/7.
func newPRCITest(t *testing.T, files map[string]string, mirror bool) laneCITest {
	t.Helper()
	return newOutsideCITest(t, files, mirror, "gh-pr/7", "github-pr")
}

// gs review ci on a pull request from a fork (one GitStack has no record
// of counts as one) asks the builder only for the tip the writer approved: no tip is tip_required, a tip the
// review moved past is tip_moved, a change to the CI setup files needs
// confirm_ci_files, and none of those starts a build.
func TestPRCIRunsOnlyAPinnedApprovedTip(t *testing.T) {
	t.Parallel()
	l := newPRCITest(t, map[string]string{".buildkite/pipeline.yml": "steps: []\n", "a.txt": "a\n"}, false)
	l.connect(t)

	if status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/ci", map[string]any{}); status != 400 || outErrCode(out) != "tip_required" {
		t.Fatalf("ci with no tip = %d %v; want 400 tip_required", status, out)
	}
	if status, out := l.approve(t, "test-token", map[string]any{"tip_sha": l.base}); status != 409 || outErrCode(out) != "tip_moved" {
		t.Fatalf("ci at a stale tip = %d %v; want 409 tip_moved", status, out)
	}
	status, out := l.approve(t, "test-token", nil)
	e, _ := out["error"].(map[string]any)
	details, _ := e["details"].(map[string]any)
	if files, _ := details["files"].([]any); status != 409 || outErrCode(out) != "ci_files_changed" || len(files) != 1 {
		t.Fatalf("ci changing the pipeline = %d %v; want 409 ci_files_changed naming it", status, out)
	}
	if n := len(l.fake.Builds()); n != 0 {
		t.Fatalf("refused requests started %d builds", n)
	}

	status, out = l.approve(t, "test-token", map[string]any{"confirm_ci_files": true})
	approval, _ := out["ci_approval"].(map[string]any)
	if status != 200 || approval["fresh"] != true || approval["by"] != "tester" || out["tip_sha"] != l.c1 {
		t.Fatalf("confirmed ci = %d %v; want tester's approval of %s", status, out, l.c1)
	}
	l.srv.deliverCIRequests(context.Background())
	if builds := l.fake.Builds(); len(builds) != 1 || builds[0].Commit != l.c1 {
		t.Fatalf("builds = %+v; want one of %s", builds, l.c1)
	}
	if ok, _ := l.srv.laneCI.Live(context.Background(), l.rec.ID, "R1", l.c1); !ok {
		t.Fatal("the approval was not recorded")
	}
}

// A pull request from the repo itself is planned like any ready review:
// its checks are asked for with no approval. One from a fork asks for
// nothing until a writer approves it.
func TestPRCIFromTheRepoNeedsNoApproval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		head string
		want int
	}{{"tester/demo", 1}, {"ivan/demo", 0}} {
		l := newPRCITest(t, nil, false)
		l.connect(t)
		ctx := context.Background()
		if err := l.srv.repos.SetGitHubLink(ctx, "tester", "demo", registry.GitHubLink{Owner: "tester", Repo: "demo", InstallationID: 1}); err != nil {
			t.Fatal(err)
		}
		gstore := githubinbound.NewPostgresStore(l.db)
		l.srv.WithGitHubInbound(gstore, nil, nil, "secret")
		if err := gstore.UpsertPullRequest(ctx, githubinbound.PullRequest{Namespace: "tester", Name: "demo", Number: 7, State: "open",
			BaseRef: "main", BaseSHA: l.base, HeadSHA: l.c1, HeadRef: "fix", HeadRepoFullName: tc.head,
			CreatedAt: "2026-11-30T00:00:00Z", UpdatedAt: "2026-11-30T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
		if err := gstore.SetPullRequestReviewID(ctx, "tester", "demo", 7, "R1"); err != nil {
			t.Fatal(err)
		}
		rec, _ := l.srv.repos.Get(ctx, "tester", "demo")
		l.rec = rec
		l.evaluate(t)
		if got := l.requests(t); len(got) != tc.want {
			t.Fatalf("a pull request from %s asked for %+v; want %d requests", tc.head, got, tc.want)
		}
	}
}

// On a repo whose only builder is GitHub Actions, a pull request from a
// fork meets its required checks the way a lane does: a writer approves CI
// on the review's tip, the request runs on its own branch on the mirror at
// that tip, and the builder's result on the request counts. The fork's own
// run on the same commit never does, and the pull request's branch never
// reaches the mirror.
func TestPRCIApprovalOnAnActionsOnlyRepoMeetsRequiredChecks(t *testing.T) {
	t.Parallel()
	l := newPRCITest(t, nil, true)
	githubBuilder(t, l.ciTestServer)
	ctx := context.Background()
	state := func() any {
		t.Helper()
		_, out := l.do(t, "GET", "test-token", "/api/v1/repos/tester/demo/reviews/R1", nil)
		c, _ := out["checks"].(map[string]any)
		return c["state"]
	}
	if c := l.caps(t, "test-token"); c["can_approve_ci"] != true {
		t.Fatalf("writer before approval = %v; want can_approve_ci", c)
	}
	status, out := l.approve(t, "test-token", nil)
	approval, _ := out["ci_approval"].(map[string]any)
	if status != 200 || out["checks_started"] != true || out["tip_sha"] != l.c1 || approval["by"] != "tester" {
		t.Fatalf("approve = %d %v; want checks_started at %s under tester's approval", status, out, l.c1)
	}
	req, ok := l.requests(t)[l.c1]
	if !ok {
		t.Fatalf("requests = %+v; want one on %s", l.requests(t), l.c1)
	}
	l.srv.deliverCIRequests(ctx)
	waitMirrorRef(t, l.target, githubapp.CheckRequestRef(req.ID), l.c1)
	if err := newGitCmd(l.target, "rev-parse", "--verify", "--quiet", "refs/heads/gh-pr/7").Run(); err == nil {
		t.Fatal("gh-pr/7 reached the mirror")
	}
	if err := l.checks.Upsert(ctx, checks.Check{RepoID: l.rec.ID, CommitSHA: l.c1, Integration: checks.GitHubIntegration,
		Kind: checks.KindGitHub, CheckName: "build", Outcome: checks.OutcomePass, FromFork: true, UpdatedAt: "2026-11-30T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != string(checkpolicy.StatePending) {
		t.Fatalf("checks with only the fork's pass = %v; want pending on the request", got)
	}
	l.pass(t, req)
	if got := state(); got != string(checkpolicy.StateSuccess) {
		t.Fatalf("checks with the builder's pass = %v; want success", got)
	}
}

// The same path through Merge PR (S5's prMergeGate), as a writer who is
// not an owner merges it, so neither the owner bypass nor a skip applies:
// with the policy's LGTM given, the merge is refused checks_missing, then
// after the approval checks_pending, until the builder's result on the
// approval's request passes at the approved tip. Reported runs (the fork's, the repo's own) still refuse it, and GitHub is asked to merge only once, at the judged tip.
func TestPRMergeAfterCIApprovalOnAnActionsOnlyRepo(t *testing.T) {
	t.Parallel()
	l := newPRCITest(t, nil, true)
	githubBuilder(t, l.ciTestServer)
	ctx := context.Background()
	mustUpdateRef(t, l.bare, "refs/heads/main",
		commitFile(t, l.bare, l.base, policyscript.Path, star(`lgtms(1), check("build")`)))
	if err := l.srv.repos.SetGitHubLink(ctx, "tester", "demo", registry.GitHubLink{
		Owner: "tester", Repo: "demo", InstallationID: 1, MirrorEnabled: true, AllowSquashMerge: true,
	}); err != nil {
		t.Fatal(err)
	}
	gstore := githubinbound.NewPostgresStore(l.db)
	wb := &fakePRProvider{mergeSHA: "m1"}
	l.srv.WithGitHubInbound(gstore, githubinbound.NewWriteBack(wb, gstore), nil, "secret")
	if err := gstore.UpsertPullRequest(ctx, githubinbound.PullRequest{
		Namespace: "tester", Name: "demo", Number: 7, State: "open", Title: "fix",
		BaseRef: "main", BaseSHA: l.base, HeadSHA: l.c1, HeadRef: "fix", HeadRepoFullName: "ivan/demo",
		AuthorLogin: "ivan", AuthorID: 77, CreatedAt: "2026-11-30T00:00:00Z", UpdatedAt: "2026-11-30T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := gstore.SetPullRequestReviewID(ctx, "tester", "demo", 7, "R1"); err != nil {
		t.Fatal(err)
	}

	// wes: a writer, not an owner, with a token.
	wesID, _ := ulid.New()
	mustAddRepoWriter(t, l.srv, "tester", "demo", wesID)
	devID, _ := ulid.New()
	if err := l.srv.devices.Create(ctx, devices.Device{ULID: devID, UserULID: wesID, Name: "wes",
		TokenHash: auth.HashToken("wes-token"), CreatedAt: "2026-11-30T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	merge := func() string {
		t.Helper()
		status, out := l.do(t, "POST", "wes-token", "/api/v1/repos/tester/demo/reviews/R1/pr/merge", map[string]any{})
		return strconv.Itoa(status) + " " + outErrCode(out)
	}

	if got := merge(); got != "409 no_lgtm" {
		t.Fatalf("merge with no LGTM = %q; want 409 no_lgtm", got)
	}
	tester, _ := l.srv.users.ByHandle(ctx, "tester")
	seedLGTM(t, l.bare, "R1", tester.ULID)
	if got := merge(); got != "409 checks_missing" {
		t.Fatalf("merge before CI approval = %q; want 409 checks_missing", got)
	}

	if status, out := l.approve(t, "test-token", nil); status != 200 || out["checks_started"] != true {
		t.Fatalf("approve = %d %v; want checks_started", status, out)
	}
	req, ok := l.requests(t)[l.c1]
	if !ok {
		t.Fatalf("requests = %+v; want one on %s", l.requests(t), l.c1)
	}
	if got := merge(); got != "409 checks_pending" {
		t.Fatalf("merge after approval, before any run = %q; want 409 checks_pending", got)
	}

	recv := githubinbound.NewReceiver("secret", gstore,
		func(context.Context, int64, int64) (string, string, bool) { return "tester", "demo", true })
	// Suite 100 is the fork's pull_request run, suite 200 the repo's run
	// on its CI branch.
	recv.WithActionsProvenance(func(_ context.Context, _, _, _ string, suiteID int64) (bool, bool) { return suiteID != 200, true })
	if status, err := recv.Process(ctx, "check_run", checkRunEvent("1", l.c1, "ivan/fix")); err != nil || status != 200 {
		t.Fatalf("fork check_run = %d %v", status, err)
	}
	if got := merge(); got != "409 checks_pending" {
		t.Fatalf("merge with only the fork's pass = %q; want 409 checks_pending", got)
	}
	if wb.lastMergeMethod != "" {
		t.Fatalf("GitHub was asked to merge (%q) before the required checks passed", wb.lastMergeMethod)
	}

	if status, err := recv.Process(ctx, "check_run", checkRunEvent("2", l.c1, "gitstack/ci/"+req.ID)); err != nil || status != 200 {
		t.Fatalf("own check_run = %d %v", status, err)
	}
	// Under a policy.star no reported run meets the check, the repo's own
	// included; the builder's result on a request GitStack sent does.
	if got := merge(); got != "409 checks_pending" {
		t.Fatalf("merge with only reported passes = %q; want 409 checks_pending", got)
	}
	l.pass(t, req)
	if got := merge(); got != "200 " {
		t.Fatalf("merge with the builder's requested pass = %q; want 200", got)
	}
	if wb.lastMergeMethod != "squash" || wb.lastHeadSHA != l.c1 {
		t.Fatalf("GitHub merge = %q at %q; want squash at the approved tip %s", wb.lastMergeMethod, wb.lastHeadSHA, l.c1)
	}
}

// Without a writer's approval of the latest tip nothing is asked for: no
// tip, a tip the review moved past, an unconfirmed CI file change, a
// reader, Run checks and a planner run all leave the pull request with no
// check request.
func TestPRCIUnapprovedAsksForNothing(t *testing.T) {
	t.Parallel()
	l := newPRCITest(t, map[string]string{".github/workflows/ci.yml": "on: push\n", "a.txt": "a\n"}, false)
	l.connect(t)
	if status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/ci", map[string]any{}); status != 400 || outErrCode(out) != "tip_required" {
		t.Fatalf("ci with no tip = %d %v; want 400 tip_required", status, out)
	}
	if status, out := l.approve(t, "test-token", map[string]any{"tip_sha": l.base}); status != 409 || outErrCode(out) != "tip_moved" {
		t.Fatalf("ci at a stale tip = %d %v; want 409 tip_moved", status, out)
	}
	if status, out := l.approve(t, "test-token", nil); status != 409 || outErrCode(out) != "ci_files_changed" {
		t.Fatalf("ci changing a workflow = %d %v; want 409 ci_files_changed", status, out)
	}
	if status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/checks/run", map[string]any{}); status != 409 || outErrCode(out) != "pr_ci" {
		t.Fatalf("checks/run = %d %v; want 409 pr_ci", status, out)
	}
	if status, out := l.approve(t, "dev2-token", nil); status != 403 {
		t.Fatalf("a reader's approval = %d %v; want 403", status, out)
	}
	l.evaluate(t)
	if got := l.requests(t); len(got) != 0 {
		t.Fatalf("an unapproved pull request asked for %+v", got)
	}
}

// An approval covers one tip. When the pull request moves, its sync plans
// the stack: the new tip asks for nothing until a writer approves it, and
// the old approval cannot be given again.
func TestPRCIApprovalFollowsTheReview(t *testing.T) {
	t.Parallel()
	l := newPRCITest(t, nil, false)
	l.connect(t)
	ctx := context.Background()
	if status, out := l.approve(t, "test-token", nil); status != 200 {
		t.Fatalf("approve = %d %v", status, out)
	}
	tip := l.newPatchset(t)
	if status, out := l.approve(t, "test-token", map[string]any{"tip_sha": l.c1}); status != 409 || outErrCode(out) != "tip_moved" {
		t.Fatalf("approve the old tip after the pull request moved = %d %v; want 409 tip_moved", status, out)
	}
	l.srv.prMaterialized(ctx, "tester", "demo", gitserver.StackChange{Branch: "gh-pr/7",
		Patchsets: []gitserver.PatchsetAllocated{{ReviewID: "R1", Num: 2, Kind: "extended"}}})
	l.evaluate(t)
	if _, ok := l.requests(t)[tip]; ok {
		t.Fatal("the new tip was asked for with no approval")
	}
	if ok, _ := l.srv.laneCI.Live(ctx, l.rec.ID, "R1", tip); ok {
		t.Fatal("the new tip reads approved")
	}
	if status, out := l.approve(t, "test-token", nil); status != 200 || out["tip_sha"] != tip {
		t.Fatalf("approve the new tip = %d %v", status, out)
	}
	if _, ok := l.requests(t)[tip]; !ok {
		t.Fatalf("requests = %+v; want one on %s", l.requests(t), tip)
	}
}

// With no builder, a pull request's review has no CI GitStack can run:
// ci_unavailable, and no approval is recorded.
func TestPRCIWithoutCIIsUnavailable(t *testing.T) {
	t.Parallel()
	l := newPRCITest(t, nil, false)
	if status, out := l.approve(t, "test-token", nil); status != 409 || outErrCode(out) != "ci_unavailable" {
		t.Fatalf("ci with no CI service = %d %v; want 409 ci_unavailable", status, out)
	}
	if _, ok, _ := l.srv.laneCI.Get(context.Background(), l.rec.ID, "R1", l.c1); ok {
		t.Fatal("an approval was recorded with no CI to run")
	}
}

// A pull request's review offers a writer Approve CI, with the CI setup
// files it changes, as a lane does; a reader gets neither. The approval
// then shows on the review: who approved which tip, and who cancelled it.
func TestPRReviewShowsCIApproval(t *testing.T) {
	t.Parallel()
	l := newPRCITest(t, map[string]string{".buildkite/pipeline.yml": "steps: []\n", "a.txt": "a\n"}, false)
	l.connect(t)
	c := l.caps(t, "test-token")
	if files, _ := c["ci_files"].([]any); c["can_approve_ci"] != true || len(files) != 1 {
		t.Fatalf("writer before approval = %v; want can_approve_ci naming the pipeline", c)
	}
	if c := l.caps(t, "dev2-token"); c["can_approve_ci"] != nil {
		t.Fatalf("reader before approval = %v; want no can_approve_ci", c)
	}
	if status, out := l.approve(t, "test-token", map[string]any{"confirm_ci_files": true}); status != 200 {
		t.Fatalf("approve = %d %v", status, out)
	}
	c = l.caps(t, "test-token")
	approval, _ := c["ci_approval"].(map[string]any)
	if approval["by"] != "tester" || approval["tip"] != l.c1 {
		t.Fatalf("capabilities = %v; want ci_approval by tester at %s", c, l.c1)
	}
	if c["can_approve_ci"] != nil || c["can_cancel_checks"] != true {
		t.Fatalf("capabilities after approval = %v; want no can_approve_ci and can_cancel_checks", c)
	}

	if status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/checks/cancel", map[string]any{}); status != 200 {
		t.Fatalf("cancel = %d %v", status, out)
	}
	c = l.caps(t, "test-token")
	if approval, _ := c["ci_approval"].(map[string]any); approval["cancelled_by"] != "tester" {
		t.Fatalf("capabilities after cancel = %v; want ci_approval cancelled by tester", c)
	}
}

// Run checks names no tip, so it never builds a pull request's review, and
// the review does not offer it.
func TestPRRunChecksRefused(t *testing.T) {
	t.Parallel()
	l := newPRCITest(t, nil, false)
	mustUpdateRef(t, l.bare, "refs/heads/main", commitChecksPolicy(t, l.bare, l.base, `["buildkite:api"]`))
	l.connect(t)
	if c := l.caps(t, "test-token"); c["can_run_checks"] != nil {
		t.Fatalf("writer on a pull request's review = %v; want no can_run_checks", c)
	}
	status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/checks/run", map[string]any{})
	if status != 409 || outErrCode(out) != "pr_ci" {
		t.Fatalf("checks/run on a pull request's review = %d %v; want 409 pr_ci", status, out)
	}
	if n := len(l.fake.Builds()); n != 0 {
		t.Fatalf("builds = %d; want none", n)
	}
}

// Cancel on a pull request's review withdraws the approval with its
// builds, so the same tip needs a writer's approval again, CI files and
// all, before a CI service builds it.
func TestPRCICancelWithdrawsApproval(t *testing.T) {
	t.Parallel()
	l := newPRCITest(t, nil, false)
	l.connect(t)
	if status, out := l.approve(t, "test-token", nil); status != 200 {
		t.Fatalf("approve = %d %v", status, out)
	}
	status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/checks/cancel", map[string]any{})
	if status != 200 || out["ci_approval_withdrawn"] != true {
		t.Fatalf("cancel = %d %v; want the approval withdrawn", status, out)
	}
	if ok, _ := l.srv.laneCI.Live(context.Background(), l.rec.ID, "R1", l.c1); ok {
		t.Fatal("the approval still stands after a cancel")
	}
}
