package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
)

type checksCancelResponse struct {
	ReviewID  string         `json:"review_id"`
	TipSHA    string         `json:"tip_sha"`
	Cancelled []cancelledRun `json:"cancelled"`
}

func postChecksCancel(t *testing.T, f dispatchLandFixture) (int, checksCancelResponse, landErr) {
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

func readCancels(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "cancels"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// canCancelChecks reads R1's can_cancel_checks and its checks' started_tip.
func canCancelChecks(t *testing.T, f dispatchLandFixture) (can bool, startedTip string) {
	t.Helper()
	res := doAuthGET(t, f.ts, "/api/v1/repos/tester/demo/reviews/R1", "test-token")
	defer res.Body.Close()
	var out struct {
		Capabilities struct {
			CanCancelChecks bool `json:"can_cancel_checks"`
		} `json:"capabilities"`
		Checks struct {
			StartedTip string `json:"started_tip"`
		} `json:"checks"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Capabilities.CanCancelChecks, out.Checks.StartedTip
}

// Cancel stops the run GitStack dispatched on the review's tip, and only
// that one, then forgets the start, so Run checks dispatches again. With
// nothing running it answers an empty list.
func TestReviewsChecksCancel(t *testing.T) {
	t.Parallel()
	f := seedDispatchLand(t, dispatchPolicy)
	if can, _ := canCancelChecks(t, f); can {
		t.Fatal("can_cancel_checks before any run")
	}
	if status, _, e := postChecksRun(t, f); status != http.StatusAccepted {
		t.Fatalf("checks/run = %d %+v", status, e)
	}
	if can, started := canCancelChecks(t, f); !can || started != f.tip {
		t.Fatalf("after the dispatch: can_cancel_checks=%v started_tip=%q; want offered, started on %s", can, started, f.tip)
	}
	writeRuns(t, f.actions, f.tip, []githubapp.ActionsRun{
		{ID: 7001, Name: "CI", Path: ".github/workflows/ci.yml", Event: "workflow_dispatch", Status: "in_progress", HeadBranch: "feat", HeadSHA: f.tip, HTMLURL: "https://github.test/runs/7001"},
		// GitHub's own run on the push, another workflow dispatched by hand,
		// and a finished run: none of them is GitStack's to cancel.
		{ID: 7002, Name: "CI", Path: ".github/workflows/ci.yml", Event: "push", Status: "in_progress", HeadBranch: "feat", HeadSHA: f.tip},
		{ID: 7003, Name: "Deploy", Path: ".github/workflows/deploy.yml", Event: "workflow_dispatch", Status: "queued", HeadBranch: "feat", HeadSHA: f.tip},
		{ID: 7004, Name: "CI", Path: ".github/workflows/ci.yml", Event: "workflow_dispatch", Status: "completed", Conclusion: "success", HeadBranch: "feat", HeadSHA: f.tip},
	})

	status, out, e := postChecksCancel(t, f)
	if status != http.StatusOK {
		t.Fatalf("checks/cancel = %d %+v", status, e)
	}
	if out.ReviewID != "R1" || out.TipSHA != f.tip || len(out.Cancelled) != 1 || out.Cancelled[0].RunID != 7001 ||
		out.Cancelled[0].Workflow != ".github/workflows/ci.yml" || out.Cancelled[0].URL == "" {
		t.Fatalf("response = %+v", out)
	}
	if got := readCancels(t, f.actions); got != "7001\n" {
		t.Fatalf("cancels = %q; want only 7001", got)
	}
	if can, started := canCancelChecks(t, f); can || started != "" {
		t.Fatalf("after the cancel: can_cancel_checks=%v started_tip=%q; want neither", can, started)
	}

	// The window is cleared: Run checks starts the tip again.
	status, run, e := postChecksRun(t, f)
	if status != http.StatusAccepted || run.AlreadyStarted {
		t.Fatalf("checks/run after cancel = %d %+v %+v; want a new start", status, run, e)
	}
	if got := readDispatches(t, f.actions); got != "ci.yml feat\nci.yml feat\n" {
		t.Fatalf("dispatches = %q; want two", got)
	}

	// Nothing of GitStack's is running now (7001 reads cancelled).
	status, out, e = postChecksCancel(t, f)
	if status != http.StatusOK || len(out.Cancelled) != 0 {
		t.Fatalf("cancel with nothing running = %d %+v %+v; want 200, empty", status, out, e)
	}
}

func TestReviewsChecksCancelRefusals(t *testing.T) {
	t.Parallel()
	f := seedDispatchLand(t, dispatchPolicy)
	if err := os.MkdirAll(f.actions, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.actions, "forbidden"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if status, _, e := postChecksCancel(t, f); status != http.StatusConflict || e.Code != "actions_forbidden" {
		t.Fatalf("no Actions permission = %d %+v; want 409 actions_forbidden", status, e)
	}

	f = seedDispatchLand(t, dispatchPolicy)
	f.srv.WithGitHubApp(nil, nil, nil)
	if status, _, e := postChecksCancel(t, f); status != http.StatusConflict || e.Code != "ci_unavailable" {
		t.Fatalf("no App = %d %+v; want 409 ci_unavailable", status, e)
	}
}

// startedRun picks GitStack's runs: the dispatch workflow on the review's
// branch, and anything on its CI branch, still going and at the tip.
func TestStartedRun(t *testing.T) {
	t.Parallel()
	const tip, other = "aaaa", "bbbb"
	for _, tt := range []struct {
		name string
		run  githubapp.ActionsRun
		want bool
	}{
		{"dispatch", githubapp.ActionsRun{Path: ".github/workflows/ci.yml", Event: "workflow_dispatch", Status: "queued", HeadBranch: "feat", HeadSHA: tip}, true},
		{"dispatch by workflow id", githubapp.ActionsRun{WorkflowID: 55, Path: "x", Event: "workflow_dispatch", Status: "queued", HeadBranch: "feat", HeadSHA: tip}, false},
		{"ci branch push", githubapp.ActionsRun{Path: ".github/workflows/any.yml", Event: "push", Status: "in_progress", HeadBranch: "gitstack/ci/R1", HeadSHA: tip}, true},
		{"push on the review branch", githubapp.ActionsRun{Path: ".github/workflows/ci.yml", Event: "push", Status: "in_progress", HeadBranch: "feat", HeadSHA: tip}, false},
		{"another workflow", githubapp.ActionsRun{Path: ".github/workflows/deploy.yml", Event: "workflow_dispatch", Status: "queued", HeadBranch: "feat", HeadSHA: tip}, false},
		{"another tip", githubapp.ActionsRun{Path: ".github/workflows/ci.yml", Event: "workflow_dispatch", Status: "queued", HeadBranch: "feat", HeadSHA: other}, false},
		{"finished", githubapp.ActionsRun{Path: ".github/workflows/ci.yml", Event: "workflow_dispatch", Status: "completed", HeadBranch: "feat", HeadSHA: tip}, false},
	} {
		if got := startedRun(tt.run, "feat", "gitstack/ci/R1", "ci.yml", tip); got != tt.want {
			t.Errorf("%s: startedRun = %v, want %v", tt.name, got, tt.want)
		}
	}
	if !startedRun(githubapp.ActionsRun{WorkflowID: 55, Path: "x", Event: "workflow_dispatch", Status: "queued", HeadBranch: "feat", HeadSHA: tip}, "feat", "gitstack/ci/R1", "55", tip) {
		t.Error("a dispatch named by workflow id did not match")
	}
}

// Cancel stops a gs review ci run on the review's CI branch and retires the
// request, so asking for CI again pushes the tip afresh (a new run) rather
// than re-sending an unchanged branch.
func TestReviewsChecksCancelStopsCIRequestRun(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, c1, c2 := seedAbandonStack(t, srv, bare)
	target, _ := installTestMirror(t, srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)
	ciURL := ts.URL + "/api/v1/repos/tester/demo/reviews/R1/ci"
	if status, _, raw := postCI(t, ciURL); status != 200 {
		t.Fatalf("ci = %d %s", status, raw)
	}
	waitMirrorRef(t, target, "refs/heads/gitstack/ci/R1", c1)

	// The test mirror's provider wrapper runs no Actions; the local
	// provider under it does.
	ghRoot := filepath.Dir(filepath.Dir(target))
	prov, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(prov, githubapp.NewPendingStore(timeNow), srv.mirror)
	actions := filepath.Join(ghRoot, "tester", "demo.actions")
	writeRuns(t, actions, c1, []githubapp.ActionsRun{
		{ID: 8001, Name: "CI", Path: ".github/workflows/ci.yml", Event: "push", Status: "in_progress", HeadBranch: "gitstack/ci/R1", HeadSHA: c1},
	})

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/checks/cancel", `{}`)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	var out checksCancelResponse
	if res.StatusCode != 200 || json.Unmarshal(raw, &out) != nil || len(out.Cancelled) != 1 || out.Cancelled[0].RunID != 8001 {
		t.Fatalf("checks/cancel = %d %s", res.StatusCode, raw)
	}
	if got := readCancels(t, actions); got != "8001\n" {
		t.Fatalf("cancels = %q", got)
	}
	waitNoRef(t, target, "refs/heads/gitstack/ci/R1")
	deadline := time.Now().Add(10 * time.Second)
	for ciRefTip(t, bare, "R1") != "" {
		if time.Now().After(deadline) {
			t.Fatal("the CI request was not retired")
		}
		time.Sleep(20 * time.Millisecond)
	}

	status, again, raw2 := postCI(t, ciURL)
	if status != 200 || again.AlreadyRequested || again.TipSHA != c1 {
		t.Fatalf("ci after cancel = %d %s; want a fresh request at %s", status, raw2, c1)
	}
	waitMirrorRef(t, target, "refs/heads/gitstack/ci/R1", c1)
}
