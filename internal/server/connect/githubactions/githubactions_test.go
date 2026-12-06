package githubactions

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// fakeRunner dispatches workflows, answering err.
type fakeRunner struct {
	githubapp.ActionsRunner
	calls []string
	err   error
}

func (f *fakeRunner) DispatchWorkflow(_ context.Context, link registry.GitHubLink, workflow, ref string) error {
	f.calls = append(f.calls, link.Owner+"/"+link.Repo+" "+workflow+" "+ref)
	return f.err
}

type memStarts map[string]bool

func (m memStarts) Claim(_ context.Context, key string) (bool, error) {
	if m[key] {
		return false, nil
	}
	m[key] = true
	return true, nil
}
func (m memStarts) Forget(_ context.Context, key string) { delete(m, key) }

func TestRequestDispatchesOncePerTip(t *testing.T) {
	ctx := context.Background()
	rec := registry.Repo{Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme-inc", Repo: "site"}}
	runner := &fakeRunner{}
	ci := CI{Actions: func() githubapp.ActionsRunner { return runner }, Starts: memStarts{}}
	in := Integration(rec, "ci.yml")
	run, err := ci.Request(ctx, in, connect.Tip{SHA: "abc", Branch: "feat"})
	if err != nil || run.Existing {
		t.Fatalf("first Request = %+v, %v", run, err)
	}
	run, err = ci.Request(ctx, in, connect.Tip{SHA: "abc", Branch: "feat"})
	if err != nil || !run.Existing {
		t.Fatalf("second Request = %+v, %v; want the existing run", run, err)
	}
	if len(runner.calls) != 1 || runner.calls[0] != "acme-inc/site ci.yml feat" {
		t.Fatalf("dispatches = %v", runner.calls)
	}
}

func TestRequestForgetsAFailedDispatch(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{err: errors.New("workflow not found")}
	starts := memStarts{}
	ci := CI{Actions: func() githubapp.ActionsRunner { return runner }, Starts: starts}
	in := Integration(registry.Repo{Namespace: "acme", Name: "site"}, "ci.yml")
	if _, err := ci.Request(ctx, in, connect.Tip{SHA: "abc", Branch: "feat"}); err == nil {
		t.Fatal("failed dispatch reported no error")
	}
	if len(starts) != 0 {
		t.Fatalf("a failed start is still recorded: %v", starts)
	}
	if _, err := (CI{Actions: func() githubapp.ActionsRunner { return nil }, Starts: starts}).Request(ctx, in, connect.Tip{SHA: "abc"}); err == nil {
		t.Fatal("Request without a runner succeeded")
	}
}

func TestInboundIsTheGitHubApps(t *testing.T) {
	ci := CI{}
	if _, err := ci.Webhook(context.Background(), connect.Integration{}, nil); !errors.Is(err, connect.ErrUnsupported) {
		t.Fatalf("Webhook = %v", err)
	}
	if _, err := ci.Poll(context.Background(), connect.Integration{}, connect.Run{}); !errors.Is(err, connect.ErrUnsupported) {
		t.Fatalf("Poll = %v", err)
	}
}

// fakeActions cancels workflow runs, answering err.
type fakeActions struct {
	githubapp.ActionsRunner
	cancelled []int64
	err       error
}

func (f *fakeActions) CancelActionsRun(_ context.Context, _ registry.GitHubLink, runID int64) error {
	f.cancelled = append(f.cancelled, runID)
	return f.err
}

func TestCancelStopsTheWorkflowRun(t *testing.T) {
	ctx := context.Background()
	acts := &fakeActions{}
	ci := CI{Actions: func() githubapp.ActionsRunner { return acts }}
	in := Integration(registry.Repo{Namespace: "acme", Name: "site"}, "ci.yml")
	got, err := ci.Cancel(ctx, in, connect.Run{ExternalID: "7001"})
	if err != nil || len(acts.cancelled) != 1 || acts.cancelled[0] != 7001 || got.Outcome != checks.OutcomeCancelled {
		t.Fatalf("Cancel = %+v, %v; cancelled %v", got, err, acts.cancelled)
	}
	acts.err = &githubapp.ActionsRefusal{Status: http.StatusConflict, Message: "Cannot cancel a workflow run that is completed."}
	if _, err := ci.Cancel(ctx, in, connect.Run{ExternalID: "7001"}); !errors.Is(err, connect.ErrNotRunning) {
		t.Fatalf("cancelling a finished run = %v, want ErrNotRunning", err)
	}
	if _, err := (CI{}).Cancel(ctx, in, connect.Run{ExternalID: "7001"}); err == nil {
		t.Fatal("a provider with no Actions cancelled")
	}
}

// checksRunner dispatches with inputs, lists runs and cancels them.
type checksRunner struct {
	githubapp.ActionsRunner
	dispatched []map[string]string
	refs       []string
	runs       []githubapp.ActionsRun
	cancelled  []int64
}

func (f *checksRunner) DispatchWorkflowInputs(_ context.Context, _ registry.GitHubLink, workflow, ref string, inputs map[string]string) error {
	f.refs = append(f.refs, workflow+" "+ref)
	f.dispatched = append(f.dispatched, inputs)
	return nil
}

func (f *checksRunner) ListActionsRuns(context.Context, registry.GitHubLink, string) ([]githubapp.ActionsRun, error) {
	return f.runs, nil
}

func (f *checksRunner) CancelActionsRun(_ context.Context, _ registry.GitHubLink, runID int64) error {
	f.cancelled = append(f.cancelled, runID)
	return nil
}

const testRequest = "01JEXAMPLEREQUEST000000000"

func TestRequestChecksDispatchesWithInputs(t *testing.T) {
	ctx := context.Background()
	runner := &checksRunner{}
	ci := CI{Actions: func() githubapp.ActionsRunner { return runner }, Starts: memStarts{}}
	in := Integration(registry.Repo{Namespace: "acme", Name: "site"}, "ci.yml")
	req := connect.CheckRequest{ID: testRequest, Branch: "dana/tagline",
		Target: connect.Target{Kind: connect.TargetReview, Review: "R12", SHA: "abc"},
		Checks: []connect.CheckSpec{{Name: "lint"}, {Name: "triage", Labels: []string{"docs-only"}}}}
	if _, err := ci.RequestChecks(ctx, in, req); err != nil {
		t.Fatal(err)
	}
	if run, err := ci.RequestChecks(ctx, in, req); err != nil || !run.Existing {
		t.Fatalf("second RequestChecks = %+v, %v; want the existing run", run, err)
	}
	want := map[string]string{"request": testRequest, "checks": `["lint","triage"]`, "target": "review", "review": "R12"}
	// The run goes on the request's own branch, which holds exactly the
	// target's commit, never on the stack's branch (req.Branch).
	if len(runner.dispatched) != 1 || runner.refs[0] != "ci.yml gitstack/ci/"+testRequest {
		t.Fatalf("dispatches = %v %v", runner.refs, runner.dispatched)
	}
	for k, v := range want {
		if runner.dispatched[0][k] != v {
			t.Errorf("input %s = %q, want %q", k, runner.dispatched[0][k], v)
		}
	}

	// The caller's RunBranch, the default branch for a push of it, is
	// where that request runs instead.
	push := connect.CheckRequest{ID: "01JPUSHREQUEST000000000000", Branch: "main", RunBranch: "main",
		Target: connect.Target{Kind: connect.TargetPush, Ref: "refs/heads/main", SHA: "def"}, Checks: []connect.CheckSpec{{Name: "lint"}}}
	if _, err := ci.RequestChecks(ctx, in, push); err != nil {
		t.Fatal(err)
	}
	if len(runner.refs) != 2 || runner.refs[1] != "ci.yml main" {
		t.Fatalf("dispatches = %v; want the push on main", runner.refs)
	}

	// Cancel stops only the unfinished runs named for the request.
	runner.runs = []githubapp.ActionsRun{
		{ID: 1, DisplayTitle: RunName(testRequest), Status: "in_progress"},
		{ID: 2, DisplayTitle: RunName(testRequest), Status: "completed"},
		{ID: 3, DisplayTitle: "CI", Status: "in_progress"},
		{ID: 4, DisplayTitle: RunName("01JOTHERREQUEST00000000000"), Status: "queued"},
	}
	if err := ci.CancelChecks(ctx, in, req, connect.Run{}); err != nil {
		t.Fatal(err)
	}
	if len(runner.cancelled) != 1 || runner.cancelled[0] != 1 {
		t.Fatalf("cancelled = %v", runner.cancelled)
	}
}

func TestRequestOfRunName(t *testing.T) {
	for name, want := range map[string]string{
		"gitstack " + testRequest:            testRequest,
		"gitstack " + testRequest + " x":     "",
		"gitstack 01jlowercase0000000000000": "",
		"CI":                                 "",
		testRequest:                          "",
	} {
		got, ok := RequestOfRunName(name)
		if got != want || ok != (want != "") {
			t.Errorf("RequestOfRunName(%q) = %q, %v", name, got, ok)
		}
	}
}

func TestValidateWorkflow(t *testing.T) {
	v, err := CI{}.Validate(context.Background(), map[string]string{SettingWorkflow: " .github/workflows/ci.yml "}, nil)
	if err != nil || v.Settings[SettingWorkflow] != "ci.yml" || v.RemoteID != "ci.yml" {
		t.Fatalf("Validate = %+v, %v", v, err)
	}
	for _, bad := range []string{"", "ci", "a/b.yml", "ci.json", "c i.yml"} {
		if _, err := (CI{}).Validate(context.Background(), map[string]string{SettingWorkflow: bad}, nil); err == nil {
			t.Errorf("Validate(%q) accepted", bad)
		}
	}
}
