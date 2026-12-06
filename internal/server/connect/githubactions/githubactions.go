// Package githubactions is GitHub Actions behind connect.CI. Actions runs
// on what the GitHub mirror pushes, so the integration is the repo's
// GitHub link rather than an integrations row (checks.GitHubIntegration),
// and its results come back through the GitHub App's one webhook and the
// GitHub reconcile poll (package githubinbound), which write the neutral
// checks table. What GitStack starts itself is a run of the policy's
// dispatch workflow ([checks] dispatch in .gitstack/policy.toml) on a
// review branch: Request.
//
// A builder of kind github (docs/design/2026-12-05-policy-star-checks.md)
// is an integrations row naming a workflow file. RequestChecks dispatches
// that workflow on the request's own branch, gitstack/ci/<request>
// (githubapp.CheckRequestBranch), which the caller has the mirror hold at
// the target's commit (or on the default branch itself, for a push of it
// GitHub holds at that commit: connect.CheckRequest.RunBranch), with the
// inputs request, checks (a JSON list of names), target and review; the
// workflow echoes the request in its run-name ("gitstack <request>",
// RunName), which is how a run is tied to the request that started it
// (RequestOfRunName).
package githubactions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"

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

// RunNamePrefix starts the run-name of a run that answers a check
// request: "gitstack <request>".
const RunNamePrefix = "gitstack "

// RunName is the run-name a builder's workflow gives the run that answers
// request.
func RunName(request string) string { return RunNamePrefix + request }

// RequestOfRunName is the check request a run named name answers: the
// ULID after "gitstack ", false for any other name.
func RequestOfRunName(name string) (string, bool) {
	id, ok := strings.CutPrefix(name, RunNamePrefix)
	if !ok || len(id) != 26 {
		return "", false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z') {
			return "", false
		}
	}
	return id, true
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

// Setup is the workflow a builder of this kind dispatches. GitHub Actions
// itself comes with the GitHub mirror, through the GitHub App.
func (CI) Setup() []connect.Field {
	return []connect.Field{{Key: SettingWorkflow, Label: "Workflow file", Placeholder: "ci.yml",
		Help: "A file under .github/workflows with a workflow_dispatch trigger."}}
}

// Validate checks the workflow is a file name under .github/workflows
// (ci.yml), and keeps it as the remote id. It does not call GitHub: the
// caller checks the repo's GitHub link.
func (CI) Validate(_ context.Context, settings, _ map[string]string) (connect.Validated, error) {
	w := strings.TrimSpace(settings[SettingWorkflow])
	w = strings.TrimPrefix(w, ".github/workflows/")
	ext := path.Ext(w)
	if w == "" || strings.ContainsAny(w, "/\\ \t\n") || (ext != ".yml" && ext != ".yaml") || len(w) > 200 {
		return connect.Validated{}, &connect.Error{Field: SettingWorkflow, Message: "Enter a workflow file under .github/workflows, like ci.yml."}
	}
	return connect.Validated{Settings: map[string]string{SettingWorkflow: w}, RemoteID: w}, nil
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

// RequestChecks dispatches the integration's workflow on the request's
// own branch (githubapp.CheckRequestBranch), which GitHub must already
// hold at the target's commit (the caller pushes it through the mirror
// and waits for GitHub to have it), or on req.RunBranch when the caller
// set it, with the inputs request, checks (a JSON list of names), target
// and review. GitHub runs a dispatch on the branch's head, so only a
// branch at the target's commit runs exactly the target: a stack's
// branch holds its top review alone. A request dispatched before, within
// the Starts record, starts nothing and reports an existing run. GitHub
// answers a dispatch with no run id: the run is found later by its
// run-name.
func (c CI) RequestChecks(ctx context.Context, in connect.Integration, req connect.CheckRequest) (connect.Run, error) {
	a := c.actions()
	d, ok := a.(githubapp.WorkflowInputsDispatcher)
	if a == nil || !ok {
		return connect.Run{}, &connect.Error{Message: "the GitHub App on this server runs no workflows"}
	}
	workflow := in.Settings[SettingWorkflow]
	if workflow == "" || req.ID == "" {
		return connect.Run{}, &connect.Error{Message: "the GitHub builder has no workflow, or the request no id to run it under"}
	}
	key := "request:" + req.ID
	claimed, err := c.Starts.Claim(ctx, key)
	if err != nil {
		return connect.Run{}, err
	}
	if !claimed {
		return connect.Run{CommitSHA: req.Target.SHA, Existing: true}, nil
	}
	names, err := json.Marshal(req.CheckNames())
	if err != nil {
		return connect.Run{}, err
	}
	inputs := map[string]string{"request": req.ID, "checks": string(names), "target": req.Target.Kind, "review": req.Target.Review}
	if err := d.DispatchWorkflowInputs(ctx, in.Repo.GitHubLink, workflow, cmp.Or(req.RunBranch, githubapp.CheckRequestBranch(req.ID)), inputs); err != nil {
		c.Starts.Forget(ctx, key)
		return connect.Run{}, err
	}
	return connect.Run{CommitSHA: req.Target.SHA}, nil
}

// CancelChecks cancels every run of the target's commit whose run-name
// names req and that has not finished. A run that finished meanwhile is
// nothing to stop.
func (c CI) CancelChecks(ctx context.Context, in connect.Integration, req connect.CheckRequest, _ connect.Run) error {
	a := c.actions()
	lister, ok := a.(githubapp.ActionsRunLister)
	if a == nil || !ok {
		return &connect.Error{Message: "the GitHub App on this server cannot cancel workflows"}
	}
	runs, err := lister.ListActionsRuns(ctx, in.Repo.GitHubLink, req.Target.SHA)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if id, ok := RequestOfRunName(run.DisplayTitle); !ok || id != req.ID || run.Status == "completed" {
			continue
		}
		_, err := c.Cancel(ctx, in, connect.Run{ExternalID: strconv.FormatInt(run.ID, 10), CommitSHA: req.Target.SHA})
		if err != nil && !errors.Is(err, connect.ErrNotRunning) {
			return err
		}
	}
	return nil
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
