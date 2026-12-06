package checks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Results that answer check requests
// (docs/design/2026-12-05-policy-star-checks.md, decisions 8 and 9). A
// builder's report of a check a request listed is a Result, with the
// labels and findings it carries, kept per request and check. Only these
// gate under policy.star: a report from a run GitStack did not request
// with that request (a workflow's own trigger, a manual run) is in the
// checks table alone, as information.

// OutcomeError: the builder broke, or the check had not finished by its
// request's deadline. Only a Result has it.
const OutcomeError Outcome = "error"

// Finding severities.
const (
	SeverityHigh   = "high"
	SeverityMedium = "medium"
	SeverityLow    = "low"
)

// ValidSeverity reports whether s is a finding severity.
func ValidSeverity(s string) bool {
	return s == SeverityHigh || s == SeverityMedium || s == SeverityLow
}

// Finding is one thing a check found, as its builder reported it.
type Finding struct {
	// Key is the builder's stable id for the finding; a dismissal applies
	// to it while the review is open.
	Key      string `json:"key"`
	Severity string `json:"severity"`
	Path     string `json:"path,omitempty"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
	Detail   string `json:"detail,omitempty"`
}

// Result is a builder's newest report of one check one request listed.
type Result struct {
	RequestID string
	CheckName string
	RepoID    string
	// IntegrationID is the builder's id: the integration the request went
	// to, whatever reported it (for GitHub, the App's check run).
	IntegrationID string
	CommitSHA     string
	// Outcome is running, pass, fail, cancelled, skipped or error.
	Outcome Outcome
	// Labels are the reported labels the request declared for the check;
	// the rest were dropped.
	Labels     []string
	Findings   []Finding
	Summary    string
	URL        string
	ExternalID string
	// Updates counts the reports taken.
	Updates                           int
	StartedAt, CompletedAt, UpdatedAt string
}

// Finished reports whether the result says the check will report nothing
// more: anything but running.
func (r Result) Finished() bool { return r.Outcome != OutcomeRunning && r.Outcome != "" }

func resultFromRow(r db.CheckResult) Result {
	out := Result{RequestID: r.RequestID, CheckName: r.CheckName, RepoID: r.RepoID, IntegrationID: r.IntegrationID,
		CommitSHA: r.CommitSHA, Outcome: Outcome(r.Outcome), Summary: r.Summary, URL: r.URL, ExternalID: r.ExternalID,
		Updates: int(r.Updates), StartedAt: r.StartedAt, CompletedAt: r.CompletedAt, UpdatedAt: r.UpdatedAt}
	// Lists this server wrote; one it cannot read is empty.
	_ = json.Unmarshal([]byte(r.LabelsJSON), &out.Labels)
	_ = json.Unmarshal([]byte(r.FindingsJSON), &out.Findings)
	return out
}

// RecordResult records r unless the stored report of the same check of
// the same request is newer (a later UpdatedAt), and counts it in
// Updates. RequestID, CheckName, RepoID, IntegrationID and CommitSHA are
// required; an empty UpdatedAt is now. The caller has checked the request
// lists the check, dropped undeclared labels and cleaned the text.
func (s *Store) RecordResult(ctx context.Context, r Result) error {
	if r.RequestID == "" || r.CheckName == "" || r.RepoID == "" || r.IntegrationID == "" || r.CommitSHA == "" {
		return fmt.Errorf("checks: a result needs a request, check, repo, integration and commit")
	}
	if r.UpdatedAt == "" {
		r.UpdatedAt = Stamp(time.Now())
	}
	if r.Labels == nil {
		r.Labels = []string{}
	}
	if r.Findings == nil {
		r.Findings = []Finding{}
	}
	labels, err := json.Marshal(r.Labels)
	if err != nil {
		return err
	}
	findings, err := json.Marshal(r.Findings)
	if err != nil {
		return err
	}
	return s.qw.UpsertCheckResult(ctx, db.UpsertCheckResultParams{
		RequestID: r.RequestID, CheckName: r.CheckName, RepoID: r.RepoID, IntegrationID: r.IntegrationID, CommitSHA: r.CommitSHA,
		Outcome: string(r.Outcome), LabelsJSON: string(labels), FindingsJSON: string(findings), Summary: r.Summary, URL: r.URL,
		ExternalID: r.ExternalID, StartedAt: r.StartedAt, CompletedAt: r.CompletedAt, UpdatedAt: r.UpdatedAt,
	})
}

// ExpireResult marks a check of a request whose deadline passed as
// OutcomeError with summary, unless it already finished.
func (s *Store) ExpireResult(ctx context.Context, r Result, summary string, now time.Time) error {
	return s.qw.ExpireCheckResult(ctx, db.ExpireCheckResultParams{RequestID: r.RequestID, CheckName: r.CheckName, RepoID: r.RepoID,
		IntegrationID: r.IntegrationID, CommitSHA: r.CommitSHA, Summary: summary, Now: Stamp(now)})
}

// Result is request requestID's result for check name; false when the
// builder has reported none.
func (s *Store) Result(ctx context.Context, requestID, name string) (Result, bool, error) {
	r, err := s.q.GetCheckResult(ctx, db.GetCheckResultParams{RequestID: requestID, CheckName: name})
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, false, nil
	}
	if err != nil {
		return Result{}, false, err
	}
	return resultFromRow(r), true, nil
}

// ResultsForRequests answers "which results answer request X" for each
// of ids: the results of each request, by request id, sorted by check
// name.
func (s *Store) ResultsForRequests(ctx context.Context, ids []string) (map[string][]Result, error) {
	out := map[string][]Result{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.q.ListCheckResultsForRequests(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.RequestID] = append(out[r.RequestID], resultFromRow(r))
	}
	return out, nil
}

// RequestOf answers "is this result from a run GitStack requested" for c,
// a check reported on repoID: the request whose result is c (same commit,
// check name and integration, and the same run when c names one), false
// when c answers no request. A check the GitHub mirror reported
// (GitHubIntegration) answers a GitHub builder's request.
func (s *Store) RequestOf(ctx context.Context, repoID string, c Check) (string, bool, error) {
	id, err := s.q.RequestOfCheck(ctx, db.RequestOfCheckParams{RepoID: repoID, CommitSHA: c.CommitSHA, CheckName: c.CheckName,
		Integration: c.Integration, ExternalID: c.ExternalID})
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return id, true, nil
}
