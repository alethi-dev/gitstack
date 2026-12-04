package autorevert

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// fakeConnectorSetup answers FailedInSetup from in, or err.
type fakeConnectorSetup struct {
	in    bool
	err   error
	calls int
}

func (f *fakeConnectorSetup) FailedInSetup(context.Context, *registry.Repo, CheckRun) (bool, error) {
	f.calls++
	return f.in, f.err
}

// A Buildkite check's setup failure comes from its connector: true counts
// as setup, ErrNoSteps as real, and a transient error is asked again. A
// retry (same build, a later finish) is asked anew.
func TestConnectorFailedInSetup(t *testing.T) {
	ctx := context.Background()
	rec := &registry.Repo{Namespace: "acme", Name: "site"}
	run := CheckRun{Name: "buildkite:ci/lint", CheckName: "ci/lint", Integration: "01BK", ExternalID: "4", Completed: "2026-11-23T10:00:00Z"}
	f := &fakeConnectorSetup{in: true}
	w := New(Deps{ConnectorSetup: f})
	for i := 0; i < 2; i++ {
		if in, err := w.failedInSetup(ctx, rec, run); err != nil || !in {
			t.Fatalf("failedInSetup = %t, %v; want setup", in, err)
		}
	}
	if f.calls != 1 {
		t.Fatalf("connector asked %d times for one run, want 1", f.calls)
	}
	retry := run
	retry.Completed = "2026-11-23T10:05:00Z"
	f.in, f.err = false, ErrNoSteps
	if in, err := w.failedInSetup(ctx, rec, retry); err != nil || in {
		t.Fatalf("ErrNoSteps = %t, %v; want a real failure", in, err)
	}
	retry.Completed = "2026-11-23T10:09:00Z"
	f.err = errors.New("buildkite unreachable")
	if _, err := w.failedInSetup(ctx, rec, retry); err == nil {
		t.Fatal("a transient error was taken as an answer")
	}
	if in, err := New(Deps{}).failedInSetup(ctx, rec, run); err != nil || in {
		t.Fatalf("no connector reader = %t, %v; want a real failure", in, err)
	}
}
