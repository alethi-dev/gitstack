package httpapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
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
