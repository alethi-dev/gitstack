// Package checks is the neutral record of CI results that core reads: the
// land gate, the review page, the dashboard, the stacks list and
// checkpolicy (docs/design/2026-10-03-connectors.md, CI checks). Each CI
// connector writes its results here in this shape; core never reads a
// connector's own tables.
package checks

import (
	"context"
	"strings"
	"time"
)

// Outcome is what one check row says about its commit, as its connector
// read it. The land gate, the review displays and the stacks list each map
// these to their own states, so they never disagree on what a result means.
type Outcome string

const (
	// OutcomePass: the check ran and passed.
	OutcomePass Outcome = "pass"
	// OutcomeFail: the check ran and failed.
	OutcomeFail Outcome = "fail"
	// OutcomeRunning: queued, scheduled or in progress.
	OutcomeRunning Outcome = "running"
	// OutcomeCancelled: the run was stopped before it finished, usually by
	// a newer run. It is no result, and a new run can replace it.
	OutcomeCancelled Outcome = "cancelled"
	// OutcomeStale: the service gave up on a run that never finished. No
	// result.
	OutcomeStale Outcome = "stale"
	// OutcomeSkipped: the run completed without testing anything. It
	// counts as passing, as GitHub's skipped and neutral conclusions always
	// have.
	OutcomeSkipped Outcome = "skipped"
)

// NoResult reports whether o says nothing about the commit because its run
// stopped without a verdict (cancelled or stale). The land gate counts such
// a check as not reported yet: never as a failure.
func (o Outcome) NoResult() bool {
	return o == OutcomeCancelled || o == OutcomeStale
}

// GitHubIntegration is the integration id of the checks GitHub reports
// through a repo's GitHub mirror (GitHub Actions and any other app that
// posts check runs or statuses there). It stands in for the repo's GitHub
// CI integration until mirror integrations are rows of their own.
const GitHubIntegration = "github"

// Connector kinds, the prefix a pinned policy name uses
// (`required = ["buildkite:deploy"]`). Each is the Kind of one connect.CI
// implementation; connect's tests keep the two lists the same.
const (
	KindGitHub    = "github"
	KindBuildkite = "buildkite"
	KindWebhook   = "webhook"
)

// Kinds are the connector kinds a policy name may be pinned to.
var Kinds = []string{KindGitHub, KindBuildkite, KindWebhook}

// ParseName splits a required check name from policy into the connector
// kind it is pinned to and the check's name: "buildkite:deploy" is the
// check deploy as Buildkite reports it. A name whose part before the
// first colon is not a connector kind (Kinds) is not pinned, so kind is
// "" and name is the whole of it, and every policy file from before
// pinning keeps its meaning: "ci: test" is the check "ci: test" from any
// integration.
func ParseName(required string) (kind, name string) {
	for _, k := range Kinds {
		if rest, ok := strings.CutPrefix(required, k+":"); ok {
			return k, rest
		}
	}
	return "", required
}

// Check is one integration's newest report of one check on one commit.
type Check struct {
	// RepoID is the repo's stable id. Writes need it; reads fill
	// Namespace and Name too.
	RepoID          string
	Namespace, Name string
	CommitSHA       string
	// Integration is the reporting integration's id (GitHubIntegration
	// for the GitHub mirror). It always comes from what authenticated the
	// report, never from the report itself.
	Integration string
	// Kind is the integration's connector kind (KindGitHub, ...).
	Kind      string
	CheckName string
	Outcome   Outcome
	// URL is the run's page on the service.
	URL string
	// ExternalID is the run's id on the service (a GitHub check run id, a
	// Buildkite build number), "" when it has none.
	ExternalID                        string
	StartedAt, CompletedAt, UpdatedAt string
	// Summary is one short line the builder reported with it, "" for
	// none.
	Summary string
	// FromFork: GitHub reported the run from a fork's code: a GitHub
	// Actions workflow run whose head repository is not the repo, or
	// another app's check suite on no branch of the repo. Its job came from
	// files the fork wrote. It is shown, and never
	// answers for a required check (checkpolicy.Matches). A connector's
	// checks, which GitStack asked for, never are.
	FromFork bool
	// RequestID is the check request the row answers, set only by a reader
	// that builds rows from a request's own results (the auto-revert
	// watcher's); "" on every row the checks table holds.
	RequestID string `json:",omitempty"`
}

// StampLayout is the layout of the times a connector writes to a row's
// updated_at: fixed width, so the text order the upsert compares is time
// order. RFC3339Nano trims trailing zeros, and "05.04Z" sorts after
// "05.041Z".
const StampLayout = "2006-01-02T15:04:05.000000000Z"

// Stamp is t in StampLayout, in UTC.
func Stamp(t time.Time) string { return t.UTC().Format(StampLayout) }

// RepoCommits is one repo's commits whose checks ChecksForRepoCommits
// reads.
type RepoCommits struct {
	Namespace, Name string
	SHAs            []string
}

// Reader is the read side core uses.
type Reader interface {
	// ChecksForCommits is the checks reported on each of shas in ns/name,
	// keyed by commit.
	ChecksForCommits(ctx context.Context, ns, name string, shas []string) (map[string][]Check, error)
	// ChecksForRepoCommits is ChecksForCommits for many repos in one read:
	// the checks of reqs[i]'s commits at index i.
	ChecksForRepoCommits(ctx context.Context, reqs []RepoCommits) ([]map[string][]Check, error)
}

// State is the rolled-up CI state of a commit.
type State string

const (
	StateNone    State = ""
	StatePending State = "pending"
	StateSuccess State = "success"
	StateFailure State = "failure"
)

// RollUp reduces a commit's checks to one state. Precedence: failure >
// pending > success > none. A run that stopped without a verdict
// (cancelled, stale) counts as pending: it is neither a pass nor a
// failure.
func RollUp(cs []Check) State {
	if len(cs) == 0 {
		return StateNone
	}
	state := StateSuccess
	for _, c := range cs {
		switch o := c.Outcome; {
		case o == OutcomeFail:
			return StateFailure
		case o == OutcomeRunning || o.NoResult():
			state = StatePending
		}
	}
	return state
}
