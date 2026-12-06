package httpapi

import (
	"context"
	"errors"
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

// laneCITest is newCITestServer's tester/demo, with main at base and R1
// (base..c1, changing files) on a contributor's lane, and with mirror its
// mirror to a local "GitHub" (target). tester writes the repo; dev2 only
// reads it.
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
// of origin ("github-pr" for a pull request's gh-pr/<n> review).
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

func readReruns(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "reruns"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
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

// A writer approves CI on a lane's tip: the answer is checks_started with
// the approval, the tip goes to the mirror's CI branch, the approval is
// recorded, and nothing lands. Asking again runs the same approval.
func TestLaneCIApprovalStartsCI(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, true)
	status, out := l.approve(t, "test-token", nil)
	approval, _ := out["ci_approval"].(map[string]any)
	if status != 200 || out["checks_started"] != true || out["tip_sha"] != l.c1 || out["ci_branch"] != "gitstack/ci/R1" ||
		approval["by"] != "tester" || approval["tip"] != l.c1 || approval["patchset"] != float64(1) || approval["fresh"] != true {
		t.Fatalf("approve = %d %v; want checks_started with tester's approval of %s", status, out, l.c1)
	}
	waitMirrorRef(t, l.target, "refs/heads/gitstack/ci/R1", l.c1)
	if got := ciRefTip(t, l.bare, "R1"); got != l.c1 {
		t.Errorf("CI request = %q; want %s", got, l.c1)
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
}

// Only a writer approves: a reader asking for a lane's CI is told who can,
// and is refused for any other review as before. Neither records anything.
func TestLaneCIApprovalRefusesNonWriters(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, true)
	status, out := l.approve(t, "dev2-token", nil)
	if e, _ := out["error"].(map[string]any); status != 403 || e["code"] != "lane_ci_approval" ||
		e["message"] != "a maintainer approves CI for a contributor's lane" {
		t.Fatalf("reader approve = %d %v; want 403 lane_ci_approval", status, out)
	}
	if _, ok, _ := l.srv.laneCI.Get(context.Background(), l.rec.ID, "R1", l.c1); ok {
		t.Fatal("a reader's refused approval was recorded")
	}
	if got := ciRefTip(t, l.bare, "R1"); got != "" {
		t.Fatalf("a reader's refused approval requested CI at %s", got)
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
// runs.
func TestLaneCIApprovalCIFiles(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, map[string]string{".github/workflows/ci.yml": "on: push\njobs: {}\n", "a.txt": "a\n"}, true)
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
	if got := ciRefTip(t, l.bare, "R1"); got != "" {
		t.Fatalf("an unconfirmed approval requested CI at %s", got)
	}

	status, out = l.approve(t, "test-token", map[string]any{"confirm_ci_files": true})
	if status != 200 || out["checks_started"] != true {
		t.Fatalf("approve with confirm_ci_files = %d %v; want checks_started", status, out)
	}
	waitMirrorRef(t, l.target, "refs/heads/gitstack/ci/R1", l.c1)
}

// On a repo whose CI is a connected service (Buildkite), with no GitHub
// mirror, the approval asks it to build the lane's tip. A failed build of
// the approved tip is built again on request with no new approval.
func TestLaneCIApprovalOnConnectors(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	l.connect(t)
	if status, out := l.approve(t, "dev2-token", nil); status != 403 || outErrCode(out) != "lane_ci_approval" {
		t.Fatalf("reader approve = %d %v; want 403 lane_ci_approval", status, out)
	}
	if n := len(l.fake.Builds()); n != 0 {
		t.Fatalf("a refused approval started %d builds", n)
	}
	status, out := l.approve(t, "test-token", nil)
	builds, _ := out["builds"].([]any)
	approval, _ := out["ci_approval"].(map[string]any)
	if status != 200 || out["checks_started"] != true || len(builds) != 1 || approval["fresh"] != true || approval["by"] != "tester" {
		t.Fatalf("approve = %d %v; want one build under tester's fresh approval", status, out)
	}
	if n := len(l.fake.Builds()); n != 1 {
		t.Fatalf("builds = %d; want 1", n)
	}
	if ok, _ := l.srv.laneCI.Live(context.Background(), l.rec.ID, "R1", l.c1); !ok {
		t.Fatal("the approval was not recorded")
	}

	// The build fails; asking again runs it again under the same approval.
	got, _ := l.checks.ChecksForCommits(context.Background(), "tester", "demo", []string{l.c1})
	if len(got[l.c1]) != 1 {
		t.Fatalf("checks on the tip = %+v; want the build's", got[l.c1])
	}
	if err := l.fake.SetState(context.Background(), "acme", "api", 1, "failed"); err != nil {
		t.Fatal(err)
	}
	failed := got[l.c1][0]
	failed.RepoID, failed.Outcome, failed.UpdatedAt = l.rec.ID, checks.OutcomeFail, time.Now().UTC().Format(checks.StampLayout)
	if err := l.checks.Upsert(context.Background(), failed); err != nil {
		t.Fatal(err)
	}
	calls := len(l.fake.Calls())
	status, out = l.approve(t, "test-token", nil)
	approval, _ = out["ci_approval"].(map[string]any)
	if status != 200 || approval["fresh"] != false || approval["by"] != "tester" {
		t.Fatalf("rerun = %d %v; want the standing approval", status, out)
	}
	asked := l.fake.Calls()[calls:]
	if !slices.ContainsFunc(asked, func(c string) bool { return strings.Contains(c, "/rebuild") || strings.Contains(c, "/retry") }) {
		t.Fatalf("the rerun asked Buildkite %v; want the failed build run again", asked)
	}
	if n := len(l.fake.Builds()); n != 1 {
		t.Fatalf("builds after the rerun = %d; want the one build, run again", n)
	}
}

// A repo with no CI to run (no GitHub mirror, no CI service) records no
// approval: the request is refused as before.
func TestLaneCIApprovalWithoutCI(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	if status, out := l.approve(t, "test-token", nil); status != 409 || outErrCode(out) != "ci_unavailable" {
		t.Fatalf("approve with no CI = %d %v; want 409 ci_unavailable", status, out)
	}
	if _, ok, _ := l.srv.laneCI.Get(context.Background(), l.rec.ID, "R1", l.c1); ok {
		t.Fatal("an approval was recorded with no CI to run")
	}
}

// An approval names the tip the writer saw: one the review has moved past
// is refused tip_moved, and one left out tip_required. Neither records an
// approval or pushes anything to the mirror.
func TestLaneCIApprovalRefusesStaleTip(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, true)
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
	if got := ciRefTip(t, l.bare, "R1"); got != "" {
		t.Fatalf("a refused approval requested CI at %s", got)
	}
	if err := newGitCmd(l.target, "rev-parse", "--verify", "refs/heads/gitstack/ci/R1").Run(); err == nil {
		t.Fatal("a refused approval pushed gitstack/ci/R1 to the mirror")
	}
}

// A failed GitHub run on an approved tip is run again on request, with no
// new approval: pushing the same tip again would start nothing, so the
// newest failed run of each workflow on the CI branch is re-run. Runs that
// passed, older runs and runs elsewhere are left alone.
func TestLaneCIApprovalRerunsFailedRuns(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, true)
	if status, out := l.approve(t, "test-token", nil); status != 200 || out["checks_started"] != true {
		t.Fatalf("approve = %d %v", status, out)
	}
	waitMirrorRef(t, l.target, "refs/heads/gitstack/ci/R1", l.c1)
	writeRuns(t, l.actions, l.c1, []githubapp.ActionsRun{
		{ID: 9003, Path: ".github/workflows/ci.yml", Status: "completed", Conclusion: "failure", HeadBranch: "gitstack/ci/R1", HeadSHA: l.c1},
		{ID: 9002, Path: ".github/workflows/lint.yml", Status: "completed", Conclusion: "success", HeadBranch: "gitstack/ci/R1", HeadSHA: l.c1},
		{ID: 9001, Path: ".github/workflows/ci.yml", Status: "completed", Conclusion: "cancelled", HeadBranch: "gitstack/ci/R1", HeadSHA: l.c1},
		{ID: 9000, Path: ".github/workflows/ci.yml", Status: "completed", Conclusion: "failure", HeadBranch: "main", HeadSHA: l.c1},
	})
	status, out := l.approve(t, "test-token", nil)
	approval, _ := out["ci_approval"].(map[string]any)
	rerun, _ := out["rerun"].([]any)
	if status != 200 || approval["fresh"] != false || len(rerun) != 1 || rerun[0] != float64(9003) {
		t.Fatalf("rerun = %d %v; want run 9003 re-run under the standing approval", status, out)
	}
	if got := readReruns(t, l.actions); got != "9003 failed\n" {
		t.Fatalf("reruns = %q; want only 9003's failed jobs", got)
	}
	if a, _, _ := l.srv.laneCI.Get(context.Background(), l.rec.ID, "R1", l.c1); a.ApprovedBy == "" || !a.Live() {
		t.Fatalf("approval after the rerun = %+v; want the first, standing", a)
	}
}

// A writer's land that started the lane's CI pushed the tip before any
// approval, so a first approval of that tip pushes nothing new: its failed
// runs are run again under the fresh approval instead.
func TestLaneCIApprovalRerunsLandStartedRun(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, true)
	if _, err := l.srv.startLaneTipCI(context.Background(), l.rec, "R1", ""); err != nil {
		t.Fatal(err)
	}
	waitMirrorRef(t, l.target, "refs/heads/gitstack/ci/R1", l.c1)
	writeRuns(t, l.actions, l.c1, []githubapp.ActionsRun{
		{ID: 9100, Path: ".github/workflows/ci.yml", Status: "completed", Conclusion: "failure", HeadBranch: "gitstack/ci/R1", HeadSHA: l.c1},
	})
	status, out := l.approve(t, "test-token", nil)
	approval, _ := out["ci_approval"].(map[string]any)
	rerun, _ := out["rerun"].([]any)
	if status != 200 || approval["fresh"] != true || len(rerun) != 1 || rerun[0] != float64(9100) {
		t.Fatalf("approve after a land started CI = %d %v; want run 9100 re-run under a fresh approval", status, out)
	}
	if got := readReruns(t, l.actions); got != "9100 failed\n" {
		t.Fatalf("reruns = %q; want 9100's failed jobs", got)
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

// Cancel on an approved lane stops its runs, deletes the mirror's CI
// branch and withdraws the approval, so the tip runs again only on a new
// one, which pushes it afresh.
func TestLaneCICancelWithdrawsApproval(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, true)
	if status, out := l.approve(t, "test-token", nil); status != 200 {
		t.Fatalf("approve = %d %v", status, out)
	}
	waitMirrorRef(t, l.target, "refs/heads/gitstack/ci/R1", l.c1)
	writeRuns(t, l.actions, l.c1, []githubapp.ActionsRun{
		{ID: 8001, Name: "CI", Path: ".github/workflows/ci.yml", Event: "push", Status: "in_progress", HeadBranch: "gitstack/ci/R1", HeadSHA: l.c1},
	})
	status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/checks/cancel", map[string]any{})
	cancelled, _ := out["cancelled"].([]any)
	if status != 200 || out["ci_approval_withdrawn"] != true || len(cancelled) != 1 {
		t.Fatalf("cancel = %d %v; want run 8001 cancelled and the approval withdrawn", status, out)
	}
	if got := readCancels(t, l.actions); got != "8001\n" {
		t.Errorf("cancels = %q; want 8001", got)
	}
	waitMirrorRefGone(t, l.target, "refs/heads/gitstack/ci/R1")
	tester, _ := l.srv.users.ByHandle(context.Background(), "tester")
	a, ok, err := l.srv.laneCI.Get(context.Background(), l.rec.ID, "R1", l.c1)
	if err != nil || !ok || a.Live() || a.CancelledBy != tester.ULID {
		t.Fatalf("approval after cancel = %+v %v %v; want it withdrawn by tester", a, ok, err)
	}

	// A cancel with nothing approved withdraws nothing.
	if status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/checks/cancel", map[string]any{}); status != 200 || out["ci_approval_withdrawn"] != nil {
		t.Fatalf("second cancel = %d %v; want nothing withdrawn", status, out)
	}

	// Approving again is a new approval, and pushes the tip afresh once the
	// deletion settled (the request is dropped after it).
	deadline := time.Now().Add(10 * time.Second)
	for ciRefTip(t, l.bare, "R1") != "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	status, out = l.approve(t, "test-token", nil)
	approval, _ := out["ci_approval"].(map[string]any)
	if status != 200 || approval["fresh"] != true || out["already_requested"] != false {
		t.Fatalf("approve after cancel = %d %v; want a fresh approval and a new request", status, out)
	}
	waitMirrorRef(t, l.target, "refs/heads/gitstack/ci/R1", l.c1)
}

// When GitHub refuses the push of the approved tip, the CI never started,
// so the approval is withdrawn and Approve CI is offered again; once the
// push goes through, a new approval runs the tip.
func TestLaneCIApprovalWithdrawnWhenPushFails(t *testing.T) {
	t.Parallel()
	assertApprovalWithdrawnWhenPushFails(t, newLaneCITest(t, nil, true))
}

// assertApprovalWithdrawnWhenPushFails approves R1's CI while the mirror's
// pre-receive hook refuses every push: the answer is ci_push_failed, the
// approval no longer stands and Approve CI is back. With the hook gone, a
// fresh approval pushes the tip to gitstack/ci/R1.
func assertApprovalWithdrawnWhenPushFails(t *testing.T, l laneCITest) {
	t.Helper()
	// The mirror queue retries a refused push for about 30 seconds, past
	// the 5 seconds the request waits, unless the refusal reads as a stale
	// lease, which it fails at once. The hook's message says so, so the
	// push fails inside the wait.
	hook := filepath.Join(l.target, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho 'protected (stale info)' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if status, out := l.approve(t, "test-token", nil); status != 502 || outErrCode(out) != "ci_push_failed" {
		t.Fatalf("approve with GitHub refusing the push = %d %v; want 502 ci_push_failed", status, out)
	}
	if a, _, err := l.srv.laneCI.Get(context.Background(), l.rec.ID, "R1", l.c1); err != nil || a.Live() {
		t.Fatalf("approval after a failed push = %+v %v; want it withdrawn", a, err)
	}
	if c := l.caps(t, "test-token"); c["can_approve_ci"] != true {
		t.Fatalf("capabilities after a failed push = %v; want can_approve_ci", c)
	}

	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	status, out := l.approve(t, "test-token", nil)
	approval, _ := out["ci_approval"].(map[string]any)
	if status != 200 || approval["fresh"] != true {
		t.Fatalf("approve once GitHub takes the push = %d %v; want 200 with a fresh approval", status, out)
	}
	waitMirrorRef(t, l.target, "refs/heads/gitstack/ci/R1", l.c1)
}

// When the mirror gives up on the push of the approved tip after the
// request answered (still pending at its wait), the approval is withdrawn
// then, so Approve CI is offered again.
func TestLaneCIApprovalWithdrawnWhenPushGivesUp(t *testing.T) {
	t.Parallel()
	assertApprovalWithdrawnWhenPushGivesUp(t, newLaneCITest(t, nil, true))
}

// assertApprovalWithdrawnWhenPushGivesUp approves R1's CI while the
// mirror's pre-receive hook refuses every push, with one retry 5.5 seconds
// later: past the request's 5-second wait, so it answers pending, and the
// push fails for good after it. The approval then stops standing and the
// review offers Approve CI again.
func assertApprovalWithdrawnWhenPushGivesUp(t *testing.T, l laneCITest) {
	t.Helper()
	l.srv.mirror.RetryDelays = []time.Duration{5500 * time.Millisecond}
	hook := filepath.Join(l.target, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho protected >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(hook)
	status, out := l.approve(t, "test-token", nil)
	if mirror, _ := out["github_mirror"].(map[string]any); status != 200 || mirror["state"] != "pending" {
		t.Fatalf("approve with GitHub refusing the push = %d %v; want 200 with the push pending", status, out)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		live, err := l.srv.laneCI.Live(context.Background(), l.rec.ID, "R1", l.c1)
		if err != nil {
			t.Fatal(err)
		}
		if !live {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the approval still stands after the mirror gave up on its push")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if c := l.caps(t, "test-token"); c["can_approve_ci"] != true {
		t.Fatalf("capabilities after the push gave up = %v; want can_approve_ci", c)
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
// sees the approval and the writer may cancel while it runs; a new
// patchset needs a new approval, and the earlier one reads as covering
// patchset 1 only; checks that finished leave nothing to cancel.
func TestLaneCIApprovalCapabilities(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, true)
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
	if err := l.checks.Upsert(context.Background(), checks.Check{RepoID: l.rec.ID, CommitSHA: l.c1, Integration: checks.GitHubIntegration,
		Kind: checks.KindGitHub, CheckName: "build", Outcome: checks.OutcomePass, UpdatedAt: time.Now().UTC().Format(checks.StampLayout)}); err != nil {
		t.Fatal(err)
	}
	wireRequested(l.srv, l.db)
	requestedResult(t, l.srv, "tester", "demo", l.c1, "build", checks.OutcomePass)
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

// A writer sees the CI setup files a lane's change touches before
// approving it.
func TestLaneCIApprovalCapabilityListsCIFiles(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, map[string]string{".buildkite/pipeline.yml": "steps: []\n", "go.mod": "module x\n", "a.txt": "a\n"}, true)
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

// Land is unchanged by an approval: while the approved run has not
// reported, a writer's land waits on it (checks_started), and once the
// tip's checks pass it lands the lane at once.
func TestLaneCIApprovalThenLandLands(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, true)
	if status, out := l.approve(t, "test-token", nil); status != 200 {
		t.Fatalf("approve = %d %v", status, out)
	}
	waitMirrorRef(t, l.target, "refs/heads/gitstack/ci/R1", l.c1)
	if status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/land", map[string]any{}); status != 409 || outErrCode(out) != "checks_started" {
		t.Fatalf("land before the checks reported = %d %v; want checks_started, to wait on the approved run", status, out)
	}
	if err := l.checks.Upsert(context.Background(), checks.Check{RepoID: l.rec.ID, CommitSHA: l.c1, Integration: checks.GitHubIntegration,
		Kind: checks.KindGitHub, CheckName: "build", Outcome: checks.OutcomePass, UpdatedAt: time.Now().UTC().Format(checks.StampLayout)}); err != nil {
		t.Fatal(err)
	}
	// Under a policy.star the builder's result on a request GitStack sent
	// is what meets the check.
	wireRequested(l.srv, l.db)
	requestedResult(t, l.srv, "tester", "demo", l.c1, "build", checks.OutcomePass)
	status, out := l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/land", map[string]any{})
	if status != 200 {
		t.Fatalf("land after the checks passed = %d %v; want it landed", status, out)
	}
	if rev, _, _ := storetest.LoadReview(context.Background(), l.bare, "R1"); rev.Status != store.StatusLanded {
		t.Fatalf("R1 = %s; want landed", rev.Status)
	}
}

// An approval runs the tip it approved: a CI service is never asked to
// build a tip a push moved the review to after it (the GitHub side refuses
// the same under the repo lock, gitserver's TestCIRequests).
func TestLaneCIApprovalRunsOnlyTheApprovedTip(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	l.connect(t)
	rec, _ := l.srv.repos.Get(context.Background(), "tester", "demo")
	_, builds, _, _, err := l.srv.requestReviewCI(context.Background(), rec, "R1", l.base)
	var refusal *gitserver.Refusal
	if !errors.As(err, &refusal) || refusal.Code != "tip_moved" || len(builds) != 0 {
		t.Fatalf("request at a tip the review moved past = %v %v; want tip_moved and no build", builds, err)
	}
	if n := len(l.fake.Builds()); n != 0 {
		t.Fatalf("builds = %d; want none", n)
	}
}

// A writer's land of a lane runs CI only on the tip the land checked: when
// a push moved the review between the land's check and the CI start, the
// land answers tip_moved and pushes nothing to gitstack/ci/<id>. At the
// tip it checked, the land starts CI as before.
func TestLaneLandRunsOnlyTheTipItChecked(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, true)
	ctx := context.Background()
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
	lerr := l.srv.startLaneCI(ctx, l.rec, l.lane, missing(l.base))
	if lerr == nil || lerr.Status != 409 || lerr.Code != "tip_moved" {
		t.Fatalf("lane land whose tip moved = %+v; want 409 tip_moved", lerr)
	}
	if want := "R1 has a new patchset since this land was checked; look at it, then land again"; lerr.Msg != want {
		t.Errorf("lane land whose tip moved says %q; want %q", lerr.Msg, want)
	}
	if got := ciRefTip(t, l.bare, "R1"); got != "" {
		t.Fatalf("a land whose tip moved requested CI at %s", got)
	}
	if err := newGitCmd(l.target, "rev-parse", "--verify", "refs/heads/gitstack/ci/R1").Run(); err == nil {
		t.Fatal("a land whose tip moved pushed gitstack/ci/R1 to the mirror")
	}

	lerr = l.srv.startLaneCI(ctx, l.rec, l.lane, missing(l.c1))
	if lerr == nil || lerr.Code != "checks_started" || lerr.Details["tip_sha"] != l.c1 {
		t.Fatalf("lane land at its tip = %+v; want checks_started at %s", lerr, l.c1)
	}
	waitMirrorRef(t, l.target, "refs/heads/gitstack/ci/R1", l.c1)
}

// Run checks never builds a lane on a CI service: a lane's CI runs on a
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
