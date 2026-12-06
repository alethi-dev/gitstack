package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func ciRefTip(t *testing.T, bare, reviewID string) string {
	t.Helper()
	reqs, err := storetest.CIRequests(t.Context(), bare)
	if err != nil {
		t.Fatal(err)
	}
	return reqs[reviewID]
}

// gs review ci on a member's review is Run checks: a draft is refused
// not_ready and asks for nothing; once ready the planner asks the builder
// for what policy.star wants and the answer names it; asking again asks
// for nothing new.
func TestReviewsCIRunsChecksThroughThePlanner(t *testing.T) {
	t.Parallel()
	c, builder, _, c2 := plannerStack(t)
	status, out := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R2/ci", map[string]any{})
	if status != 409 || outErrCode(out) != "not_ready" {
		t.Fatalf("ci on a draft = %d %v; want 409 not_ready", status, out)
	}
	if got := liveRequests(t, c); len(got) != 0 {
		t.Fatalf("a draft's ci asked for %+v", got)
	}
	if status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R2/ready", map[string]any{"ready": true}); status != http.StatusOK {
		t.Fatalf("ready = %d %v", status, got)
	}
	status, out = c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R2/ci", map[string]any{})
	names, _ := out["checks"].([]any)
	if status != 200 || out["tip_sha"] != c2 || out["already_requested"] != false || len(names) != 1 || names[0] != "lint" {
		t.Fatalf("ci = %d %v; want lint asked for at %s", status, out, c2)
	}
	if r, ok := liveRequests(t, c)[c2]; !ok || r.IntegrationID != builder {
		t.Fatalf("requests = %+v; want lint asked of the builder on %s", liveRequests(t, c), c2)
	}
	status, out = c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R2/ci", map[string]any{})
	if status != 200 || out["already_requested"] != true {
		t.Fatalf("ci again = %d %v; want already_requested", status, out)
	}
}

func TestReviewsCIRefusals(t *testing.T) {
	t.Parallel()
	c, _, _, _ := plannerStack(t)
	if status, out := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R9/ci", map[string]any{}); status != 404 {
		t.Fatalf("unknown review = %d %v; want 404", status, out)
	}
	bare := registeredBare(t, c.srv, "tester", "demo")
	if err := storetest.Mutate(t.Context(), bare, "R1", func(r *store.Review) error {
		r.Status = store.StatusAbandoned
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if status, out := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/ci", map[string]any{}); status != 409 || outErrCode(out) != "not_open" {
		t.Fatalf("abandoned = %d %v; want 409 not_open", status, out)
	}

	// No builder: nothing to ask.
	n := newCITestServer(t)
	nbare := registeredBare(t, n.srv, "tester", "demo")
	seedAbandonStack(t, n.srv, nbare)
	if status, out := n.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/ci", map[string]any{}); status != 409 || outErrCode(out) != "ci_unavailable" {
		t.Fatalf("no builder = %d %v; want 409 ci_unavailable", status, out)
	}
}

// Running CI needs write access: a reader of a public repo is refused.
func TestReviewsCIRequiresWrite(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	seedAbandonStack(t, srv, bare)
	installTestMirror(t, srv, "tester", "demo")
	if err := srv.repos.SetVisibility(context.Background(), "tester", "demo", registry.VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	eve := eveUser()
	if err := srv.users.Add(context.Background(), eve); err != nil {
		t.Fatal(err)
	}
	devID, _ := ulid.New()
	if err := srv.devices.Create(context.Background(), devices.Device{ULID: devID, UserULID: eve.ULID, Name: "eve-device",
		TokenHash: auth.HashToken(eveToken), CreatedAt: eve.CreatedAt}); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/repos/tester/demo/reviews/R1/ci", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+eveToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("reader status = %d; want 403", res.StatusCode)
	}
	if got := ciRefTip(t, bare, "R1"); got != "" {
		t.Errorf("reader created a CI request at %s", got)
	}
}

type landTargetCI struct {
	ReviewID      string  `json:"review_id"`
	LandBlockedBy *string `json:"land_blocked_by"`
	CanRunCI      bool    `json:"can_run_ci"`
	CIRequested   bool    `json:"ci_requested"`
}

func getLandTargets(t *testing.T, url string) (map[string]landTargetCI, string) {
	t.Helper()
	res := authedGet(t, url)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("GET %s = %d %s", url, res.StatusCode, raw)
	}
	var out struct {
		Capabilities struct {
			LandTargets []landTargetCI `json:"land_targets"`
		} `json:"capabilities"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	byID := map[string]landTargetCI{}
	for _, lt := range out.Capabilities.LandTargets {
		byID[lt.ReviewID] = lt
	}
	return byID, res.Header.Get("ETag")
}

// The review aggregate's land targets say which untested lower prefix can
// run CI; the branch head never offers it.
func TestReviewAggregateLandTargetsReportCI(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitChecksPolicy(t, bare, commitFile(t, bare, "", "m.txt", "m\n"), `["build"]`)
	mustUpdateRef(t, bare, "refs/heads/main", base)
	c1 := commitFile(t, bare, base, "a.txt", "a\n")
	c2 := commitFile(t, bare, c1, "b.txt", "b\n")
	for _, r := range []*store.Review{
		openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, c1),
		openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, c1, c2),
	} {
		if _, err := storetest.SaveReview(t.Context(), bare, r, ""); err != nil {
			t.Fatal(err)
		}
	}
	mustUpdateRef(t, bare, "refs/heads/feat", c2)
	writeServerManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: c2,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}, {ReviewID: "R2", TipSHA: c2}}})
	target, _ := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)

	url := ts.URL + "/api/v1/repos/tester/demo/reviews/R2"
	targets, _ := getLandTargets(t, url)
	r1, r2 := targets["R1"], targets["R2"]
	if r1.LandBlockedBy == nil || *r1.LandBlockedBy != "checks_missing" || !r1.CanRunCI || r1.CIRequested {
		t.Fatalf("R1 target = %+v; want checks_missing with can_run_ci", r1)
	}
	if r2.CanRunCI {
		t.Fatalf("R2 target = %+v; the branch head must not offer Run CI", r2)
	}

}

// A stack operation retires its stale CI requests by the time it returns
// (here, with no mirror, by dropping them). The app's sweep runs inside the
// operation's callback and reads through the operation's lent handle; a
// second handle opened there would fail the package (reviewdbtest's
// nesting check). gitcallbacks' TestStackMovedSweepsBeforeItReturns pins
// that the sweep runs on the operation's goroutine.
func TestStackOperationRetiresCIRequestBeforeItReturns(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, c1, _ := seedAbandonStack(t, srv, bare)
	if err := storetest.SetCIRequest(t.Context(), bare, "R1", c1); err != nil {
		t.Fatal(err)
	}

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/abandon", `{"reason":"not needed"}`)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("abandon = %d %s", res.StatusCode, raw)
	}
	if got := ciRefTip(t, bare, "R1"); got != "" {
		t.Errorf("R1's CI request at %s outlived the abandon that retired it", got)
	}
}

// The review bar learns a writer's land starts a lane's checks
// (lane_starts_ci) while the lane's required checks have not run, and no
// land target of a lane offers the plain CI run gs review ci refuses.
// Someone who cannot write, or a lane whose CI was already requested,
// gets neither.
func TestLaneStartsCICapability(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	installTestMirror(t, srv, "tester", "demo")
	rec, _ := srv.repos.Get(t.Context(), "tester", "demo")
	missing := "checks_missing"
	view := func(branch, caller string, requested bool) aggregate.Capabilities {
		t.Helper()
		agg := &aggregate.Aggregate{ReviewID: "R1", BranchName: branch, Status: store.StatusOpen,
			Capabilities: aggregate.Capabilities{CanSetAutomerge: true, LandTargets: []aggregate.LandTarget{
				{ReviewID: "R1", LandBlockedBy: &missing, CanRunCI: true, CIRequested: requested}}}}
		var key strings.Builder
		if err := srv.decorateLane(t.Context(), rec, agg, srv.viewerOf(t.Context(), rec, caller), &key); err != nil {
			t.Fatal(err)
		}
		return agg.Capabilities
	}
	lane := "@01HPABCDEFGHJKMNPQRSTVWXYZ/feat"
	if c := view(lane, rec.OwnerULID, false); !c.LaneStartsCI || c.LandTargets[0].CanRunCI || c.CanSetAutomerge {
		t.Errorf("writer on a lane with missing checks = %+v; want lane_starts_ci, no plain CI run and no auto-merge", c)
	}
	if c := view(lane, rec.OwnerULID, true); c.LaneStartsCI {
		t.Errorf("writer on a lane whose CI was requested = %+v; want no lane_starts_ci", c)
	}
	if c := view(lane, "", false); c.LaneStartsCI {
		t.Errorf("anonymous viewer on a lane = %+v; want no lane_starts_ci", c)
	}
	if c := view("feat", rec.OwnerULID, false); c.LaneStartsCI || !c.LandTargets[0].CanRunCI || !c.CanSetAutomerge {
		t.Errorf("writer on an owner stack = %+v; want its plain CI run and auto-merge kept", c)
	}
}
