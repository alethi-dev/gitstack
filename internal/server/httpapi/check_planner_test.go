package httpapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// plannerStack is tester/demo with a webhook builder and policy.star
// asking for lint on every review, and a two-review stack R1, R2 on feat,
// both drafts.
func plannerStack(t *testing.T) (ciTestServer, string, string, string) {
	t.Helper()
	c := newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	builder, _ := webhookBuilder(t, c, "gha")
	bare := registeredBare(t, c.srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	main := commitPolicy(t, bare, base, star(`check("lint")`))
	mustUpdateRef(t, bare, "refs/heads/main", main)
	c1 := commitFile(t, bare, main, "a.txt", "a\n")
	c2 := commitFile(t, bare, c1, "b.txt", "b\n")
	for i, r := range []*store.Review{
		openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, main, c1),
		openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, c1, c2),
	} {
		r.Repo = "tester/demo"
		r.Patchsets[0].Num = 1
		if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
			t.Fatalf("seed R%d: %v", i+1, err)
		}
	}
	mustUpdateRef(t, bare, "refs/heads/feat", c2)
	writeServerManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: c2,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}, {ReviewID: "R2", TipSHA: c2}}})
	storetest.RecordManifest(t, bare, "feat")
	return c, builder, c1, c2
}

// liveRequests are feat's check requests that were not cancelled, by tip.
func liveRequests(t *testing.T, c ciTestServer) map[string]cirequests.CheckRequest {
	t.Helper()
	rec, _ := c.srv.repos.Get(context.Background(), "tester", "demo")
	reqs, err := c.srv.ciRequests.CheckRequestsForStack(context.Background(), rec.ID, "feat", 50)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]cirequests.CheckRequest{}
	for _, r := range reqs {
		out[r.SHA] = r
	}
	return out
}

// The planner over a real stack: drafts ask for nothing; marking the stack
// ready asks the builder for lint once on the line's tip; moving the line
// down asks on the new tip and, within the undo window, cancels nothing;
// once the window passes the old tip's request is cancelled.
func TestEvaluateStackFollowsTheReadyLine(t *testing.T) {
	t.Parallel()
	c, builder, c1, c2 := plannerStack(t)
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	now := time.Now()
	c.srv.planNow = func() time.Time { return now }
	evaluate := func() time.Time {
		t.Helper()
		next, err := c.srv.EvaluateStack(ctx, rec, "feat")
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	ready := func(id string, on bool) {
		t.Helper()
		if status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/"+id+"/ready", map[string]any{"ready": on}); status != http.StatusOK {
			t.Fatalf("ready %s %v = %d %v", id, on, status, got)
		}
	}

	evaluate()
	if got := liveRequests(t, c); len(got) != 0 {
		t.Fatalf("drafts asked for %+v", got)
	}

	ready("R2", true)
	evaluate()
	evaluate()
	got := liveRequests(t, c)
	top, ok := got[c2]
	if len(got) != 1 || !ok || top.IntegrationID != builder || top.Target != connect.TargetBatch || top.Stack != "feat" ||
		len(top.Checks) != 1 || top.Checks[0].Name != "lint" {
		t.Fatalf("after ready = %+v; want one batch request for lint on R2's tip", got)
	}

	ready("R2", false)
	next := evaluate()
	got = liveRequests(t, c)
	if _, ok := got[c1]; !ok || len(got) != 2 {
		t.Fatalf("after the line moved down = %+v; want R1's tip asked and R2's kept", got)
	}
	if next.IsZero() || next.Before(now) {
		t.Fatalf("next run = %v; want one at the end of the undo window", next)
	}

	now = now.Add(store.ReadyUndoWindow + time.Minute)
	evaluate()
	got = liveRequests(t, c)
	if _, ok := got[c2]; ok || len(got) != 1 {
		t.Fatalf("after the undo window = %+v; want R2's tip cancelled", got)
	}
	if r, ok, _ := c.srv.ciRequests.GetCheckRequest(ctx, top.ID); !ok || !r.Cancelled() {
		t.Fatalf("R2's request = %+v; want cancelled", r)
	}
}

// A per-review request names its range's start: for the bottom review,
// whose patchset records no base, the merge-base with the stack's base
// branch, the base its diff resolves, never "". The stack here sits on
// release, which is ahead of the default branch, so the default branch's
// merge-base would be the wrong one.
func TestPlannerSendsTheBottomReviewsDiffBase(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	webhookBuilder(t, c, "gha")
	bare := registeredBare(t, c.srv, "tester", "demo")
	ctx := context.Background()
	base := commitFile(t, bare, "", "m.txt", "m\n")
	main := commitPolicy(t, bare, base, star(`check("lint", per = "review")`))
	mustUpdateRef(t, bare, "refs/heads/main", main)
	release := commitFile(t, bare, main, "r.txt", "release\n")
	mustUpdateRef(t, bare, "refs/heads/release", release)
	c1 := commitFile(t, bare, release, "a.txt", "a\n")
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, "", c1)
	r1.Repo, r1.BaseBranch, r1.Patchsets[0].Num = "tester/demo", "release", 1
	if _, err := storetest.SaveReview(ctx, bare, r1, ""); err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, bare, "refs/heads/feat", c1)
	writeServerManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: c1, Base: "release",
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}}})
	storetest.RecordManifest(t, bare, "feat")
	if status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/ready", map[string]any{"ready": true}); status != http.StatusOK {
		t.Fatalf("ready = %d %v", status, got)
	}
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	if _, err := c.srv.EvaluateStack(ctx, rec, "feat"); err != nil {
		t.Fatal(err)
	}
	diff, err := c.srv.diffs.FileList(ctx, rec.RepoID(), gitserver.DiffRange{Tip: c1, BaseBranch: "release"})
	if err != nil {
		t.Fatal(err)
	}
	got := liveRequests(t, c)[c1]
	if got.Target != connect.TargetReview || got.Base == "" || got.Base != diff.Base || got.Base != release {
		t.Fatalf("R1's request = %+v; want base %s, its diff's", got, diff.Base)
	}
}

// A request whose send failed for good asked the builder nothing: the
// next evaluation sends its checks again, and the gate reads the failed
// one as errored meanwhile, never pending until its deadline.
func TestEvaluateStackResendsAFailedRequest(t *testing.T) {
	t.Parallel()
	c, _, _, c2 := plannerStack(t)
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	if status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R2/ready", map[string]any{"ready": true}); status != http.StatusOK {
		t.Fatalf("ready = %d %v", status, got)
	}
	if _, err := c.srv.EvaluateStack(ctx, rec, "feat"); err != nil {
		t.Fatal(err)
	}
	first := liveRequests(t, c)[c2]
	if first.ID == "" {
		t.Fatal("ready asked for nothing")
	}
	if _, err := c.db.ExecContext(ctx, `UPDATE check_requests SET state = 'failed' WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}
	wireRequested(c.srv, c.db)
	policy := checkpolicy.Policy{Enabled: true, Required: []string{"lint"}, Specs: []checkpolicy.Spec{{Name: "lint"}}}
	br, err := c.srv.requestedFor(ctx, rec, []string{c2}, policy)
	if err != nil {
		t.Fatal(err)
	}
	if got := checkpolicy.EvaluateRequested(policy, br, c2); got.State != checkpolicy.StateFailure || len(got.Errored) != 1 {
		t.Fatalf("the gate on a failed send = %+v; want lint errored", got)
	}

	if _, err := c.srv.EvaluateStack(ctx, rec, "feat"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.srv.EvaluateStack(ctx, rec, "feat"); err != nil {
		t.Fatal(err)
	}
	reqs, err := c.srv.ciRequests.CheckRequestsForStack(ctx, rec.ID, "feat", 50)
	if err != nil {
		t.Fatal(err)
	}
	var fresh []cirequests.CheckRequest
	for _, r := range reqs {
		if r.ID != first.ID && r.SHA == c2 && r.State != cirequests.StateFailed && len(r.Checks) == 1 && r.Checks[0].Name == "lint" {
			fresh = append(fresh, r)
		}
	}
	if len(reqs) != 2 || len(fresh) != 1 {
		t.Fatalf("requests after the failed send = %+v; want it and one new request for lint on R2's tip", reqs)
	}
}

// A plan is made from the stack as it stands once the planner holds the
// stack's lock, which every server shares: an evaluation that waits on
// another holder (a plan on another server) reads the stack after that
// holder is done, so the line moved meanwhile is what it plans for, and
// nothing a newer read asked for is cancelled.
func TestEvaluateStackPlansWhatItReadsUnderTheLock(t *testing.T) {
	t.Parallel()
	c, _, c1, c2 := plannerStack(t)
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	now := time.Now()
	c.srv.planNow = func() time.Time { return now }
	ready := func(id string, on bool) {
		t.Helper()
		if status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/"+id+"/ready", map[string]any{"ready": on}); status != http.StatusOK {
			t.Fatalf("ready %s %v = %d %v", id, on, status, got)
		}
	}
	ready("R1", true)

	unlock, err := c.srv.ciRequests.LockStack(ctx, rec.ID, "feat")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := c.srv.EvaluateStack(ctx, rec, "feat")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the evaluation planned while another held the stack: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	ready("R2", true)
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := liveRequests(t, c)
	if _, ok := got[c2]; !ok || len(got) != 1 {
		t.Fatalf("requests = %+v; want lint on R2's tip, the line read under the lock, and nothing on R1's (%s)", got, c1)
	}
}

// A ready review that adds the repo's first policy.star, on a base with
// none, has the checks its script asks for requested as advisory
// (decision 17), and its page lists them as advisory, never required.
func TestFirstPolicyStarGetsAdvisoryChecks(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	builder, _ := webhookBuilder(t, c, "gha")
	bare := registeredBare(t, c.srv, "tester", "demo")
	ctx := context.Background()
	main := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", main)
	c1 := commitPolicy(t, bare, main, star(`check("lint")`))
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, main, c1)
	r1.Repo, r1.Patchsets[0].Num = "tester/demo", 1
	if _, err := storetest.SaveReview(ctx, bare, r1, ""); err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, bare, "refs/heads/feat", c1)
	writeServerManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: c1, Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}}})
	storetest.RecordManifest(t, bare, "feat")
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")

	if _, err := c.srv.EvaluateStack(ctx, rec, "feat"); err != nil {
		t.Fatal(err)
	}
	if got := liveRequests(t, c); len(got) != 0 {
		t.Fatalf("a draft asked for %+v", got)
	}
	if status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/ready", map[string]any{"ready": true}); status != http.StatusOK {
		t.Fatalf("ready = %d %v", status, got)
	}
	if _, err := c.srv.EvaluateStack(ctx, rec, "feat"); err != nil {
		t.Fatal(err)
	}
	got := liveRequests(t, c)
	lint, ok := got[c1]
	if len(got) != 1 || !ok || lint.IntegrationID != builder || lint.Target != connect.TargetBatch || len(lint.Checks) != 1 || lint.Checks[0].Name != "lint" {
		t.Fatalf("requests = %+v; want lint asked as advisory on R1's tip", got)
	}

	wireRequested(c.srv, c.db)
	status, agg := c.do(t, "GET", "test-token", "/api/v1/repos/tester/demo/reviews/R1", nil)
	if status != http.StatusOK {
		t.Fatalf("review = %d %v", status, agg)
	}
	cs, _ := agg["checks"].(map[string]any)
	advisory, _ := cs["advisory"].([]any)
	required, _ := cs["required"].([]any)
	if len(advisory) != 1 || advisory[0].(map[string]any)["name"] != "lint" || len(required) != 0 {
		t.Fatalf("checks = %v; want lint advisory and nothing required", cs)
	}
}

// GET /commits/{sha}/checks on an open review's tip reads the checks a
// land through the review needs, as its review page does: lint is
// required on R1's and R2's tips, missing until the stack is ready, then
// pending on R2's tip once the planner asks the builder for it. A commit
// no land or open review brought in has none.
func TestCommitChecksOpenReviewTip(t *testing.T) {
	t.Parallel()
	c, _, c1, c2 := plannerStack(t)
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	checksOf := func(sha string) (string, []any) {
		t.Helper()
		status, got := c.do(t, "GET", "test-token", "/api/v1/repos/tester/demo/commits/"+sha+"/checks", nil)
		if status != http.StatusOK {
			t.Fatalf("checks of %s = %d %v", sha, status, got)
		}
		required, _ := got["required"].([]any)
		state, _ := got["state"].(string)
		return state, required
	}
	requiredLint := func(sha, wantState, wantRow string) {
		t.Helper()
		state, required := checksOf(sha)
		var row map[string]any
		if len(required) == 1 {
			row, _ = required[0].(map[string]any)
		}
		if state != wantState || row == nil || row["name"] != "lint" || row["state"] != wantRow {
			t.Errorf("checks of %s = %s %v; want %s with lint %s", sha, state, required, wantState, wantRow)
		}
	}

	requiredLint(c1, "missing", "missing")
	requiredLint(c2, "missing", "missing")

	if status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R2/ready", map[string]any{"ready": true}); status != http.StatusOK {
		t.Fatalf("ready R2 = %d %v", status, got)
	}
	if _, err := c.srv.EvaluateStack(ctx, rec, "feat"); err != nil {
		t.Fatal(err)
	}
	requiredLint(c2, "pending", "running")

	main := mustRevParse(t, registeredBare(t, c.srv, "tester", "demo"), "refs/heads/main")
	if state, required := checksOf(main); state != "disabled" || len(required) != 0 {
		t.Errorf("checks of main = %s %v; want disabled, nothing required", state, required)
	}
}
