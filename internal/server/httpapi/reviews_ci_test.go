package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

type ciResponse struct {
	ReviewID         string         `json:"review_id"`
	TipSHA           string         `json:"tip_sha"`
	CIBranch         string         `json:"ci_branch"`
	AlreadyRequested bool           `json:"already_requested"`
	GitHubMirror     map[string]any `json:"github_mirror"`
}

func postCI(t *testing.T, url string) (int, ciResponse, string) {
	t.Helper()
	res := authedPost(t, url, `{}`)
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out ciResponse
	if res.StatusCode == 200 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
	}
	return res.StatusCode, out, string(raw)
}

func ciRefTip(t *testing.T, bare, reviewID string) string {
	t.Helper()
	reqs, err := storetest.CIRequests(t.Context(), bare)
	if err != nil {
		t.Fatal(err)
	}
	return reqs[reviewID]
}

// A CI request pushes the review's latest tip to gitstack/ci/<id> on the
// mirror, records the request on the forge (never as a branch there),
// and re-requesting the same tip is a no-op success.
func TestReviewsCIPushesTipAndIsIdempotent(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, c1, c2 := seedAbandonStack(t, srv, bare)
	target, _ := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)

	url := ts.URL + "/api/v1/repos/tester/demo/reviews/R1/ci"
	status, out, raw := postCI(t, url)
	if status != 200 {
		t.Fatalf("status %d: %s", status, raw)
	}
	if out.TipSHA != c1 || out.CIBranch != "gitstack/ci/R1" || out.AlreadyRequested {
		t.Fatalf("response = %+v; want tip %s on gitstack/ci/R1, not already requested", out, c1)
	}
	if out.GitHubMirror["state"] != "ok" {
		t.Errorf("github_mirror = %v; want ok", out.GitHubMirror)
	}
	waitMirrorRef(t, target, "refs/heads/gitstack/ci/R1", c1)
	if got := ciRefTip(t, bare, "R1"); got != c1 {
		t.Errorf("forge request ref = %q; want %s", got, c1)
	}
	if heads, _ := newGitCmd(bare, "for-each-ref", "refs/heads/gitstack/").Output(); len(heads) != 0 {
		t.Errorf("CI request created a forge branch: %s", heads)
	}
	rows, err := srv.repos.ListGitHubMirrorRefStatus(context.Background(), "tester", "demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if githubapp.IsCIRef(r.Ref) {
			t.Errorf("CI branch has a mirror status row: %+v", r)
		}
	}

	// The run the push starts is reported as started on R1's tip until
	// GitHub reports.
	rec, _ := srv.repos.Get(context.Background(), "tester", "demo")
	pushedAt, started := srv.checksStartedOn(rec, c1)
	if !started {
		t.Errorf("checksStartedOn(%s) = not started after the CI push", c1)
	}

	status, out, raw = postCI(t, url)
	if status != 200 || !out.AlreadyRequested || out.TipSHA != c1 {
		t.Fatalf("re-request = %d %+v (%s); want 200 already_requested at %s", status, out, raw, c1)
	}
	if at, _ := srv.checksStartedOn(rec, c1); !at.Equal(pushedAt) {
		t.Errorf("a re-request, which starts nothing, moved the start from %v to %v", pushedAt, at)
	}
	if got := ciRefTip(t, bare, "R1"); got != c1 {
		t.Errorf("forge request ref after re-request = %q; want %s", got, c1)
	}
}

// A new patchset's tip replaces the earlier request on the same CI branch.
func TestReviewsCINewTipReplacesBranch(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	baseSHA, c1, c2 := seedAbandonStack(t, srv, bare)
	target, _ := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)

	url := ts.URL + "/api/v1/repos/tester/demo/reviews/R1/ci"
	if status, _, raw := postCI(t, url); status != 200 {
		t.Fatalf("status %d: %s", status, raw)
	}
	waitMirrorRef(t, target, "refs/heads/gitstack/ci/R1", c1)

	c1b := commitFile(t, bare, baseSHA, "a2.txt", "revised\n")
	rev, meta, err := storetest.LoadReview(t.Context(), bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	rev.Patchsets = append(rev.Patchsets, store.Patchset{Num: 2, Kind: "revised", BaseSHA: baseSHA, TipSHA: c1b})
	if _, err := storetest.SaveReview(t.Context(), bare, rev, meta); err != nil {
		t.Fatal(err)
	}

	status, out, raw := postCI(t, url)
	if status != 200 || out.AlreadyRequested || out.TipSHA != c1b {
		t.Fatalf("new-tip request = %d %+v (%s); want a fresh request at %s", status, out, raw, c1b)
	}
	waitMirrorRef(t, target, "refs/heads/gitstack/ci/R1", c1b)
	if got := ciRefTip(t, bare, "R1"); got != c1b {
		t.Errorf("forge request ref = %q; want %s", got, c1b)
	}
}

func TestReviewsCIRefusals(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, _, c2 := seedAbandonStack(t, srv, bare)
	base := ts.URL + "/api/v1/repos/tester/demo/reviews/"

	// No GitHub mirror: nothing to run CI on.
	status, _, raw := postCI(t, base+"R1/ci")
	if status != 409 || !strings.Contains(raw, "ci_unavailable") {
		t.Fatalf("unmirrored = %d %s; want 409 ci_unavailable", status, raw)
	}

	target, provider := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)

	// The top review is the branch head: CI already runs on it.
	status, _, raw = postCI(t, base+"R2/ci")
	if status != 409 || !strings.Contains(raw, "ci_branch_head") {
		t.Fatalf("branch head = %d %s; want 409 ci_branch_head", status, raw)
	}
	status, _, raw = postCI(t, base+"R9/ci")
	if status != 404 {
		t.Fatalf("unknown review = %d %s; want 404", status, raw)
	}
	rev, meta, err := storetest.LoadReview(t.Context(), bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	rev.Status = store.StatusAbandoned
	if _, err := storetest.SaveReview(t.Context(), bare, rev, meta); err != nil {
		t.Fatal(err)
	}
	status, _, raw = postCI(t, base+"R1/ci")
	if status != 409 || !strings.Contains(raw, "not_open") {
		t.Fatalf("abandoned = %d %s; want 409 not_open", status, raw)
	}
	mirrorBarrier(t, srv, "tester", "demo", "refs/heads/barrier", c2)
	if got := provider.calls.Load(); got != 1 {
		t.Errorf("mirror pushes = %d; want 1 (the barrier; refusals push nothing)", got)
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

// A checks_missing refusal whose boundary is not the branch head gains
// ci_runnable (and ci_requested once that tip was requested), pointing the
// lander at gs review ci instead of an endless wait.
func TestDecorateCIRunnable(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, _, c2 := seedAbandonStack(t, srv, bare)
	target, _ := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)
	rec, _ := srv.repos.Get(context.Background(), "tester", "demo")
	r1, _, err := storetest.LoadReview(t.Context(), bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	r2, _, err := storetest.LoadReview(t.Context(), bare, "R2")
	if err != nil {
		t.Fatal(err)
	}

	lower := checksMissingErr()
	srv.decorateCIRunnable(rec, branchTip(t, bare, "feat"), ciRefTip(t, bare, "R1"), nil, &landing.Plan{Landing: []*store.Review{r1}}, lower)
	if lower.Details["ci_runnable"] != true || lower.Details["ci_requested"] != nil {
		t.Fatalf("details = %+v; want ci_runnable without ci_requested", lower.Details)
	}
	if action, _ := lower.Details["required_action"].(string); !strings.Contains(action, "gs review ci R1") {
		t.Errorf("required_action = %q; want it to name gs review ci R1", action)
	}

	if status, _, raw := postCI(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/ci"); status != 200 {
		t.Fatalf("ci request = %d %s", status, raw)
	}
	requested := checksMissingErr()
	srv.decorateCIRunnable(rec, branchTip(t, bare, "feat"), ciRefTip(t, bare, "R1"), nil, &landing.Plan{Landing: []*store.Review{r1}}, requested)
	if requested.Details["ci_requested"] != true {
		t.Fatalf("details = %+v; want ci_requested after the request", requested.Details)
	}

	// The branch head gets CI on every push: nothing to add.
	head := checksMissingErr()
	srv.decorateCIRunnable(rec, branchTip(t, bare, "feat"), ciRefTip(t, bare, "R1"), nil, &landing.Plan{Landing: []*store.Review{r1, r2}}, head)
	if _, ok := head.Details["ci_runnable"]; ok {
		t.Fatalf("details = %+v; the branch head must not be flagged", head.Details)
	}

	// A mirror_stale remedy keeps its required_action.
	stale := checksMissingErr()
	stale.Details["mirror_stale"] = true
	stale.Details["required_action"] = "run gs repo resync-github"
	srv.decorateCIRunnable(rec, branchTip(t, bare, "feat"), ciRefTip(t, bare, "R1"), nil, &landing.Plan{Landing: []*store.Review{r1}}, stale)
	if stale.Details["required_action"] != "run gs repo resync-github" || stale.Details["ci_runnable"] != true {
		t.Fatalf("details = %+v; want resync advice kept alongside ci_runnable", stale.Details)
	}
}

// waitNoCIRequest polls until reviewID's CI request is gone from the repo
// at bare: CI branch deletions and the request drops that follow them run
// on the mirror queue.
func waitNoCIRequest(t *testing.T, bare, reviewID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ciRefTip(t, bare, reviewID) == "" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s's CI request still recorded in %s", reviewID, bare)
}

// waitNoRef polls until ref is gone from bare: CI branch deletions and the
// request drops that follow them run on the mirror queue.
func waitNoRef(t *testing.T, bare, ref string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		out, err := newGitCmd(bare, "for-each-ref", ref).Output()
		if err == nil && strings.TrimSpace(string(out)) == "" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s still present in %s", ref, bare)
}

// Landing a review retires its CI request: the GitHub branch is deleted and
// the forge ref dropped once that deletion succeeds.
func TestReviewsCILandRetiresRequest(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, c1, c2 := seedLandStack(t, bare)
	target, _ := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)
	if status, _, raw := postCI(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/ci"); status != 200 {
		t.Fatalf("ci request = %d %s", status, raw)
	}
	waitMirrorRef(t, target, "refs/heads/gitstack/ci/R1", c1)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("land = %d %s", res.StatusCode, raw)
	}
	waitNoRef(t, target, "refs/heads/gitstack/ci/R1")
	waitNoCIRequest(t, bare, "R1")
}

// Abandoning a review retires its CI request the same way.
func TestReviewsCIAbandonRetiresRequest(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, c1, c2 := seedAbandonStack(t, srv, bare)
	target, _ := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)
	if status, _, raw := postCI(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/ci"); status != 200 {
		t.Fatalf("ci request = %d %s", status, raw)
	}
	waitMirrorRef(t, target, "refs/heads/gitstack/ci/R1", c1)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/abandon", `{"reason":"not needed"}`)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("abandon = %d %s", res.StatusCode, raw)
	}
	waitNoRef(t, target, "refs/heads/gitstack/ci/R1")
	waitNoCIRequest(t, bare, "R1")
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
// run CI and which already asked, and a request moves the ETag so a
// revalidating page sees it.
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
	targets, before := getLandTargets(t, url)
	r1, r2 := targets["R1"], targets["R2"]
	if r1.LandBlockedBy == nil || *r1.LandBlockedBy != "checks_missing" || !r1.CanRunCI || r1.CIRequested {
		t.Fatalf("R1 target = %+v; want checks_missing with can_run_ci", r1)
	}
	if r2.CanRunCI {
		t.Fatalf("R2 target = %+v; the branch head must not offer Run CI", r2)
	}

	if status, _, raw := postCI(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/ci"); status != 200 {
		t.Fatalf("ci request = %d %s", status, raw)
	}
	targets, after := getLandTargets(t, url)
	if !targets["R1"].CIRequested {
		t.Fatalf("R1 target = %+v; want ci_requested after the request", targets["R1"])
	}
	if before == after {
		t.Fatal("a CI request must move the aggregate ETag")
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

// A writer's land of a contributor's lane takes its code to GitHub: when its required checks have not run, the land pushes the lane
// review's tip to the mirror's CI ref and answers checks_started, so gs
// submit waits and lands once they pass. An owner stack never takes this
// path. (gs review ci on a lane is a writer's approval of its CI:
// lane_ci_approval_test.go.)
func TestLaneLandStartsItsOwnCI(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, c1, _ := seedLandStack(t, bare)
	target, _ := installTestMirror(t, srv, "tester", "demo")
	laneKey := "@01HPABCDEFGHJKMNPQRSTVWXYZ/feat"
	if err := storetest.Mutate(t.Context(), bare, "R1", func(r *store.Review) error {
		r.BranchName = laneKey
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rec, _ := srv.repos.Get(t.Context(), "tester", "demo")
	missing := &gitserver.StackError{Status: 409, Code: "checks_missing",
		Details: map[string]any{"review_id": "R1", "lane": true, "checks": []string{"build"}}}
	lerr := srv.startLaneCI(t.Context(), rec, laneKey, missing)
	if lerr == nil || lerr.Code != "checks_started" || lerr.Details["tip_sha"] != c1 {
		t.Fatalf("lane land with missing checks = %+v; want checks_started at %s", lerr, c1)
	}
	waitMirrorRef(t, target, "refs/heads/gitstack/ci/R1", c1)
	if got := ciRefTip(t, bare, "R1"); got != c1 {
		t.Errorf("CI request = %q; want %s", got, c1)
	}
	if lerr := srv.startLaneCI(t.Context(), rec, "feat", missing); lerr != nil {
		t.Errorf("an owner stack took the lane path: %+v", lerr)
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
