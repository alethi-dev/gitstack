package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

type checksCancelResponse struct {
	ReviewID  string         `json:"review_id"`
	TipSHA    string         `json:"tip_sha"`
	Cancelled []cancelledRun `json:"cancelled"`
}

func postChecksCancel(t *testing.T, f checksLandFixture) (int, checksCancelResponse, landErr) {
	t.Helper()
	res := doAuthPOST(t, f.ts, "/api/v1/repos/tester/demo/reviews/R1/checks/cancel", `{}`, "test-token")
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out checksCancelResponse
	var env struct {
		Error landErr `json:"error"`
	}
	if res.StatusCode == http.StatusOK {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
	} else if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return res.StatusCode, out, env.Error
}

// writeRuns leaves the workflow runs GitHub lists for sha in the local
// provider's actions dir.
func writeRuns(t *testing.T, dir, sha string, runs []githubapp.ActionsRun) {
	t.Helper()
	body, _ := json.Marshal(runs)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "runs-"+sha+".json"), body, 0o644); err != nil {
		t.Fatal(err)
	}
}

// cancelStack is tester/demo with a Buildkite builder, policy.star asking
// for api, and a two-review stack R1 (c1) below R2 (c2) on feat.
func cancelStack(t *testing.T) (c ciTestServer, c1, c2 string) {
	t.Helper()
	c = newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	c.connect(t)
	bare := registeredBare(t, c.srv, "tester", "demo")
	main := commitPolicy(t, bare, commitFile(t, bare, "", "m.txt", "m\n"), star(`check("api")`))
	mustUpdateRef(t, bare, "refs/heads/main", main)
	c1 = commitFile(t, bare, main, "a.txt", "a\n")
	c2 = commitFile(t, bare, c1, "b.txt", "b\n")
	for _, r := range []*store.Review{
		openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, main, c1),
		openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, c1, c2),
	} {
		r.Repo, r.Patchsets[0].Num = "tester/demo", 1
		if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
			t.Fatal(err)
		}
	}
	mustUpdateRef(t, bare, "refs/heads/feat", c2)
	writeServerManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: c2,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}, {ReviewID: "R2", TipSHA: c2}}})
	storetest.RecordManifest(t, bare, "feat")
	return c, c1, c2
}

// Cancel stops every live check request that tests the review, whatever
// its builder (Buildkite here), through CancelChecks: the review's own
// per-review requests, and the stack's batch requests at or above it. A
// batch below the review, and another review's own request, are left
// alone. The builder is asked to cancel each build it started; the review
// stops offering Cancel once nothing testing it is left.
func TestReviewsChecksCancelCancelsTheRequests(t *testing.T) {
	t.Parallel()
	c, c1, c2 := cancelStack(t)
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	builders, err := c.srv.integrations.Builders(ctx, rec.ID)
	if err != nil || len(builders) != 1 {
		t.Fatalf("builders = %+v %v", builders, err)
	}
	ask := func(target connect.Target) cirequests.CheckRequest {
		t.Helper()
		target.Stack = "feat"
		r, err := c.srv.RequestChecks(ctx, rec, builders[0].ID, target, []connect.CheckSpec{{Name: "api"}})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	batchTop := ask(connect.Target{Kind: connect.TargetBatch, SHA: c2})
	batchLow := ask(connect.Target{Kind: connect.TargetBatch, SHA: c1})
	ownR2 := ask(connect.Target{Kind: connect.TargetReview, Review: "R2", Base: c1, SHA: c2})
	ownR1 := ask(connect.Target{Kind: connect.TargetReview, Review: "R1", Base: c1, SHA: c1})
	c.srv.deliverCIRequests(ctx)
	if n := len(c.fake.Builds()); n != 4 {
		t.Fatalf("builds = %d; want 4", n)
	}
	caps := func(id string) map[string]any {
		t.Helper()
		_, out := c.do(t, "GET", "test-token", "/api/v1/repos/tester/demo/reviews/"+id, nil)
		got, _ := out["capabilities"].(map[string]any)
		return got
	}
	if got := caps("R2"); got["can_cancel_checks"] != true {
		t.Fatalf("R2 before the cancel = %v; want can_cancel_checks", got)
	}

	status, out := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R2/checks/cancel", map[string]any{})
	cancelled, _ := out["cancelled"].([]any)
	if status != 200 || out["tip_sha"] != c2 || len(cancelled) != 2 {
		t.Fatalf("cancel R2 = %d %v; want its own request and the batch on its tip", status, out)
	}
	for _, e := range cancelled {
		if m, _ := e.(map[string]any); m["kind"] != "buildkite" || m["status"] != "running" || m["external_id"] == "" {
			t.Errorf("cancelled = %v; want a running Buildkite build", e)
		}
	}
	for id, want := range map[string]bool{batchTop.ID: true, ownR2.ID: true, batchLow.ID: false, ownR1.ID: false} {
		if r, _, _ := c.srv.ciRequests.GetCheckRequest(ctx, id); r.Cancelled() != want {
			t.Errorf("request %s (%s %s) cancelled = %v; want %v", id, r.Target, r.SHA, r.Cancelled(), want)
		}
	}
	c.srv.deliverCIRequests(ctx)
	stopped := 0
	for _, b := range c.fake.Builds() {
		if b.State == "canceled" || b.State == "canceling" {
			stopped++
		}
	}
	if stopped != 2 {
		t.Fatalf("builds stopped = %d; want 2 (calls %v)", stopped, c.fake.Calls())
	}
	if got := caps("R2"); got["can_cancel_checks"] != nil {
		t.Fatalf("R2 after the cancel = %v; want no can_cancel_checks", got)
	}

	// R1's cancel finds its own request and the batch below R2.
	status, out = c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/checks/cancel", map[string]any{})
	if cancelled, _ := out["cancelled"].([]any); status != 200 || len(cancelled) != 2 {
		t.Fatalf("cancel R1 = %d %v; want two", status, out)
	}
	// Nothing left: an empty list.
	status, out = c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/checks/cancel", map[string]any{})
	if cancelled, ok := out["cancelled"].([]any); status != 200 || !ok || len(cancelled) != 0 {
		t.Fatalf("cancel with nothing running = %d %v; want an empty list", status, out)
	}
}

// A request never sent is dropped by the cancel, with no call to the
// builder.
func TestReviewsChecksCancelDropsAnUnsentRequest(t *testing.T) {
	t.Parallel()
	c, _, c2 := cancelStack(t)
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	builders, _ := c.srv.integrations.Builders(ctx, rec.ID)
	if _, err := c.srv.RequestChecks(ctx, rec, builders[0].ID, connect.Target{Kind: connect.TargetBatch, SHA: c2, Stack: "feat"},
		[]connect.CheckSpec{{Name: "api"}}); err != nil {
		t.Fatal(err)
	}
	status, out := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R2/checks/cancel", map[string]any{})
	cancelled, _ := out["cancelled"].([]any)
	if m, _ := cancelled[0].(map[string]any); status != 200 || len(cancelled) != 1 || m["status"] != "queued" {
		t.Fatalf("cancel = %d %v; want the queued request dropped", status, out)
	}
	c.srv.deliverCIRequests(ctx)
	if n := len(c.fake.Builds()); n != 0 {
		t.Fatalf("builds = %d; a cancelled request was sent", n)
	}
}

func TestReviewsChecksCancelRefusals(t *testing.T) {
	t.Parallel()
	f := seedChecksLand(t, ciCheckPolicy)
	if status, _, e := postChecksCancel(t, f); status != http.StatusConflict || e.Code != "ci_unavailable" {
		t.Fatalf("no builder = %d %+v; want 409 ci_unavailable", status, e)
	}
}
