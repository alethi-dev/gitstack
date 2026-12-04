package githubinbound

import (
	"strconv"

	"github.com/alethi-dev/gitstack/internal/server/checks"
)

// Outcome is what one check row says about its commit: the neutral
// checks.Outcome. Classify is the one reading of GitHub's statuses and
// conclusions, and the projection into the neutral checks table
// (UpsertGitHubCheck) reads them the same way.
type Outcome = checks.Outcome

const (
	// OutcomePass: the check ran and passed.
	OutcomePass = checks.OutcomePass
	// OutcomeFail: the check ran and failed (failure, timed_out,
	// action_required, startup_failure; a status's failure or error).
	OutcomeFail = checks.OutcomeFail
	// OutcomeRunning: queued or in progress; a pending status.
	OutcomeRunning = checks.OutcomeRunning
	// OutcomeCancelled: the run was stopped before it finished, usually by
	// a newer run in the same concurrency group.
	OutcomeCancelled = checks.OutcomeCancelled
	// OutcomeStale: GitHub gave up on a run that never finished.
	OutcomeStale = checks.OutcomeStale
	// OutcomeSkipped: the run completed without testing anything: skipped,
	// neutral, or a conclusion GitHub adds later.
	OutcomeSkipped = checks.OutcomeSkipped
)

// Classify reads one check row.
func Classify(c Check) Outcome {
	if c.Kind == "status" {
		switch c.Conclusion {
		case "success":
			return OutcomePass
		case "failure", "error":
			return OutcomeFail
		case "pending", "":
			return OutcomeRunning
		}
		return OutcomeSkipped
	}
	if c.Status != "completed" {
		return OutcomeRunning
	}
	switch c.Conclusion {
	case "success":
		return OutcomePass
	case "failure", "timed_out", "action_required", "startup_failure":
		return OutcomeFail
	case "cancelled":
		return OutcomeCancelled
	case "stale":
		return OutcomeStale
	}
	return OutcomeSkipped
}

// Newest is checks with one row per check name: the newest run, the one
// with the larger GitHub id (a re-run or a later run always has a larger
// one), or the later updated_at when the ids can't tell (either is 0, or
// the rows are of different kinds). Rows keep the order of each name's
// first row. The store already keeps one row per name; this is for any
// source that hands over more.
func Newest(checks []Check) []Check {
	idx := make(map[string]int, len(checks))
	out := make([]Check, 0, len(checks))
	for _, c := range checks {
		i, ok := idx[c.CheckName]
		if !ok {
			idx[c.CheckName] = len(out)
			out = append(out, c)
			continue
		}
		if newer(c, out[i]) {
			out[i] = c
		}
	}
	return out
}

func newer(a, b Check) bool {
	if a.Kind == b.Kind && a.GitHubID > 0 && b.GitHubID > 0 && a.GitHubID != b.GitHubID {
		return a.GitHubID > b.GitHubID
	}
	return a.UpdatedAt >= b.UpdatedAt
}

// Neutral is cs as the neutral checks table holds them (UpsertGitHubCheck
// projects each row the same way): each name's newest run (Newest), read
// by Classify, as the repo's GitHub integration.
func Neutral(cs []Check) []checks.Check {
	newest := Newest(cs)
	out := make([]checks.Check, 0, len(newest))
	for _, c := range newest {
		out = append(out, NeutralRow(c))
	}
	return out
}

// NeutralRow is one row as the neutral checks table holds it. Its external
// id is a check run's id, or "status:<id>" for a commit status, so a
// reader can tell the two apart (only a check run can be re-run).
func NeutralRow(c Check) checks.Check {
	ext := ""
	if c.Kind == "status" {
		ext = "status:" + strconv.FormatInt(c.GitHubID, 10)
	} else if c.GitHubID > 0 {
		ext = strconv.FormatInt(c.GitHubID, 10)
	}
	return checks.Check{
		Namespace: c.Namespace, Name: c.Name, CommitSHA: c.CommitSHA,
		Integration: checks.GitHubIntegration, Kind: checks.KindGitHub, CheckName: c.CheckName,
		Outcome: Classify(c), URL: c.DetailsURL, ExternalID: ext,
		StartedAt: c.StartedAt, CompletedAt: c.CompletedAt, UpdatedAt: c.UpdatedAt, FromFork: c.FromFork,
	}
}

// NeutralByCommit is Neutral for each commit's checks.
func NeutralByCommit(by map[string][]Check) map[string][]checks.Check {
	out := make(map[string][]checks.Check, len(by))
	for sha, cs := range by {
		out[sha] = Neutral(cs)
	}
	return out
}
