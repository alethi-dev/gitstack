package checks_test

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

func TestResultsAnswerTheirRequest(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	repoID := seedRepo(t, q, "acme", "site")
	seedIntegration(t, q, "01BK", repoID)
	reqs := cirequests.NewStore(sqlDB, sqlDB)
	req, err := reqs.EnqueueCheckRequest(ctx, cirequests.CheckRequest{RepoID: repoID, IntegrationID: "01BK", Target: connect.TargetReview,
		SHA: "aaa", ReviewID: "R1", Checks: []connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only"}}, {Name: "lint"}}})
	if err != nil {
		t.Fatal(err)
	}
	s := checks.NewStore(sqlDB)
	base := checks.Result{RequestID: req.ID, CheckName: "triage", RepoID: repoID, IntegrationID: "01BK", CommitSHA: "aaa"}

	running := base
	running.Outcome, running.ExternalID, running.StartedAt, running.UpdatedAt = checks.OutcomeRunning, "run-1", "t1", "2026-12-05T10:00:00.000000000Z"
	if err := s.RecordResult(ctx, running); err != nil {
		t.Fatal(err)
	}
	done := base
	done.Outcome, done.Labels, done.Summary, done.UpdatedAt = checks.OutcomePass, []string{"docs-only"}, "Docs only", "2026-12-05T10:05:00.000000000Z"
	done.Findings = []checks.Finding{{Key: "k1", Severity: checks.SeverityHigh, Path: "db/q.go", Line: 42, Message: "Query from input", Detail: "d"}}
	if err := s.RecordResult(ctx, done); err != nil {
		t.Fatal(err)
	}
	// An older report arriving late changes nothing but is not counted.
	if err := s.RecordResult(ctx, running); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Result(ctx, req.ID, "triage")
	if err != nil || !ok {
		t.Fatalf("Result = %v %v", ok, err)
	}
	if got.Outcome != checks.OutcomePass || got.Updates != 2 || got.ExternalID != "run-1" || got.StartedAt != "t1" ||
		len(got.Labels) != 1 || len(got.Findings) != 1 || got.Findings[0].Line != 42 || !got.Finished() {
		t.Fatalf("result = %+v", got)
	}

	// The deadline marks what has not finished, and leaves the rest.
	now := time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)
	lint := base
	lint.CheckName = "lint"
	if err := s.ExpireResult(ctx, lint, "timed out", now); err != nil {
		t.Fatal(err)
	}
	if err := s.ExpireResult(ctx, base, "timed out", now); err != nil {
		t.Fatal(err)
	}
	by, err := s.ResultsForRequests(ctx, []string{req.ID, "01OTHER"})
	if err != nil || len(by[req.ID]) != 2 || len(by["01OTHER"]) != 0 {
		t.Fatalf("results = %+v %v", by, err)
	}
	if l := by[req.ID][0]; l.CheckName != "lint" || l.Outcome != checks.OutcomeError {
		t.Fatalf("lint = %+v", l)
	}
	if tr := by[req.ID][1]; tr.Outcome != checks.OutcomePass {
		t.Fatalf("triage after the deadline = %+v", tr)
	}

	// The checks table's row of the same run answers the request; another
	// run's, or another builder's, does not.
	for _, tc := range []struct {
		c    checks.Check
		want bool
	}{
		{checks.Check{CommitSHA: "aaa", Integration: "01BK", CheckName: "triage", ExternalID: "run-1"}, true},
		{checks.Check{CommitSHA: "aaa", Integration: "01BK", CheckName: "triage"}, true},
		{checks.Check{CommitSHA: "aaa", Integration: "01BK", CheckName: "triage", ExternalID: "run-2"}, false},
		{checks.Check{CommitSHA: "aaa", Integration: "01OTHER", CheckName: "triage", ExternalID: "run-1"}, false},
		{checks.Check{CommitSHA: "aaa", Integration: checks.GitHubIntegration, CheckName: "triage"}, false},
		{checks.Check{CommitSHA: "bbb", Integration: "01BK", CheckName: "triage"}, false},
	} {
		id, ok, err := s.RequestOf(ctx, repoID, tc.c)
		if err != nil || ok != tc.want || (ok && id != req.ID) {
			t.Errorf("RequestOf(%+v) = %q %v %v, want %v", tc.c, id, ok, err, tc.want)
		}
	}
}
