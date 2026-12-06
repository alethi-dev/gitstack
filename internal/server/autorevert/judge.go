// Package autorevert is the post-land watcher of the landing model's "land
// first, test after, revert on red" (docs/design/2026-10-17-auto-revert-on-red.md).
// When a land fails a check its base branch's push(p) asked for with
// on_fail = "revert" (docs/design/2026-12-05-policy-star-checks.md), it
// re-runs the check once, finds the land that broke the branch, and
// reverts that land through the existing Revert operation, landing the
// revert itself. A check without on_fail only reports, and a base branch
// whose push(p) is broken never reverts.
//
// The decisions are pure functions (Judge, judgeRetry, judgeCursor,
// culpritAction); Watcher gathers their inputs, keeps the durable state in
// Store, and carries the decisions out.
package autorevert

import (
	"sort"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
)

// Verdict is a commit's required checks taken together.
type Verdict string

const (
	// VerdictGreen: every required check passed.
	VerdictGreen Verdict = "green"
	// VerdictRed: at least one required check failed.
	VerdictRed Verdict = "red"
	// VerdictPending: none failed, and at least one is still running.
	VerdictPending Verdict = "pending"
	// VerdictNoResult: none failed or runs, and at least one never reported, or
	// was cancelled (a newer land's run superseded it) or went stale.
	VerdictNoResult Verdict = "no_result"
)

// Result is one check's latest outcome.
type Result string

const (
	Pass    Result = "pass"
	Fail    Result = "fail"
	Running Result = "running"
	// Cancelled is a run that was stopped before it finished, usually by a
	// newer push in the same concurrency group. It is no result, but one a
	// re-run can replace.
	Cancelled Result = "cancelled"
	// Unknown is any other completed run that says nothing either way:
	// skipped, neutral, stale.
	Unknown Result = "unknown"
	// SetupFail is a failed run that failed only while setting up, before
	// it built or tested anything (FailedInSetup). Like Cancelled it is no
	// result, and a re-run can replace it. Classify never returns it: only
	// the job's steps tell it apart from Fail (markSetup).
	SetupFail Result = "setup_fail"
)

// CheckRun is one required check's latest row for a commit, from any
// integration (the neutral checks table). Name is the policy's required
// name, pinned or not. Kind is, for GitHub's rows, "check_run" or "status"
// (a commit status, which no Actions re-run can repeat), and for any other
// integration its connector kind. GitHubID is a GitHub check run's id;
// Integration and ExternalID name the run on any other service, and
// Completed is when it finished, which tells a re-run apart from the
// original where the service keeps the id (a Buildkite job retry keeps
// the build number). Red rows written before Integration was kept are
// GitHub's.
type CheckRun struct {
	Name        string `json:"name"`
	Kind        string `json:"kind,omitempty"`
	Result      Result `json:"result"`
	GitHubID    int64  `json:"github_id,omitempty"`
	URL         string `json:"url,omitempty"`
	Integration string `json:"integration,omitempty"`
	ExternalID  string `json:"external_id,omitempty"`
	// CheckName is the name the integration reported, when Name is pinned
	// to a kind ("buildkite:test" reports "test").
	CheckName string `json:"check_name,omitempty"`
	Completed string `json:"completed,omitempty"`
	// SHA is the commit the run tested.
	SHA string `json:"sha,omitempty"`
	// Request is the check request the run answers (every run a red
	// judges answers one: RequestedRows); a re-run asks it again through a
	// new request.
	Request string `json:"request,omitempty"`
}

// GitHub reports whether the run is one GitHub reported.
func (r CheckRun) GitHub() bool {
	return r.Integration == "" || r.Integration == checks.GitHubIntegration
}

// sameRun reports whether r and o are the same run: the same GitHub check
// run, or the same run on another service, finished at the same time.
func (r CheckRun) sameRun(o CheckRun) bool {
	if r.Request != "" || o.Request != "" {
		return r.Request == o.Request && r.Completed == o.Completed
	}
	if r.GitHubID > 0 || o.GitHubID > 0 {
		return r.GitHubID == o.GitHubID
	}
	return r.Integration == o.Integration && r.ExternalID == o.ExternalID && r.Completed == o.Completed
}

// statusPrefix starts the external id of a GitHub commit status in the
// checks table; a check run's is its bare id.
const statusPrefix = "status:"

// runOf is c, a checks row, as the CheckRun of required name.
func runOf(name string, c checks.Check) CheckRun {
	run := CheckRun{Name: name, Result: Classify(c), URL: c.URL, Integration: c.Integration, ExternalID: c.ExternalID,
		CheckName: c.CheckName, Completed: c.CompletedAt, Kind: c.Kind, SHA: c.CommitSHA, Request: c.RequestID}
	if c.Integration == checks.GitHubIntegration {
		run.Kind = "check_run"
		if strings.HasPrefix(c.ExternalID, statusPrefix) {
			run.Kind = "status"
		} else if id, err := strconv.ParseInt(c.ExternalID, 10, 64); err == nil {
			run.GitHubID = id
		}
	}
	return run
}

// newerRun reports whether a is a later run than b of the same check.
func newerRun(a, b CheckRun, ac, bc checks.Check) bool {
	if a.GitHubID > 0 && b.GitHubID > 0 {
		return a.GitHubID > b.GitHubID
	}
	return ac.UpdatedAt > bc.UpdatedAt
}

// Judgement is a commit's verdict and the required checks behind it.
type Judgement struct {
	Verdict Verdict
	// Checks has one entry per required check that reported, by name.
	Checks map[string]CheckRun
	// Failing are the required checks that failed, sorted by name.
	Failing []CheckRun
	// NoResult are the required checks whose run was cancelled or failed
	// in setup, sorted by name: what a probe re-runs.
	NoResult []CheckRun
	// Setup are the required checks that failed only in setup, sorted by
	// name. They are in NoResult too, never in Failing.
	Setup []CheckRun
	// Complete: no required check is still running.
	Complete bool
}

// RequiredPolicy is the check policy of a red: the required checks as they
// were when it opened, so a later policy change can't turn every commit
// green under it.
func RequiredPolicy(names []string) checkpolicy.Policy {
	return checkpolicy.Policy{Enabled: len(names) > 0, Required: names}
}

// Classify reads one check row's outcome, the reading the land gate
// shares, except that anything but a success or a failure is no result
// here. A cancelled or stale run is not a failure: a land burst cancels
// the runs below its newest tip, and that says nothing about the commits
// it skipped. A skipped run is not a pass either: the nightly scheduled
// run reports its jobs skipped on the branch tip, over the rows of the run
// that really tested it.
func Classify(c checks.Check) Result {
	switch c.Outcome {
	case checks.OutcomePass:
		return Pass
	case checks.OutcomeFail:
		return Fail
	case checks.OutcomeRunning:
		return Running
	case checks.OutcomeCancelled:
		return Cancelled
	}
	// stale, skipped, and anything added later.
	return Unknown
}

// Judge is the verdict on one commit's checks under the repo's required
// checks. A policy with checks off or no required names judges every
// commit green: there is nothing to react to.
//
// A required name matches the rows of every integration that reports it
// (checkpolicy.Matches: "buildkite:test" only Buildkite's), as the land
// gate reads them. Of one integration's rows the newer decides; when two
// integrations report it, a failing one decides, else the newer.
func Judge(p checkpolicy.Policy, rows []checks.Check) Judgement {
	j := Judgement{Verdict: VerdictGreen, Checks: map[string]CheckRun{}, Complete: true}
	if !p.Enabled || len(p.Required) == 0 {
		return j
	}
	from := map[string]checks.Check{}
	for _, name := range p.Required {
		for _, c := range rows {
			if !checkpolicy.Matches(name, c) {
				continue
			}
			run := runOf(name, c)
			if prev, ok := j.Checks[name]; ok {
				newer := newerRun(run, prev, c, from[name])
				switch {
				case prev.Integration == run.Integration && !newer:
					continue
				case prev.Integration != run.Integration && prev.Result == Fail && run.Result != Fail:
					continue
				case prev.Integration != run.Integration && !(run.Result == Fail && prev.Result != Fail) && !newer:
					continue
				}
			}
			j.Checks[name], from[name] = run, c
		}
	}
	j.settle(p.Required)
	return j
}

// settle sets the judgement's lists and verdict from Checks.
func (j *Judgement) settle(required []string) {
	j.Failing, j.NoResult, j.Setup = nil, nil, nil
	running, unknown := false, false
	for _, name := range required {
		run, ok := j.Checks[name]
		switch {
		case !ok:
			unknown = true
		case run.Result == Fail:
			j.Failing = append(j.Failing, run)
		case run.Result == Running:
			running = true
		case run.Result == Cancelled:
			unknown = true
			j.NoResult = append(j.NoResult, run)
		case run.Result == SetupFail:
			unknown = true
			j.NoResult = append(j.NoResult, run)
			j.Setup = append(j.Setup, run)
		case run.Result == Unknown:
			unknown = true
		}
	}
	j.Complete = !running
	for _, l := range [][]CheckRun{j.Failing, j.NoResult, j.Setup} {
		sort.Slice(l, func(a, b int) bool { return l[a].Name < l[b].Name })
	}
	j.Verdict = VerdictGreen
	switch {
	case len(j.Failing) > 0:
		j.Verdict = VerdictRed
	case running:
		j.Verdict = VerdictPending
	case unknown:
		j.Verdict = VerdictNoResult
	}
}

// markSetup is j with the failing checks named in setup counted as failed
// in setup: no result, not a failure. A judgement whose every failure was
// in setup is no longer red.
func markSetup(p checkpolicy.Policy, j Judgement, setup map[string]bool) Judgement {
	if len(setup) == 0 {
		return j
	}
	checks := make(map[string]CheckRun, len(j.Checks))
	for name, run := range j.Checks {
		if run.Result == Fail && setup[name] {
			run.Result = SetupFail
		}
		checks[name] = run
	}
	j.Checks = checks
	j.settle(p.Required)
	return j
}

// failed are the checks a re-run of j's failures asks about: the real
// failures and those in setup, by name.
func (j Judgement) failed() []CheckRun {
	out := append(append([]CheckRun(nil), j.Failing...), j.Setup...)
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// silentGitHub reports whether c is a GitHub check run that completed
// skipped or neutral: it says nothing about the commit.
func silentGitHub(c checks.Check) bool {
	return c.Integration == checks.GitHubIntegration && c.Outcome == checks.OutcomeSkipped && !strings.HasPrefix(c.ExternalID, statusPrefix)
}

// silentRequired are the reported check names of required checks whose
// newest row is a GitHub check run that completed skipped or neutral. Only
// GitHub keeps a commit's full history (CheckHistory).
func silentRequired(p checkpolicy.Policy, rows []checks.Check) []string {
	if !p.Enabled {
		return nil
	}
	var out []string
	for _, c := range rows {
		if !silentGitHub(c) {
			continue
		}
		for _, n := range p.Required {
			if checkpolicy.Matches(n, c) {
				out = append(out, c.CheckName)
				break
			}
		}
	}
	return out
}

// withHistory is rows with each silent required check (silentRequired)
// replaced by the latest completed success or failure under its name in
// all, a commit's full check history. A name with none keeps its row.
func withHistory(p checkpolicy.Policy, rows, all []checks.Check) []checks.Check {
	silent := map[string]bool{}
	for _, n := range silentRequired(p, rows) {
		silent[n] = true
	}
	id := func(c checks.Check) int64 { n, _ := strconv.ParseInt(c.ExternalID, 10, 64); return n }
	best := map[string]checks.Check{}
	for _, c := range all {
		if !silent[c.CheckName] || c.Integration != checks.GitHubIntegration || strings.HasPrefix(c.ExternalID, statusPrefix) {
			continue
		}
		if r := Classify(c); r != Pass && r != Fail {
			continue
		}
		b, ok := best[c.CheckName]
		if !ok || c.CompletedAt > b.CompletedAt || (c.CompletedAt == b.CompletedAt && id(c) > id(b)) {
			best[c.CheckName] = c
		}
	}
	out := make([]checks.Check, 0, len(rows))
	for _, c := range rows {
		if b, ok := best[c.CheckName]; ok && silent[c.CheckName] && silentGitHub(c) {
			b.RepoID, b.Namespace, b.Name, b.CommitSHA = c.RepoID, c.Namespace, c.Name, c.CommitSHA
			c = b
		}
		out = append(out, c)
	}
	return out
}
