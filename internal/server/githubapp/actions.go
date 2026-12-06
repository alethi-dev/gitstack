package githubapp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// GitHub Actions re-runs, for the auto-revert watcher's flake rule
// (internal/server/autorevert): the check run that failed is mapped to its
// Actions job and workflow run, and the run's failed jobs run again. And
// workflow dispatches, for the checks GitStack starts on a review branch
// whose tip CI never ran on ([checks] dispatch in .gitstack/policy.toml).
// The App needs the Actions read and write repository permission for both.

// ErrNotActionsJob is a check run some other CI app made, which GitHub
// Actions can't re-run.
var ErrNotActionsJob = errors.New("the check is not a GitHub Actions job")

// ErrActionsForbidden is an installation without the Actions read and
// write permission.
var ErrActionsForbidden = errors.New("the GitHub App lacks the Actions read and write permission on this repository")

// actionsAppSlug is the GitHub App that owns every Actions check run.
const actionsAppSlug = "github-actions"

// ActionsJob is the GitHub Actions job behind a check run. For Actions the
// job id is the check run id. A re-run makes a new attempt of the run, with
// new jobs and new check runs, so the new check run's id differs from the
// one that failed; RunAttempt is the attempt this job belongs to.
type ActionsJob struct {
	JobID      int64
	RunID      int64
	RunAttempt int
	// RunCompleted: the whole workflow run has finished. GitHub re-runs a
	// run's jobs only then.
	RunCompleted bool
}

// ErrWorkflowUnavailable is a workflow dispatch GitHub refused as forbidden
// or not found: it says the same for a missing permission and a missing
// workflow file.
var ErrWorkflowUnavailable = errors.New("GitHub refused to start the workflow: the GitHub App needs the Actions read and write permission on the repository, or the workflow file is missing")

// ActionsRunner re-runs and starts GitHub Actions workflow runs. The
// github-mode and local providers implement it; a Provider that does not
// (the disabled one, test fakes) can't run anything.
type ActionsRunner interface {
	// ActionsJobForCheckRun maps a check run to its Actions job and run,
	// and says whether the run has finished: ErrNotActionsJob when another
	// app made the check run, ErrActionsForbidden when the installation
	// can't read Actions.
	ActionsJobForCheckRun(ctx context.Context, link registry.GitHubLink, checkRunID int64) (ActionsJob, error)
	// RerunActionsRun re-runs a workflow run: its failed (and cancelled)
	// jobs with failedOnly, else every job. ErrActionsForbidden when the
	// installation can't write Actions.
	RerunActionsRun(ctx context.Context, link registry.GitHubLink, runID int64, failedOnly bool) error
	// CancelActionsRun cancels a workflow run (a re-run the watcher no
	// longer wants). Cancelling a run that already finished is GitHub's
	// refusal, which callers log.
	CancelActionsRun(ctx context.Context, link registry.GitHubLink, runID int64) error
	// DispatchWorkflow starts workflow (a file name under
	// .github/workflows) on branch ref through its workflow_dispatch
	// trigger. ErrWorkflowUnavailable when GitHub answers 403 or 404,
	// ErrActionsForbidden when the installation can't write Actions.
	DispatchWorkflow(ctx context.Context, link registry.GitHubLink, workflow, ref string) error
}

// WorkflowInputsDispatcher starts a workflow with inputs: a builder's
// check request (docs/design/2026-12-05-policy-star-checks.md) passes
// request, checks, target and review. The github-mode and local providers
// implement it.
type WorkflowInputsDispatcher interface {
	// DispatchWorkflowInputs is DispatchWorkflow with the
	// workflow_dispatch inputs.
	DispatchWorkflowInputs(ctx context.Context, link registry.GitHubLink, workflow, ref string, inputs map[string]string) error
}

// ErrRunInProgress is a workflow run GitHub won't re-run yet because it,
// or an earlier re-run of it, is still going.
var ErrRunInProgress = errors.New("the workflow run is still in progress")

// ActionsRefusal is any other refusal of an Actions call, with GitHub's own
// message (a run too old to re-run, say).
type ActionsRefusal struct {
	Status  int
	Message string
}

func (e *ActionsRefusal) Error() string {
	return fmt.Sprintf("GitHub refused (status %d): %s", e.Status, e.Message)
}

// staleTokenAge is how old a cached token must be before an answer of "no
// Actions permission" is checked again on a fresh one: an owner who just
// granted it should not wait out the token's hour.
const staleTokenAge = 5 * time.Minute

// actionsAllowed reports what the cached installation token's permissions
// say about Actions write, and how old that token is. allowed is true when
// GitHub listed no permissions (a response without them lets the call
// decide).
func (p *gitHubProvider) actionsAllowed(link registry.GitHubLink) (allowed bool, age time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.tokens[tokenCacheKey(link.InstallationID, []int64{link.RepoID})]
	if !ok {
		return true, 0
	}
	age = time.Since(c.mintedAt)
	if c.permissions == nil {
		return true, age
	}
	return c.permissions["actions"] == "write", age
}

// forgetToken drops the cached token for link, so the next call mints one.
func (p *gitHubProvider) forgetToken(link registry.GitHubLink) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.tokens, tokenCacheKey(link.InstallationID, []int64{link.RepoID}))
}

// actionsToken is an installation token that may call Actions:
// ErrActionsForbidden when its permissions lack Actions write, after one
// fresh token when the cached one is older than staleTokenAge.
func (p *gitHubProvider) actionsToken(ctx context.Context, link registry.GitHubLink) (string, error) {
	for attempt := 0; ; attempt++ {
		token, err := p.issueToken(ctx, link)
		if err != nil {
			return "", err
		}
		allowed, age := p.actionsAllowed(link)
		switch {
		case allowed:
			return token, nil
		case attempt == 0 && age > staleTokenAge:
			p.forgetToken(link)
		default:
			return "", ErrActionsForbidden
		}
	}
}

// actionsCall runs one Actions request with an Actions token. A 403 for a
// missing permission on a token older than staleTokenAge is tried once
// more on a fresh token.
func (p *gitHubProvider) actionsCall(ctx context.Context, link registry.GitHubLink, call func(token string) (int, string, error)) (int, string, error) {
	for attempt := 0; ; attempt++ {
		token, err := p.actionsToken(ctx, link)
		if err != nil {
			return 0, "", err
		}
		status, body, err := call(token)
		if err == nil && status == http.StatusForbidden && missingPermission(body) {
			if _, age := p.actionsAllowed(link); attempt == 0 && age > staleTokenAge {
				p.forgetToken(link)
				continue
			}
		}
		return status, body, err
	}
}

// missingPermission recognizes GitHub's 403 for a token without the
// permission an endpoint needs. Other 403s (a run still going, a run too
// old to re-run) read differently.
func missingPermission(body string) bool {
	return strings.Contains(strings.ToLower(body), "resource not accessible by integration")
}

// actionsRefusal turns a non-2xx Actions answer into the error to report.
func actionsRefusal(status int, body string) error {
	msg := body
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(body), &m) == nil && m.Message != "" {
		msg = m.Message
	}
	low := strings.ToLower(msg)
	switch {
	case status == http.StatusForbidden && missingPermission(body):
		return ErrActionsForbidden
	case strings.Contains(low, "already running"), strings.Contains(low, "not completed"), strings.Contains(low, "in progress"):
		return ErrRunInProgress
	}
	return &ActionsRefusal{Status: status, Message: strings.TrimSpace(msg)}
}

func (p *gitHubProvider) ActionsJobForCheckRun(ctx context.Context, link registry.GitHubLink, checkRunID int64) (ActionsJob, error) {
	token, err := p.issueToken(ctx, link)
	if err != nil {
		return ActionsJob{}, err
	}
	// Which app made the check run needs only Checks read, so a third-party
	// CI's check is told apart before Actions is asked anything.
	var run struct {
		App struct {
			Slug string `json:"slug"`
		} `json:"app"`
	}
	path := fmt.Sprintf("/repos/%s/%s/check-runs/%d", link.Owner, link.Repo, checkRunID)
	status, body, err := p.getJSONBody(ctx, link.InstallationID, token, path, &run)
	switch {
	case err != nil:
		return ActionsJob{}, err
	case status == http.StatusNotFound:
		return ActionsJob{}, fmt.Errorf("%w (no check run %d)", ErrNotActionsJob, checkRunID)
	case status != http.StatusOK:
		return ActionsJob{}, actionsRefusal(status, body)
	}
	if run.App.Slug != actionsAppSlug {
		return ActionsJob{}, fmt.Errorf("%w (made by %q)", ErrNotActionsJob, run.App.Slug)
	}
	var job struct {
		ID         int64 `json:"id"`
		RunID      int64 `json:"run_id"`
		RunAttempt int   `json:"run_attempt"`
	}
	path = fmt.Sprintf("/repos/%s/%s/actions/jobs/%d", link.Owner, link.Repo, checkRunID)
	status, body, err = p.actionsCall(ctx, link, func(token string) (int, string, error) {
		return p.getJSONBody(ctx, link.InstallationID, token, path, &job)
	})
	switch {
	case err != nil:
		return ActionsJob{}, err
	case status == http.StatusNotFound:
		return ActionsJob{}, ErrNotActionsJob
	case status != http.StatusOK:
		return ActionsJob{}, actionsRefusal(status, body)
	}
	if job.RunID == 0 {
		return ActionsJob{}, ErrNotActionsJob
	}
	var wfRun struct {
		Status string `json:"status"`
	}
	path = fmt.Sprintf("/repos/%s/%s/actions/runs/%d", link.Owner, link.Repo, job.RunID)
	status, body, err = p.actionsCall(ctx, link, func(token string) (int, string, error) {
		return p.getJSONBody(ctx, link.InstallationID, token, path, &wfRun)
	})
	switch {
	case err != nil:
		return ActionsJob{}, err
	case status != http.StatusOK:
		return ActionsJob{}, actionsRefusal(status, body)
	}
	return ActionsJob{JobID: job.ID, RunID: job.RunID, RunAttempt: job.RunAttempt, RunCompleted: wfRun.Status == "completed"}, nil
}

func (p *gitHubProvider) CancelActionsRun(ctx context.Context, link registry.GitHubLink, runID int64) error {
	return p.postActions(ctx, link, fmt.Sprintf("/repos/%s/%s/actions/runs/%d/cancel", link.Owner, link.Repo, runID), nil)
}

func (p *gitHubProvider) RerunActionsRun(ctx context.Context, link registry.GitHubLink, runID int64, failedOnly bool) error {
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/rerun", link.Owner, link.Repo, runID)
	if failedOnly {
		path += "-failed-jobs"
	}
	return p.postActions(ctx, link, path, nil)
}

func (p *gitHubProvider) DispatchWorkflow(ctx context.Context, link registry.GitHubLink, workflow, ref string) error {
	return p.DispatchWorkflowInputs(ctx, link, workflow, ref, nil)
}

func (p *gitHubProvider) DispatchWorkflowInputs(ctx context.Context, link registry.GitHubLink, workflow, ref string, inputs map[string]string) error {
	body := map[string]any{"ref": ref}
	if len(inputs) > 0 {
		body["inputs"] = inputs
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/repos/%s/%s/actions/workflows/%s/dispatches", link.Owner, link.Repo, url.PathEscape(workflow))
	err = p.postActions(ctx, link, path, payload)
	// GitHub answers a missing workflow file 404, and a token it won't let
	// dispatch 403 or 404 depending on what the token can see.
	var refusal *ActionsRefusal
	if errors.As(err, &refusal) && (refusal.Status == http.StatusForbidden || refusal.Status == http.StatusNotFound) {
		return fmt.Errorf("%w (%s: %s)", ErrWorkflowUnavailable, workflow, refusal.Message)
	}
	return err
}

// postActions POSTs an Actions endpoint, with payload as its JSON body (nil
// for none).
func (p *gitHubProvider) postActions(ctx context.Context, link registry.GitHubLink, path string, payload []byte) error {
	status, body, err := p.actionsCall(ctx, link, func(token string) (int, string, error) {
		var reqBody io.Reader
		if payload != nil {
			reqBody = bytes.NewReader(payload)
		}
		req, err := p.tokenRequest(withRateLimitInstallation(ctx, link.InstallationID), token, http.MethodPost, path, reqBody)
		if err != nil {
			return 0, "", err
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := p.do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return resp.StatusCode, string(b), nil
	})
	switch {
	case err != nil:
		return err
	case status < 200 || status >= 300:
		return actionsRefusal(status, body)
	}
	return nil
}

// ActionsRun is one GitHub Actions workflow run, as the runs list gives
// it: Status is queued, in_progress, waiting, requested, pending or
// completed; Path is its workflow file (".github/workflows/ci.yml").
type ActionsRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Path       string `json:"path"`
	WorkflowID int64  `json:"workflow_id"`
	Event      string `json:"event"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	HeadBranch string `json:"head_branch"`
	HeadSHA    string `json:"head_sha"`
	HTMLURL    string `json:"html_url"`
	// DisplayTitle is the run's name as its workflow's run-name set it: a
	// builder's workflow names the check request it answers
	// ("gitstack <request>").
	DisplayTitle string `json:"display_title"`
	// CheckSuiteID is the check suite the run's jobs report in.
	CheckSuiteID int64 `json:"check_suite_id"`
	// HeadRepository is the repository the run's commit came from: another
	// repository's for a fork's pull_request or pull_request_target run.
	HeadRepository *struct {
		ID int64 `json:"id"`
	} `json:"head_repository"`
	// Repository is the repository the run ran in.
	Repository struct {
		ID int64 `json:"id"`
	} `json:"repository"`
}

// ActionsRunLister lists the workflow runs on a commit: cancelling the CI
// GitStack started on a review's tip reads them. The github-mode and local
// providers implement it.
type ActionsRunLister interface {
	// ListActionsRuns lists the workflow runs whose head is sha, newest
	// first. ErrActionsForbidden when the installation can't read Actions.
	ListActionsRuns(ctx context.Context, link registry.GitHubLink, sha string) ([]ActionsRun, error)
}

// actionsRunsMaxPages bounds ListActionsRuns: one commit rarely has more
// than a page of runs. A busy default-branch tip (scheduled, issue and
// comment runs) can pass it, and the list then stops without an error, so
// ActionsSuiteFromFork asks for a suite the list left out by its id
// (actionsRunsForSuite).
const actionsRunsMaxPages = 5

func (p *gitHubProvider) ListActionsRuns(ctx context.Context, link registry.GitHubLink, sha string) ([]ActionsRun, error) {
	token, err := p.actionsToken(ctx, link)
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/repos/%s/%s/actions/runs?head_sha=%s&per_page=100", link.Owner, link.Repo, url.QueryEscape(sha))
	var out []ActionsRun
	err = p.pagedGet(ctx, link.InstallationID, token, path, actionsRunsMaxPages, func(body []byte) error {
		var page struct {
			WorkflowRuns []ActionsRun `json:"workflow_runs"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		out = append(out, page.WorkflowRuns...)
		return nil
	})
	var se *statusError
	if errors.As(err, &se) {
		return nil, actionsRefusal(se.Status, se.Body)
	}
	return out, err
}

// actionsRunsForSuite lists the workflow runs of the check suite suiteID:
// one page, as a suite holds one workflow run (and its re-run attempts).
// ErrActionsForbidden when the installation can't read Actions.
func (p *gitHubProvider) actionsRunsForSuite(ctx context.Context, link registry.GitHubLink, suiteID int64) ([]ActionsRun, error) {
	token, err := p.actionsToken(ctx, link)
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/repos/%s/%s/actions/runs?check_suite_id=%d&per_page=100", link.Owner, link.Repo, suiteID)
	var out []ActionsRun
	err = p.pagedGet(ctx, link.InstallationID, token, path, 1, func(body []byte) error {
		var page struct {
			WorkflowRuns []ActionsRun `json:"workflow_runs"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		out = append(out, page.WorkflowRuns...)
		return nil
	})
	var se *statusError
	if errors.As(err, &se) {
		return nil, actionsRefusal(se.Status, se.Body)
	}
	return out, err
}

// ActionsProvenance tells a fork's GitHub Actions runs from the repo's own:
// the webhook and the reconcile read it for each Actions check run, whose
// check suite carries the fork's branch name and no pull requests, so the
// suite alone can't say. The github-mode and local providers, and Swap,
// implement it.
type ActionsProvenance interface {
	// ActionsSuiteFromFork reports whether the Actions check suite suiteID
	// on commit sha ran a fork's code: its workflow run's head repository
	// is not the repo. A suite it can't look up is a fork's, with known
	// false: GitHub named no run of it yet, or the lookup failed, so a
	// later lookup may answer. GitHub lists a run a few seconds after it
	// starts, so a just-started run's first events often get no answer.
	ActionsSuiteFromFork(ctx context.Context, link registry.GitHubLink, sha string, suiteID int64) (fork, known bool)
}

// ActionsSuiteRunLister lists the workflow runs of one check suite: for a
// suite the commit's list (ActionsRunLister) does not name yet.
type ActionsSuiteRunLister interface {
	// ListActionsSuiteRuns lists the workflow runs of check suite suiteID,
	// on commit sha.
	ListActionsSuiteRuns(ctx context.Context, link registry.GitHubLink, sha string, suiteID int64) ([]ActionsRun, error)
}

// ListActionsSuiteRuns asks GitHub for the suite's runs by its id.
func (p *gitHubProvider) ListActionsSuiteRuns(ctx context.Context, link registry.GitHubLink, _ string, suiteID int64) ([]ActionsRun, error) {
	return p.actionsRunsForSuite(ctx, link, suiteID)
}

// actionsForkCacheMax bounds gitHubProvider.actionsFork: past it the cache
// starts over.
const actionsForkCacheMax = 10000

// runFromFork reports whether run ran another repository's commit than the
// one link names.
func runFromFork(run ActionsRun, link registry.GitHubLink) bool {
	return run.HeadRepository == nil || run.HeadRepository.ID != cmp.Or(run.Repository.ID, link.RepoID)
}

// ActionsSuiteFromFork reports whether suiteID ran a fork's code
// (suiteFromFork), listing the commit's workflow runs at most once.
func (p *gitHubProvider) ActionsSuiteFromFork(ctx context.Context, link registry.GitHubLink, sha string, suiteID int64) (fork, known bool) {
	listed := false
	return p.suiteFromFork(ctx, link, sha, suiteID, &listed)
}

// suiteFromFork answers from the cache when it can (a suite's provenance
// never changes). Otherwise, unless *listed says it already ran, it lists
// the workflow runs on sha once, caches every suite they name and sets
// *listed; one fork run makes its whole suite a fork's. A suite the list
// does not name (it stops at actionsRunsMaxPages, or failed) is asked for
// by its id (actionsRunsForSuite). A lookup that fails, or that names no
// run of the suite, answers fork, not known, and caches nothing.
func (p *gitHubProvider) suiteFromFork(ctx context.Context, link registry.GitHubLink, sha string, suiteID int64, listed *bool) (fork, known bool) {
	p.mu.Lock()
	fork, ok := p.actionsFork[suiteID]
	p.mu.Unlock()
	if ok {
		return fork, true
	}
	if !*listed {
		*listed = true
		runs, err := p.ListActionsRuns(ctx, link, sha)
		if err != nil {
			log.WarnContext(ctx, "actions runs list for a commit failed; asking for the suite by its id",
				"repo", link.Owner+"/"+link.Repo, "suite", suiteID, "err", err)
		}
		suites := p.cacheActionsFork(link, runs)
		if fork, ok := suites[suiteID]; ok {
			return fork, true
		}
	}
	runs, err := p.actionsRunsForSuite(ctx, link, suiteID)
	if err != nil {
		log.WarnContext(ctx, "actions suite provenance lookup failed; counting it a fork's",
			"repo", link.Owner+"/"+link.Repo, "suite", suiteID, "err", err)
		// Without Actions permission no later lookup answers either.
		return true, errors.Is(err, ErrActionsForbidden)
	}
	fork, ok = p.cacheActionsFork(link, runs)[suiteID]
	if !ok {
		log.InfoContext(ctx, "actions suite has no workflow run yet; counting it a fork's",
			"repo", link.Owner+"/"+link.Repo, "suite", suiteID)
		return true, false
	}
	return fork, true
}

// cacheActionsFork caches the provenance of every suite runs name, and
// returns it.
func (p *gitHubProvider) cacheActionsFork(link registry.GitHubLink, runs []ActionsRun) map[int64]bool {
	suites := map[int64]bool{}
	for _, run := range runs {
		if run.CheckSuiteID != 0 {
			suites[run.CheckSuiteID] = suites[run.CheckSuiteID] || runFromFork(run, link)
		}
	}
	if len(suites) == 0 {
		return suites
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.actionsFork == nil || len(p.actionsFork)+len(suites) > actionsForkCacheMax {
		p.actionsFork = map[int64]bool{}
	}
	for id, f := range suites {
		p.actionsFork[id] = f
	}
	return suites
}

// checkRunOrigin is what a check run says of where it ran: the app that
// made it and its check suite.
type checkRunOrigin struct {
	App   string
	Suite int64
}

// markForkRuns sets FromFork on each of out, whose origins[i] is run i's.
// A GitHub Actions run is a fork's when its workflow run is
// (suiteFromFork): the commit's runs are listed at most once per call, a
// suite the list leaves out is asked for by its id, and each suite's
// answer, a fail-closed one included, is kept for the rest of the call.
// Another app's run is a fork's when its suite is not one of the commit's
// own (ownCheckSuites, read only when such a run is present).
func (p *gitHubProvider) markForkRuns(ctx context.Context, link registry.GitHubLink, token, ref string, out []GitHubCheck, origins []checkRunOrigin) error {
	var own map[int64]bool
	listed := false
	seen := map[int64]bool{}
	for i := range out {
		if origins[i].App == "github-actions" {
			suite := origins[i].Suite
			fork, ok := seen[suite]
			if !ok {
				fork, _ = p.suiteFromFork(ctx, link, cmp.Or(out[i].CommitSHA, ref), suite, &listed)
				seen[suite] = fork
			}
			out[i].FromFork = fork
			continue
		}
		if own == nil {
			var err error
			if own, err = p.ownCheckSuites(ctx, link, token, ref); err != nil {
				return err
			}
		}
		out[i].FromFork = !own[origins[i].Suite]
	}
	return nil
}

// ActionsStep is one step of a GitHub Actions job: its number, the name the
// runner shows, and how it ended ("" while it runs).
type ActionsStep struct {
	Number     int    `json:"number"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// ActionsJobStepsReader reads a job's steps: the auto-revert watcher reads
// them to tell a failure in CI's setup from a real one. The github-mode
// and local providers implement it.
type ActionsJobStepsReader interface {
	// ActionsJobSteps lists the steps of the Actions job jobID (for Actions
	// a job's id is its check run's id). ErrNotActionsJob when there is no
	// such job (another CI app made the check run), ErrActionsForbidden when
	// the installation can't read Actions.
	ActionsJobSteps(ctx context.Context, link registry.GitHubLink, jobID int64) ([]ActionsStep, error)
}

func (p *gitHubProvider) ActionsJobSteps(ctx context.Context, link registry.GitHubLink, jobID int64) ([]ActionsStep, error) {
	var job struct {
		Steps []ActionsStep `json:"steps"`
	}
	path := fmt.Sprintf("/repos/%s/%s/actions/jobs/%d", link.Owner, link.Repo, jobID)
	status, body, err := p.actionsCall(ctx, link, func(token string) (int, string, error) {
		return p.getJSONBody(ctx, link.InstallationID, token, path, &job)
	})
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusNotFound:
		return nil, fmt.Errorf("%w (no job %d)", ErrNotActionsJob, jobID)
	case status != http.StatusOK:
		return nil, actionsRefusal(status, body)
	}
	return job.Steps, nil
}

// CheckRunHistory lists every check run GitHub kept for a commit, not just
// the newest per name: the auto-revert watcher reads it when the newest
// rows say nothing (a nightly run's skipped jobs over the run that really
// tested the commit). The github-mode and local providers implement it.
type CheckRunHistory interface {
	ListAllCheckRuns(ctx context.Context, link registry.GitHubLink, ref string) ([]GitHubCheck, error)
}

func (p *gitHubProvider) ListAllCheckRuns(ctx context.Context, link registry.GitHubLink, ref string) ([]GitHubCheck, error) {
	token, err := p.issueToken(ctx, link)
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/repos/%s/%s/commits/%s/check-runs?filter=all&per_page=100", link.Owner, link.Repo, url.PathEscape(ref))
	var out []GitHubCheck
	var origins []checkRunOrigin // where each run in out ran
	err = p.pagedGet(ctx, link.InstallationID, token, path, 10, func(body []byte) error {
		var raw struct {
			CheckRuns []struct {
				ID          int64  `json:"id"`
				Name        string `json:"name"`
				HeadSHA     string `json:"head_sha"`
				Status      string `json:"status"`
				Conclusion  string `json:"conclusion"`
				HTMLURL     string `json:"html_url"`
				StartedAt   string `json:"started_at"`
				CompletedAt string `json:"completed_at"`
				App         struct {
					Slug string `json:"slug"`
				} `json:"app"`
				CheckSuite struct {
					ID int64 `json:"id"`
				} `json:"check_suite"`
			} `json:"check_runs"`
		}
		if err := json.Unmarshal(body, &raw); err != nil {
			return err
		}
		for _, c := range raw.CheckRuns {
			sha := c.HeadSHA
			if sha == "" {
				sha = ref
			}
			out = append(out, GitHubCheck{
				ID: c.ID, CommitSHA: sha, Kind: "check_run", CheckName: c.Name,
				Status: c.Status, Conclusion: c.Conclusion, DetailsURL: c.HTMLURL,
				StartedAt: c.StartedAt, CompletedAt: c.CompletedAt, UpdatedAt: c.CompletedAt,
			})
			origins = append(origins, checkRunOrigin{App: c.App.Slug, Suite: c.CheckSuite.ID})
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	return out, p.markForkRuns(ctx, link, token, ref, out, origins)
}

// The local provider (GITSTACK_GH_APP_MODE=local, dev and tests) keeps a
// stand-in for Actions beside each local repo, in <owner>/<repo>.actions/:
// every check run counts as an Actions job of a run with the same id,
// unless its id is listed in "third-party" (one per line); a "forbidden"
// file makes the installation lack the permission; each re-run is
// appended to "reruns" as "<run id> failed" or "<run id> all", and each
// cancel to "cancels" as "<run id>", and each workflow dispatch to
// "dispatches" as "<workflow> <ref>".

func (p *localProvider) actionsDir(link registry.GitHubLink) string {
	return filepath.Join(p.root, link.Owner, link.Repo+".actions")
}

func (p *localProvider) actionsForbidden(link registry.GitHubLink) bool {
	_, err := os.Stat(filepath.Join(p.actionsDir(link), "forbidden"))
	return err == nil
}

func (p *localProvider) ActionsJobForCheckRun(_ context.Context, link registry.GitHubLink, checkRunID int64) (ActionsJob, error) {
	if body, err := os.ReadFile(filepath.Join(p.actionsDir(link), "third-party")); err == nil {
		for _, line := range strings.Fields(string(body)) {
			if line == strconv.FormatInt(checkRunID, 10) {
				return ActionsJob{}, ErrNotActionsJob
			}
		}
	}
	if p.actionsForbidden(link) {
		return ActionsJob{}, ErrActionsForbidden
	}
	return ActionsJob{JobID: checkRunID, RunID: checkRunID, RunAttempt: 1, RunCompleted: true}, nil
}

func (p *localProvider) RerunActionsRun(_ context.Context, link registry.GitHubLink, runID int64, failedOnly bool) error {
	if p.actionsForbidden(link) {
		return ErrActionsForbidden
	}
	dir := p.actionsDir(link)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "reruns"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	kind := "all"
	if failedOnly {
		kind = "failed"
	}
	_, err = fmt.Fprintf(f, "%d %s\n", runID, kind)
	return err
}

// ActionsJobSteps in local mode reads what a test leaves in
// <owner>/<repo>.actions/steps-<job id>.json (a JSON list of steps). A job
// with no such file has no steps to read (ErrNotActionsJob), so its failure
// counts as real; an empty list is a job that never got a runner.
func (p *localProvider) ActionsJobSteps(_ context.Context, link registry.GitHubLink, jobID int64) ([]ActionsStep, error) {
	if p.actionsForbidden(link) {
		return nil, ErrActionsForbidden
	}
	body, err := os.ReadFile(filepath.Join(p.actionsDir(link), fmt.Sprintf("steps-%d.json", jobID)))
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("%w (no steps recorded for job %d)", ErrNotActionsJob, jobID)
	}
	if err != nil {
		return nil, err
	}
	var out []ActionsStep
	return out, json.Unmarshal(body, &out)
}

// ListAllCheckRuns has no history in local mode beyond what a test leaves
// in <owner>/<repo>.actions/history-<sha>.json (a JSON list of checks).
func (p *localProvider) ListAllCheckRuns(_ context.Context, link registry.GitHubLink, ref string) ([]GitHubCheck, error) {
	body, err := os.ReadFile(filepath.Join(p.actionsDir(link), "history-"+ref+".json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []GitHubCheck
	return out, json.Unmarshal(body, &out)
}

// ListActionsRuns in local mode reads what a test leaves in
// <owner>/<repo>.actions/runs-<sha>.json (a JSON list of runs); a run a
// cancel named (the "cancels" log) reads as completed and cancelled.
func (p *localProvider) ListActionsRuns(_ context.Context, link registry.GitHubLink, sha string) ([]ActionsRun, error) {
	if p.actionsForbidden(link) {
		return nil, ErrActionsForbidden
	}
	dir := p.actionsDir(link)
	body, err := os.ReadFile(filepath.Join(dir, "runs-"+sha+".json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []ActionsRun
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	cancels, _ := os.ReadFile(filepath.Join(dir, "cancels"))
	for i := range out {
		for _, line := range strings.Fields(string(cancels)) {
			if line == strconv.FormatInt(out[i].ID, 10) {
				out[i].Status, out[i].Conclusion = "completed", "cancelled"
			}
		}
	}
	return out, nil
}

// ActionsSuiteFromFork in local mode reads the runs a test leaves in
// runs-<sha>.json, as the github-mode provider reads GitHub's list, with
// no cache: a suite none of them names, or a list it can't read, is a
// fork's, not known.
func (p *localProvider) ActionsSuiteFromFork(ctx context.Context, link registry.GitHubLink, sha string, suiteID int64) (fork, known bool) {
	runs, err := p.ListActionsSuiteRuns(ctx, link, sha, suiteID)
	if err != nil || len(runs) == 0 {
		return true, errors.Is(err, ErrActionsForbidden)
	}
	for _, run := range runs {
		fork = fork || runFromFork(run, link)
	}
	return fork, true
}

// ListActionsSuiteRuns in local mode is the runs of runs-<sha>.json in
// the suite.
func (p *localProvider) ListActionsSuiteRuns(ctx context.Context, link registry.GitHubLink, sha string, suiteID int64) ([]ActionsRun, error) {
	runs, err := p.ListActionsRuns(ctx, link, sha)
	if err != nil {
		return nil, err
	}
	var out []ActionsRun
	for _, run := range runs {
		if run.CheckSuiteID == suiteID {
			out = append(out, run)
		}
	}
	return out, nil
}

func (p *localProvider) CancelActionsRun(_ context.Context, link registry.GitHubLink, runID int64) error {
	if p.actionsForbidden(link) {
		return ErrActionsForbidden
	}
	dir := p.actionsDir(link)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "cancels"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%d\n", runID)
	return err
}

func (p *localProvider) DispatchWorkflow(ctx context.Context, link registry.GitHubLink, workflow, ref string) error {
	return p.DispatchWorkflowInputs(ctx, link, workflow, ref, nil)
}

// DispatchWorkflowInputs logs the dispatch to "dispatches" as
// DispatchWorkflow does, and a dispatch with inputs also to
// "dispatch-inputs", one JSON object per line ({workflow, ref, inputs}).
func (p *localProvider) DispatchWorkflowInputs(_ context.Context, link registry.GitHubLink, workflow, ref string, inputs map[string]string) error {
	if p.actionsForbidden(link) {
		return ErrActionsForbidden
	}
	dir := p.actionsDir(link)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "dispatches"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := fmt.Fprintf(f, "%s %s\n", workflow, ref); err != nil {
		return err
	}
	if len(inputs) == 0 {
		return nil
	}
	line, err := json.Marshal(map[string]any{"workflow": workflow, "ref": ref, "inputs": inputs})
	if err != nil {
		return err
	}
	g, err := os.OpenFile(filepath.Join(dir, "dispatch-inputs"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer g.Close()
	_, err = g.Write(append(line, '\n'))
	return err
}
