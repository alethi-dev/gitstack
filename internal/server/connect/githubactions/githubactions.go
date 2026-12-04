// Package githubactions is GitHub Actions behind connect.CI. Actions runs
// on what the GitHub mirror pushes, so the integration is the repo's
// GitHub link rather than an integrations row (checks.GitHubIntegration),
// and its results come back through the GitHub App's one webhook and the
// GitHub reconcile poll (package githubinbound), which write the neutral
// checks table. What GitStack starts itself is a run of the policy's
// dispatch workflow ([checks] dispatch in .gitstack/policy.toml) on a
// review branch: Request.
package githubactions

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// SettingWorkflow is the Settings key of the workflow file Request starts.
const SettingWorkflow = "workflow"

// Starts records the tips a run was started on, so Request starts one tip
// once however often it is asked: Claim reports whether the caller is the
// first to start key since its record lapsed, and Forget drops a record
// whose start failed, so the next Request tries again.
type Starts interface {
	Claim(ctx context.Context, key string) (bool, error)
	Forget(ctx context.Context, key string)
}

// CI is GitHub Actions. Actions is the provider's Actions runner, which
// dispatches, re-runs and cancels workflows; it returns nil when the
// provider has none (no App, the disabled provider).
type CI struct {
	Actions func() githubapp.ActionsRunner
	Starts  Starts
}

// actions is c's Actions runner, nil when there is none.
func (c CI) actions() githubapp.ActionsRunner {
	if c.Actions == nil {
		return nil
	}
	return c.Actions()
}

var _ connect.CI = CI{}

// Integration is the GitHub Actions integration of rec, starting workflow.
func Integration(rec registry.Repo, workflow string) connect.Integration {
	return connect.Integration{ID: checks.GitHubIntegration, Kind: checks.KindGitHub, Repo: rec,
		Settings: map[string]string{SettingWorkflow: workflow}}
}

// StartKey is the Starts key of a run of rec at sha. It names the repo by
// its id, so a run started before a rename is still found after it, and a
// repo created at its old name shares no key with it.
func StartKey(rec registry.Repo, sha string) string {
	if rec.ID == "" {
		return rec.QualifiedName() + "@" + sha
	}
	return rec.ID + "@" + sha
}

func (CI) Kind() string  { return checks.KindGitHub }
func (CI) Label() string { return "GitHub Actions" }

// Setup is nothing: GitHub Actions comes with the GitHub mirror.
func (CI) Setup() []connect.Field { return nil }

// Validate is unsupported: there is nothing to connect beyond the mirror.
func (CI) Validate(context.Context, map[string]string, map[string]string) (connect.Validated, error) {
	return connect.Validated{}, connect.ErrUnsupported
}

// CheckNames is nil: the repo's workflows decide what they report.
func (CI) CheckNames(connect.Integration) []string { return nil }

// Request starts the integration's workflow on tip.Branch, which GitHub's
// copy of the branch must hold at tip.SHA (the caller checks). A tip
// started before, within the Starts record, starts nothing and reports an
// existing run.
func (c CI) Request(ctx context.Context, in connect.Integration, tip connect.Tip) (connect.Run, error) {
	a := c.actions()
	if a == nil {
		return connect.Run{}, &connect.Error{Message: "the GitHub App on this server runs no workflows"}
	}
	key := StartKey(in.Repo, tip.SHA)
	claimed, err := c.Starts.Claim(ctx, key)
	if err != nil {
		return connect.Run{}, err
	}
	if !claimed {
		return connect.Run{CommitSHA: tip.SHA, Existing: true}, nil
	}
	if err := a.DispatchWorkflow(ctx, in.Repo.GitHubLink, in.Settings[SettingWorkflow], tip.Branch); err != nil {
		c.Starts.Forget(ctx, key)
		return connect.Run{}, err
	}
	return connect.Run{CommitSHA: tip.SHA}, nil
}

// Webhook is unsupported: GitHub delivers to the App's one webhook
// (/hooks/github) for every installation.
func (CI) Webhook(context.Context, connect.Integration, *http.Request) ([]connect.CheckUpdate, error) {
	return nil, connect.ErrUnsupported
}

// Rerun re-runs the workflow run behind run's check run (its ExternalID
// is the check run's id), only its failed and cancelled jobs with
// failedOnly. Auto-revert keeps its own GitHub re-run, which also waits
// for a run still going and skips runs it asked about already; this is
// the same call for one run.
func (c CI) Rerun(ctx context.Context, in connect.Integration, run connect.Run, failedOnly bool) (connect.Run, error) {
	a := c.actions()
	if a == nil {
		return connect.Run{}, &connect.Error{Message: "the GitHub App on this server cannot re-run workflows"}
	}
	id, err := strconv.ParseInt(run.ExternalID, 10, 64)
	if err != nil {
		return connect.Run{}, &connect.Error{Message: "the check has no GitHub check run to re-run"}
	}
	job, err := a.ActionsJobForCheckRun(ctx, in.Repo.GitHubLink, id)
	if err != nil {
		return connect.Run{}, err
	}
	if err := a.RerunActionsRun(ctx, in.Repo.GitHubLink, job.RunID, failedOnly); err != nil {
		return connect.Run{}, err
	}
	return connect.Run{CommitSHA: run.CommitSHA, CheckName: run.CheckName, Outcome: checks.OutcomeRunning}, nil
}

// Cancel cancels the workflow run run.ExternalID names. GitHub's 409 (the
// run finished meanwhile) is connect.ErrNotRunning. The caller picks the
// runs: those GitStack started (the dispatch workflow on a review's
// branch, any run on its CI branch).
func (c CI) Cancel(ctx context.Context, in connect.Integration, run connect.Run) (connect.Run, error) {
	a := c.actions()
	if a == nil {
		return connect.Run{}, &connect.Error{Message: "the GitHub App on this server cannot cancel workflows"}
	}
	id, err := strconv.ParseInt(run.ExternalID, 10, 64)
	if err != nil {
		return connect.Run{}, &connect.Error{Message: "the run has no GitHub workflow run to cancel"}
	}
	if err := a.CancelActionsRun(ctx, in.Repo.GitHubLink, id); err != nil {
		var refusal *githubapp.ActionsRefusal
		if errors.As(err, &refusal) && refusal.Status == http.StatusConflict {
			return run, connect.ErrNotRunning
		}
		return connect.Run{}, err
	}
	run.Outcome = checks.OutcomeCancelled
	return run, nil
}

// Poll is unsupported: the GitHub reconcile poll reads check runs for
// every mirrored repo.
func (CI) Poll(context.Context, connect.Integration, connect.Run) ([]connect.CheckUpdate, error) {
	return nil, connect.ErrUnsupported
}
