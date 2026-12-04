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
