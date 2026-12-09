package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// laneCITest is newCITestServer's tester/demo, with main at base, whose
// policy.star asks for build, and R1 (base..c1, changing files) on a
// contributor's lane, and with mirror its mirror to a local "GitHub"
// (target). tester writes the repo; dev2 only reads it.
type laneCITest struct {
	ciTestServer
	rec                   *registry.Repo
	bare, target, actions string
	lane                  string
	base, c1              string
}

// laneOwnerULID is the contributor these tests' lanes belong to.
const laneOwnerULID = "01HPABCDEFGHJKMNPQRSTVWXYZ"

func commitFiles(t *testing.T, bare, parent string, files map[string]string) string {
	t.Helper()
	return gittest.WriteCommits(t, bare, gittest.Commit{Parent: parent, Files: files, Message: "c"})[0]
}

func newLaneCITest(t *testing.T, files map[string]string, mirror bool) laneCITest {
	t.Helper()
	return newOutsideCITest(t, files, mirror, refs.LaneStack(laneOwnerULID, "feat").Key(), "")
}

// newOutsideCITest is newLaneCITest with R1 on the stack key, its review
// of origin ("github-pr" for a pull request's gh-pr/<n> review). The
// server keeps check requests; a test connects the builder it needs
// (connect for Buildkite, githubBuilder on a mirror).
func newOutsideCITest(t *testing.T, files map[string]string, mirror bool, lane, origin string) laneCITest {
	t.Helper()
	c := newCITestServer(t)
	bare := registeredBare(t, c.srv, "tester", "demo")
	// main requires a build check, so the lane's tip reads checks missing
	// until CI reports.
	base := commitChecksPolicy(t, bare, commitFile(t, bare, "", "m.txt", "m\n"), `["build"]`)
	mustUpdateRef(t, bare, "refs/heads/main", base)
	if files == nil {
		files = map[string]string{"a.txt": "a\n"}
	}
	c1 := commitFiles(t, bare, base, files)
	r := openReviewWithPatchsetTree(t, bare, "R1", lane, 1, base, c1)
	r.AuthorULID = laneOwnerULID
	if origin != "" {
		r.Origin, r.OriginRef = origin, strings.TrimPrefix(lane, "gh-pr/")
	}
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, bare, refs.StackTipRef(lane), c1)
	writeLaneManifest(t, bare, lane, c1)
	var target, actions string
	if mirror {
		target, actions = installActionsMirror(t, c.srv, "tester", "demo")
		seedMirrorTarget(t, bare, target, "refs/heads/main", base)
	}
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	rec, _ := c.srv.repos.Get(context.Background(), "tester", "demo")
	return laneCITest{ciTestServer: c, rec: rec, bare: bare, target: target, actions: actions, lane: lane, base: base, c1: c1}
}

// installActionsMirror is installTestMirror with the local provider
// itself, which also lists, cancels and re-runs GitHub Actions runs from
// files under actions (writeRuns, readCancels).
func installActionsMirror(t *testing.T, srv *Server, ns, name string) (target, actions string) {
	t.Helper()
	ghRoot := t.TempDir()
	target = filepath.Join(ghRoot, ns, name+".git")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, exec.Command("git", "init", "--bare", target))
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.repos.SetGitHubLink(context.Background(), ns, name, registry.GitHubLink{
		Owner: ns, Repo: name, InstallationID: 1, MirrorEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), testMirror(t, srv.cfg.RepoRoot, srv.repos, provider))
	return target, filepath.Join(ghRoot, ns, name+".actions")
}

// writeLaneManifest writes the server's manifest of the lane key: R1 at
// tip, the top of the stack.
func writeLaneManifest(t *testing.T, bare, key, tip string) {
	t.Helper()
	body, err := manifest.MarshalBlob(&manifest.Manifest{Branch: refs.ManifestBranch(key), BranchTip: tip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}})
	if err != nil {
		t.Fatal(err)
	}
	hash := newGitCmd(bare, "hash-object", "-w", "--stdin")
	hash.Stdin = strings.NewReader(string(body))
	out, err := hash.Output()
	if err != nil {
		t.Fatal(err)
	}
	ref, err := refs.ManifestRef(key)
	if err != nil {
		t.Fatal(err)
	}
	must(t, newGitCmd(bare, "update-ref", ref, strings.TrimSpace(string(out))))
	storetest.RecordManifest(t, bare, key)
}

// approve asks for R1's CI as token. The body names R1's latest tip in
// tip_sha, the tip the caller saw, unless it sets tip_sha itself.
func (l laneCITest) approve(t *testing.T, token string, body map[string]any) (int, map[string]any) {
	t.Helper()
	req := map[string]any{}
	for k, v := range body {
		req[k] = v
	}
	if _, ok := req["tip_sha"]; !ok {
		rev, _, err := storetest.LoadReview(context.Background(), l.bare, "R1")
		if err != nil {
			t.Fatal(err)
		}
		if len(rev.Patchsets) > 0 {
			req["tip_sha"] = rev.Patchsets[len(rev.Patchsets)-1].TipSHA
		}
	}
	return l.do(t, "POST", token, "/api/v1/repos/tester/demo/reviews/R1/ci", req)
}

func outErrCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

// requests are the lane's check requests that were not cancelled, by tip.
func (l laneCITest) requests(t *testing.T) map[string]cirequests.CheckRequest {
	t.Helper()
	reqs, err := l.srv.ciRequests.CheckRequestsForStack(context.Background(), l.rec.ID, l.lane, 50)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]cirequests.CheckRequest{}
	for _, r := range reqs {
		if !r.Cancelled() {
			out[r.SHA] = r
		}
	}
	return out
}

// evaluate runs the planner on the lane, as the policy-evals job does.
func (l laneCITest) evaluate(t *testing.T) {
	t.Helper()
	if _, err := l.srv.EvaluateStack(context.Background(), l.rec, l.lane); err != nil {
		t.Fatal(err)
	}
}

// pass records the builder's pass of each check req lists.
func (l laneCITest) pass(t *testing.T, req cirequests.CheckRequest) {
	t.Helper()
	for _, c := range req.Checks {
		if err := l.srv.checkResults().RecordResult(context.Background(), checks.Result{RequestID: req.ID, CheckName: c.Name,
			RepoID: l.rec.ID, IntegrationID: req.IntegrationID, CommitSHA: req.SHA, Outcome: checks.OutcomePass}); err != nil {
			t.Fatal(err)
		}
	}
}

// A lane asks for no checks until a writer approves CI on its tip. The
// approval answers checks_started with the checks it asked for, records
// the approval and lands nothing; the request tests the approved tip, and
// the builder builds exactly that commit. Asking again asks for nothing.
func TestLaneCIApprovalRequestsTheChecks(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	l.connect(t)
	l.evaluate(t)
	if got := l.requests(t); len(got) != 0 {
		t.Fatalf("an unapproved lane asked for %+v", got)
	}

	status, out := l.approve(t, "test-token", nil)
	approval, _ := out["ci_approval"].(map[string]any)
	names, _ := out["checks"].([]any)
	if status != 200 || out["checks_started"] != true || out["tip_sha"] != l.c1 || len(names) != 1 || names[0] != "build" ||
		approval["by"] != "tester" || approval["tip"] != l.c1 || approval["patchset"] != float64(1) || approval["fresh"] != true {
		t.Fatalf("approve = %d %v; want checks_started asking for build under tester's approval of %s", status, out, l.c1)
	}
	req, ok := l.requests(t)[l.c1]
	if !ok || len(req.Checks) != 1 || req.Checks[0].Name != "build" {
		t.Fatalf("requests = %+v; want build asked of the builder on %s", l.requests(t), l.c1)
	}
	l.srv.deliverCIRequests(context.Background())
	if builds := l.fake.Builds(); len(builds) != 1 || builds[0].Commit != l.c1 {
		t.Fatalf("builds = %+v; want one of %s", builds, l.c1)
	}
	tester, _ := l.srv.users.ByHandle(context.Background(), "tester")
	a, ok, err := l.srv.laneCI.Get(context.Background(), l.rec.ID, "R1", l.c1)
	if err != nil || !ok || !a.Live() || a.ApprovedBy != tester.ULID {
		t.Fatalf("recorded approval = %+v %v %v; want tester's, standing", a, ok, err)
	}
	if got := mustRevParse(t, l.bare, "refs/heads/main"); got != l.base {
		t.Errorf("main = %s after an approval; want it unchanged at %s", got, l.base)
	}
	if rev, _, _ := storetest.LoadReview(context.Background(), l.bare, "R1"); rev.Status != store.StatusOpen {
		t.Errorf("R1 = %s after an approval; want open", rev.Status)
	}

	status, out = l.approve(t, "test-token", nil)
	approval, _ = out["ci_approval"].(map[string]any)
	if status != 200 || out["already_requested"] != true || approval["fresh"] != false || approval["by"] != "tester" {
		t.Fatalf("approve again = %d %v; want the standing approval, already requested", status, out)
	}
	if n := len(l.requests(t)); n != 1 {
		t.Fatalf("requests after asking again = %d; want the one", n)
	}
}

// On a repo whose builder is GitHub Actions, the approved lane's request
// runs on its own branch on the mirror, at exactly the approved tip, and
// never on gitstack/ci/<review>.
func TestLaneCIApprovalOnGitHubActions(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, true)
	githubBuilder(t, l.ciTestServer)
	if status, out := l.approve(t, "test-token", nil); status != 200 || out["checks_started"] != true {
		t.Fatalf("approve = %d %v", status, out)
	}
	req, ok := l.requests(t)[l.c1]
	if !ok {
		t.Fatalf("requests = %+v; want one on %s", l.requests(t), l.c1)
	}
	l.srv.deliverCIRequests(context.Background())
	waitMirrorRef(t, l.target, githubapp.CheckRequestRef(req.ID), l.c1)
	if got := readDispatches(t, l.actions); len(got) != 1 || got[0] != "checks.yml|gitstack/ci/"+req.ID {
		t.Fatalf("dispatches = %v; want one on the request's branch", got)
	}
	if got := mirrorRef(l.target, "refs/heads/gitstack/ci/R1"); got != "" {
		t.Fatalf("gitstack/ci/R1 on the mirror = %s", got)
	}
}

// Only a writer approves: a reader asking for a lane's CI is told who can,
// and is refused for any other review as before. Neither asks for checks.
func TestLaneCIApprovalRefusesNonWriters(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	l.connect(t)
	status, out := l.approve(t, "dev2-token", nil)
	if e, _ := out["error"].(map[string]any); status != 403 || e["code"] != "lane_ci_approval" ||
		e["message"] != "a maintainer approves CI for a contributor's lane" {
		t.Fatalf("reader approve = %d %v; want 403 lane_ci_approval", status, out)
	}
	if _, ok, _ := l.srv.laneCI.Get(context.Background(), l.rec.ID, "R1", l.c1); ok {
		t.Fatal("a reader's refused approval was recorded")
	}
	if got := l.requests(t); len(got) != 0 {
		t.Fatalf("a reader's refused approval asked for %+v", got)
	}
	if status, _ := l.do(t, "POST", "", "/api/v1/repos/tester/demo/reviews/R1/ci", map[string]any{}); status != 401 {
		t.Errorf("anonymous approve = %d; want 401", status)
	}
	if err := storetest.Mutate(context.Background(), l.bare, "R1", func(r *store.Review) error {
		r.BranchName = "feat"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if status, out := l.approve(t, "dev2-token", nil); status != 403 || outErrCode(out) != "forbidden" {
		t.Errorf("reader CI request on an owner branch = %d %v; want 403 forbidden", status, out)
	}
}

// A lane whose change touches files CI setup reads is approved only with
// confirm_ci_files: without it the answer lists those files and nothing
// is asked for.
func TestLaneCIApprovalCIFiles(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, map[string]string{".github/workflows/ci.yml": "on: push\njobs: {}\n", "a.txt": "a\n"}, false)
	l.connect(t)
	status, out := l.approve(t, "test-token", nil)
	e, _ := out["error"].(map[string]any)
	details, _ := e["details"].(map[string]any)
	files, _ := details["files"].([]any)
	if status != 409 || e["code"] != "ci_files_changed" || len(files) != 1 {
		t.Fatalf("approve without confirm = %d %v; want 409 ci_files_changed with one file", status, out)
	}
	if f, _ := files[0].(map[string]any); f["path"] != ".github/workflows/ci.yml" || f["added"] != float64(2) || f["removed"] != float64(0) {
		t.Errorf("listed file = %v; want .github/workflows/ci.yml +2 -0", files[0])
	}
	if _, ok, _ := l.srv.laneCI.Get(context.Background(), l.rec.ID, "R1", l.c1); ok {
		t.Fatal("an unconfirmed approval was recorded")
	}
	if got := l.requests(t); len(got) != 0 {
		t.Fatalf("an unconfirmed approval asked for %+v", got)
	}

	status, out = l.approve(t, "test-token", map[string]any{"confirm_ci_files": true})
	if status != 200 || out["checks_started"] != true {
		t.Fatalf("approve with confirm_ci_files = %d %v; want checks_started", status, out)
	}
	if _, ok := l.requests(t)[l.c1]; !ok {
		t.Fatal("the confirmed approval asked for nothing")
	}
}

// A repo with no builder records no approval: the request is refused.
func TestLaneCIApprovalWithoutCI(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, true)
	if status, out := l.approve(t, "test-token", nil); status != 409 || outErrCode(out) != "ci_unavailable" {
		t.Fatalf("approve with no builder = %d %v; want 409 ci_unavailable", status, out)
	}
	if _, ok, _ := l.srv.laneCI.Get(context.Background(), l.rec.ID, "R1", l.c1); ok {
		t.Fatal("an approval was recorded with no CI to run")
	}
}

// An approval names the tip the writer saw: one the review has moved past
// is refused tip_moved, and one left out tip_required. Neither records an
// approval or asks for checks.
func TestLaneCIApprovalRefusesStaleTip(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	l.connect(t)
	status, out := l.approve(t, "test-token", map[string]any{"tip_sha": l.base})
	e, _ := out["error"].(map[string]any)
	details, _ := e["details"].(map[string]any)
	if status != 409 || e["code"] != "tip_moved" || details["review_id"] != "R1" || details["tip_sha"] != l.c1 || details["patchset"] != float64(1) {
		t.Fatalf("approve a stale tip = %d %v; want 409 tip_moved naming %s, patchset 1", status, out, l.c1)
	}
	status, out = l.approve(t, "test-token", map[string]any{"tip_sha": ""})
	if status != 400 || outErrCode(out) != "tip_required" {
		t.Fatalf("approve with no tip_sha = %d %v; want 400 tip_required", status, out)
	}
	for _, tip := range []string{l.base, l.c1} {
		if _, ok, _ := l.srv.laneCI.Get(context.Background(), l.rec.ID, "R1", tip); ok {
			t.Fatalf("a refused approval was recorded at %s", tip)
		}
	}
	if got := l.requests(t); len(got) != 0 {
		t.Fatalf("a refused approval asked for %+v", got)
	}
}

// waitMirrorRefGone polls the target until ref is deleted.
func waitMirrorRefGone(t *testing.T, target, ref string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := newGitCmd(target, "rev-parse", "--verify", "--quiet", ref).Run(); err != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("mirror %s still exists; want it deleted", ref)
}

// Cancel on an approved lane cancels its check requests through the
// builder (Buildkite here) and withdraws the approval, so the tip runs
// again only on a new one, which asks for its checks afresh.
func TestLaneCICancelWithdrawsApproval(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	l.connect(t)
	ctx := context.Background()
	if status, out := l.approve(t, "test-token", nil); status != 200 {
		t.Fatalf("approve = %d %v", status, out)
	}
	first := l.requests(t)[l.c1]
	l.srv.deliverCIRequests(ctx)
	status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/checks/cancel", map[string]any{})
	cancelled, _ := out["cancelled"].([]any)
	if status != 200 || out["ci_approval_withdrawn"] != true || len(cancelled) != 1 {
		t.Fatalf("cancel = %d %v; want the build cancelled and the approval withdrawn", status, out)
	}
	if c, _ := cancelled[0].(map[string]any); c["kind"] != "buildkite" || c["status"] != "running" {
		t.Errorf("cancelled = %v; want the running Buildkite build", cancelled[0])
	}
	l.srv.deliverCIRequests(ctx)
	if b := l.fake.Builds()[0]; b.State != "canceled" && b.State != "canceling" {
		t.Fatalf("build after the cancel = %+v", b)
	}
	tester, _ := l.srv.users.ByHandle(ctx, "tester")
	a, ok, err := l.srv.laneCI.Get(ctx, l.rec.ID, "R1", l.c1)
	if err != nil || !ok || a.Live() || a.CancelledBy != tester.ULID {
		t.Fatalf("approval after cancel = %+v %v %v; want it withdrawn by tester", a, ok, err)
	}
	l.evaluate(t)
	if got := l.requests(t); len(got) != 0 {
		t.Fatalf("the withdrawn approval still asks for %+v", got)
	}

	// A cancel with nothing approved withdraws nothing.
	if status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/checks/cancel", map[string]any{}); status != 200 || out["ci_approval_withdrawn"] != nil {
		t.Fatalf("second cancel = %d %v; want nothing withdrawn", status, out)
	}

	// Approving again is a new approval, with a new request.
	status, out = l.approve(t, "test-token", nil)
	approval, _ := out["ci_approval"].(map[string]any)
	if status != 200 || approval["fresh"] != true || out["already_requested"] != false {
		t.Fatalf("approve after cancel = %d %v; want a fresh approval and a new request", status, out)
	}
	if again, ok := l.requests(t)[l.c1]; !ok || again.ID == first.ID {
		t.Fatalf("request after approving again = %+v; want a new one", again)
	}
}

// planAnswer is the answer to a request sent under a held plan.
type planAnswer struct {
	status int
	out    map[string]any
}

// underHeldPlan holds the lane's planner lock (lockPlan), as a plan under
// way does, posts body to path as tester, and returns once the request
// waits for that lock, failing the test if it answers first. The answer
// comes on the channel after the test calls unlock.
func (l laneCITest) underHeldPlan(t *testing.T, path, body string) (answer <-chan planAnswer, unlock func()) {
	t.Helper()
	unlock, err := l.srv.lockPlan(context.Background(), l.rec, l.lane)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	done := make(chan planAnswer, 1)
	go func() {
		req, _ := http.NewRequest("POST", l.ts.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer test-token")
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- planAnswer{out: map[string]any{"transport_error": err.Error()}}
			return
		}
		defer res.Body.Close()
		out := map[string]any{}
		_ = json.NewDecoder(res.Body).Decode(&out)
		done <- planAnswer{res.StatusCode, out}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !l.planLockWaited(t) {
		select {
		case a := <-done:
			t.Fatalf("POST %s answered %d %v while a plan held the lane", path, a.status, a.out)
		case <-time.After(10 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("POST %s never waited for the plan", path)
		}
	}
	return done, unlock
}

// planLockWaited reports whether a session of the test's database waits
// for an advisory lock, the planner's.
func (l laneCITest) planLockWaited(t *testing.T) bool {
	t.Helper()
	var n int
	if err := l.db.QueryRow(`SELECT count(*) FROM pg_locks l JOIN pg_database d ON d.oid = l.database
		WHERE l.locktype = 'advisory' AND NOT l.granted AND d.datname = current_database()`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

// An approval waits for a plan of the lane that is under way, then
// records the approval and plans under the planner's lock, so a plan the
// policy-eval job starts meanwhile can't send the approved tip's checks
// first and leave the answer listing none.
func TestLaneCIApprovalWaitsForAPlanUnderWay(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	l.connect(t)
	ctx := context.Background()
	done, unlock := l.underHeldPlan(t, "/api/v1/repos/tester/demo/reviews/R1/ci", `{"tip_sha":"`+l.c1+`"}`)
	if a, ok, err := l.srv.laneCI.Get(ctx, l.rec.ID, "R1", l.c1); err != nil || ok {
		t.Fatalf("approval while a plan holds the lane = %+v %v %v; want none yet", a, ok, err)
	}
	unlock()
	a := <-done
	if names, _ := a.out["checks"].([]any); a.status != 200 || a.out["already_requested"] != false || len(names) != 1 || names[0] != "build" {
		t.Fatalf("approve = %d %v; want the build check asked for", a.status, a.out)
	}
}

// A cancel waits for a plan of the lane that is under way, and withdraws
// the approval before it cancels anything, so a plan that read the
// approval before the cancel can't ask the builder for the tip's checks
// again once the cancel answers.
func TestLaneCICancelWaitsForAPlanUnderWay(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	l.connect(t)
	ctx := context.Background()
	if status, out := l.approve(t, "test-token", nil); status != 200 {
		t.Fatalf("approve = %d %v", status, out)
	}
	first := l.requests(t)[l.c1]
	done, unlock := l.underHeldPlan(t, "/api/v1/repos/tester/demo/reviews/R1/checks/cancel", "{}")
	if a, ok, err := l.srv.laneCI.Get(ctx, l.rec.ID, "R1", l.c1); err != nil || !ok || !a.Live() {
		t.Fatalf("approval while a plan holds the lane = %+v %v %v; want it untouched", a, ok, err)
	}
	if got, ok := l.requests(t)[l.c1]; !ok || got.ID != first.ID {
		t.Fatalf("request while a plan holds the lane = %+v %v; want %s untouched", got, ok, first.ID)
	}
	unlock()
	if a := <-done; a.status != 200 || a.out["ci_approval_withdrawn"] != true {
		t.Fatalf("cancel = %d %v; want the approval withdrawn", a.status, a.out)
	}
	if a, ok, err := l.srv.laneCI.Get(ctx, l.rec.ID, "R1", l.c1); err != nil || !ok || a.Live() {
		t.Fatalf("approval after the cancel = %+v %v %v; want it withdrawn", a, ok, err)
	}
	l.evaluate(t)
	if got := l.requests(t); len(got) != 0 {
		t.Fatalf("a plan after the cancel asks for %+v; want nothing", got)
	}
}

// caps reads R1's capabilities as token's user sees them.
func (l laneCITest) caps(t *testing.T, token string) map[string]any {
	t.Helper()
	status, out := l.do(t, "GET", token, "/api/v1/repos/tester/demo/reviews/R1", nil)
	if status != 200 {
		t.Fatalf("GET R1 = %d %v", status, out)
	}
	c, _ := out["capabilities"].(map[string]any)
	return c
}

// newPatchset records a new latest patchset on R1 at a new tip and moves
// the lane there.
func (l laneCITest) newPatchset(t *testing.T) string {
	t.Helper()
	tip := commitFile(t, l.bare, l.c1, "b.txt", "b\n")
	rev, meta, err := storetest.LoadReview(context.Background(), l.bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	rev.Patchsets = append(rev.Patchsets, store.Patchset{Num: 2, Kind: "extended", BaseSHA: l.base, TipSHA: tip,
		TipTreeSHA: mustRevParse(t, l.bare, tip+"^{tree}")})
	if _, err := storetest.SaveReview(context.Background(), l.bare, rev, meta); err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, l.bare, refs.StackTipRef(l.lane), tip)
	writeLaneManifest(t, l.bare, l.lane, tip)
	return tip
}

// The review says who may approve a lane's CI and what was approved: a
// writer may on a tip whose checks have not run; once approved, everyone
// sees the approval and the writer may cancel while it runs; checks that
// finished leave nothing to cancel; a new patchset needs a new approval,
// and the earlier one reads as covering patchset 1 only.
func TestLaneCIApprovalCapabilities(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	l.connect(t)
	c := l.caps(t, "test-token")
	if c["can_approve_ci"] != true || c["ci_approval"] != nil || c["ci_files"] != nil {
		t.Fatalf("writer before approval = %v; want can_approve_ci, no approval, no CI files", c)
	}
	if c := l.caps(t, "dev2-token"); c["can_approve_ci"] != nil {
		t.Fatalf("reader before approval = %v; want no can_approve_ci", c)
	}

	if status, out := l.approve(t, "test-token", nil); status != 200 {
		t.Fatalf("approve = %d %v", status, out)
	}
	c = l.caps(t, "test-token")
	approval, _ := c["ci_approval"].(map[string]any)
	if c["can_approve_ci"] != nil || approval["by"] != "tester" || approval["tip"] != l.c1 || approval["patchset"] != float64(1) ||
		approval["cancelled_by"] != nil || c["can_cancel_checks"] != true {
		t.Fatalf("writer after approval = %v; want tester's approval of patchset 1, cancellable", c)
	}
	if c := l.caps(t, "dev2-token"); c["ci_approval"] == nil || c["can_cancel_checks"] != nil {
		t.Fatalf("reader after approval = %v; want the approval shown, no cancel", c)
	}

	// The checks pass: nothing is left to cancel.
	l.pass(t, l.requests(t)[l.c1])
	if c := l.caps(t, "test-token"); c["can_cancel_checks"] != nil || c["can_approve_ci"] != nil {
		t.Fatalf("writer after the checks passed = %v; want no cancel and no approval to give", c)
	}

	// A new patchset clears it: the approval covered patchset 1 only.
	tip := l.newPatchset(t)
	c = l.caps(t, "test-token")
	approval, _ = c["ci_approval"].(map[string]any)
	if c["can_approve_ci"] != true || approval["tip"] != l.c1 || approval["patchset"] != float64(1) {
		t.Fatalf("writer after patchset 2 = %v; want can_approve_ci and the approval of patchset 1", c)
	}
	if ok, _ := l.srv.laneCI.Live(context.Background(), l.rec.ID, "R1", tip); ok {
		t.Fatal("patchset 2's tip reads approved")
	}
	status, out := l.approve(t, "test-token", nil)
	if a, _ := out["ci_approval"].(map[string]any); status != 200 || a["fresh"] != true || a["patchset"] != float64(2) || a["tip"] != tip {
		t.Fatalf("approve patchset 2 = %d %v; want a fresh approval of patchset 2", status, out)
	}
}

// A new push needs a new approval: the planner asks for nothing on a tip
// no writer approved, whatever was approved before, until one is.
func TestLaneNewPatchsetNeedsApprovalAgain(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	l.connect(t)
	if status, out := l.approve(t, "test-token", nil); status != 200 {
		t.Fatalf("approve = %d %v", status, out)
	}
	tip := l.newPatchset(t)
	l.evaluate(t)
	if _, ok := l.requests(t)[tip]; ok {
		t.Fatalf("requests after an unapproved push = %+v; want nothing on %s", l.requests(t), tip)
	}
	if status, out := l.approve(t, "test-token", nil); status != 200 || out["tip_sha"] != tip {
		t.Fatalf("approve the new tip = %d %v", status, out)
	}
	if _, ok := l.requests(t)[tip]; !ok {
		t.Fatalf("requests after the new approval = %+v; want one on %s", l.requests(t), tip)
	}
}

// A writer sees the CI setup files a lane's change touches before
// approving it.
func TestLaneCIApprovalCapabilityListsCIFiles(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, map[string]string{".buildkite/pipeline.yml": "steps: []\n", "go.mod": "module x\n", "a.txt": "a\n"}, false)
	l.connect(t)
	c := l.caps(t, "test-token")
	files, _ := c["ci_files"].([]any)
	if c["can_approve_ci"] != true || len(files) != 2 {
		t.Fatalf("writer = %v; want can_approve_ci with two CI files", c)
	}
	paths := []string{}
	for _, f := range files {
		paths = append(paths, f.(map[string]any)["path"].(string))
	}
	slices.Sort(paths)
	if !slices.Equal(paths, []string{".buildkite/pipeline.yml", "go.mod"}) {
		t.Fatalf("ci_files = %v", paths)
	}
}

// The approved lane's results gate its land: while its request has not
// reported, a writer's land waits on it (checks_pending), and once the
// builder's result passes it lands the lane.
func TestLaneCIApprovalThenLandLands(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	l.connect(t)
	if status, out := l.approve(t, "test-token", nil); status != 200 {
		t.Fatalf("approve = %d %v", status, out)
	}
	if status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/land", map[string]any{}); status != 409 || outErrCode(out) != "checks_pending" {
		t.Fatalf("land before the checks reported = %d %v; want checks_pending, to wait on the approved request", status, out)
	}
	if n := len(l.requests(t)); n != 1 {
		t.Fatalf("requests after the land = %d; want the approval's one", n)
	}
	l.pass(t, l.requests(t)[l.c1])
	status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/land", map[string]any{})
	if status != 200 {
		t.Fatalf("land after the checks passed = %d %v; want it landed", status, out)
	}
	if rev, _, _ := storetest.LoadReview(context.Background(), l.bare, "R1"); rev.Status != store.StatusLanded {
		t.Fatalf("R1 = %s; want landed", rev.Status)
	}
}

// A writer's land of a lane approves CI only on the tip the land checked:
// when a push moved the review between the land's check and the approval,
// the land answers tip_moved and asks for nothing. At the tip it checked,
// the land approves it and the planner asks for its checks. An owner
// stack never takes this path.
func TestLaneLandRunsOnlyTheTipItChecked(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	l.connect(t)
	ctx := context.Background()
	rec, _ := l.srv.repos.Get(ctx, "tester", "demo")
	tester, _ := l.srv.users.ByHandle(ctx, "tester")
	policy := checkpolicy.Policy{Enabled: true, Required: []string{"build"}}
	none := ghCheckReader{fakeChecksReader{checks: map[string][]githubinbound.Check{}}}
	missing := func(tip string) *gitserver.StackError {
		t.Helper()
		checked := reviewAtTip("R1", tip)
		checked.BranchName = l.lane
		lerr := checksAllowLand(ctx, none, policy, "tester", "demo", &landing.Plan{Landing: []*store.Review{checked}})
		if lerr == nil || lerr.Code != "checks_missing" || lerr.Details["lane"] != true || lerr.Details["tip_sha"] != tip {
			t.Fatalf("land check at %s = %+v; want checks_missing marked lane naming the tip", tip, lerr)
		}
		return &gitserver.StackError{Status: lerr.Status, Code: lerr.Code, Message: lerr.Msg, Details: lerr.Details}
	}

	// The land checked l.base; the review's latest tip is now l.c1.
	lerr := l.srv.startLaneCI(ctx, rec, l.lane, tester.ULID, false, missing(l.base))
	if lerr == nil || lerr.Status != 409 || lerr.Code != "tip_moved" {
		t.Fatalf("lane land whose tip moved = %+v; want 409 tip_moved", lerr)
	}
	if want := "R1 has a new patchset since this land was checked; look at it, then land again"; lerr.Msg != want {
		t.Errorf("lane land whose tip moved says %q; want %q", lerr.Msg, want)
	}
	if got := l.requests(t); len(got) != 0 {
		t.Fatalf("a land whose tip moved asked for %+v", got)
	}

	lerr = l.srv.startLaneCI(ctx, rec, l.lane, tester.ULID, false, missing(l.c1))
	if lerr == nil || lerr.Code != "checks_started" || lerr.Details["tip_sha"] != l.c1 {
		t.Fatalf("lane land at its tip = %+v; want checks_started at %s", lerr, l.c1)
	}
	if ok, _ := l.srv.laneCI.Live(ctx, l.rec.ID, "R1", l.c1); !ok {
		t.Fatal("the land recorded no approval")
	}
	if _, ok := l.requests(t)[l.c1]; !ok {
		t.Fatalf("requests = %+v; want one on %s", l.requests(t), l.c1)
	}
	if lerr := l.srv.startLaneCI(ctx, rec, "feat", tester.ULID, false, missing(l.c1)); lerr != nil {
		t.Errorf("an owner stack took the lane path: %+v", lerr)
	}
}

// A land that would start a lane's CI is held to what Approve CI asks: when
// the lane changes files CI setup reads, the land answers ci_files_changed
// with the files and the tip, records nothing and asks for nothing, until
// the land confirms them with confirm_ci_files. A repo owner is asked too.
// Both land routes take the confirmation.
func TestLaneLandCIFilesNeedConfirm(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"land", "land_stack"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			l := newLaneCITest(t, map[string]string{".github/workflows/ci.yml": "on: push\njobs: {}\n", "a.txt": "a\n"}, false)
			l.connect(t)
			land := func(body map[string]any) (int, map[string]any) {
				t.Helper()
				if route == "land_stack" {
					body["branch"] = l.lane
					return l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/land_stack", body)
				}
				return l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/land", body)
			}
			status, out := land(map[string]any{})
			e, _ := out["error"].(map[string]any)
			details, _ := e["details"].(map[string]any)
			files, _ := details["files"].([]any)
			if status != 409 || e["code"] != "ci_files_changed" || e["message"] != "R1 changes the CI you are about to run" ||
				details["review_id"] != "R1" || details["tip_sha"] != l.c1 || len(files) != 1 {
				t.Fatalf("land without confirm = %d %v; want 409 ci_files_changed naming R1 at %s and one file", status, out, l.c1)
			}
			if f, _ := files[0].(map[string]any); f["path"] != ".github/workflows/ci.yml" {
				t.Errorf("listed file = %v; want .github/workflows/ci.yml", files[0])
			}
			if _, ok, _ := l.srv.laneCI.Get(context.Background(), l.rec.ID, "R1", l.c1); ok {
				t.Fatal("an unconfirmed land recorded an approval")
			}
			if got := l.requests(t); len(got) != 0 {
				t.Fatalf("an unconfirmed land asked for %+v", got)
			}

			status, out = land(map[string]any{"confirm_ci_files": true})
			if status != 409 || outErrCode(out) != "checks_started" {
				t.Fatalf("land with confirm_ci_files = %d %v; want checks_started", status, out)
			}
			if ok, _ := l.srv.laneCI.Live(context.Background(), l.rec.ID, "R1", l.c1); !ok {
				t.Fatal("the confirmed land recorded no approval")
			}
			if _, ok := l.requests(t)[l.c1]; !ok {
				t.Fatal("the confirmed land asked for nothing")
			}
		})
	}
}

// A tip whose CI a writer already approved, CI files and all, needs no
// second confirmation from the land: it waits on the approved checks.
func TestLaneLandAfterApprovalOfCIFiles(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, map[string]string{"go.mod": "module x\n", "a.txt": "a\n"}, false)
	l.connect(t)
	if status, out := l.approve(t, "test-token", map[string]any{"confirm_ci_files": true}); status != 200 {
		t.Fatalf("approve = %d %v", status, out)
	}
	if status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/land", map[string]any{}); status != 409 || outErrCode(out) != "checks_pending" {
		t.Fatalf("land after the approval = %d %v; want checks_pending", status, out)
	}
}

// Run checks never asks for a lane's checks: a lane's CI runs on a
// writer's approval, which records it and confirms its CI setup files.
// The review offers the approval instead.
func TestLaneRunChecksRefusedOnConnectors(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	mustUpdateRef(t, l.bare, "refs/heads/main", commitChecksPolicy(t, l.bare, l.base, `["buildkite:api"]`))
	l.connect(t)
	if c := l.caps(t, "test-token"); c["can_run_checks"] != nil || c["can_approve_ci"] != true {
		t.Fatalf("writer on a lane = %v; want can_approve_ci and no can_run_checks", c)
	}
	status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/checks/run", map[string]any{})
	if status != 409 || outErrCode(out) != "lane_ci" {
		t.Fatalf("checks/run on a lane = %d %v; want 409 lane_ci", status, out)
	}
	if n := len(l.fake.Builds()); n != 0 {
		t.Fatalf("builds = %d; want none", n)
	}
}
