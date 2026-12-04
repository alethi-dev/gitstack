package checks_test

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

func seedRepo(t *testing.T, q *db.Queries, ns, name string) string {
	t.Helper()
	id := repotest.ID(ns, name)
	if err := q.InsertRepo(context.Background(), db.InsertRepoParams{
		ID: id, Namespace: ns, Name: name, OwnerULID: "01OWNER",
		CreatedAt: "2026-11-22T00:00:00Z", Visibility: "private", DefaultBranch: "main",
	}); err != nil {
		t.Fatalf("seed repo: %v", err)
	}
	return id
}

// seedIntegration adds an active integration row, whose checks reads
// count (a removed or broken integration's do not).
func seedIntegration(t *testing.T, q *db.Queries, id, repoID string) {
	t.Helper()
	if err := q.InsertIntegration(context.Background(), db.InsertIntegrationParams{
		ID: id, RepoID: repoID, Kind: "buildkite", Job: "ci", RemoteID: id, SettingsJSON: "{}",
		SecretsSealed: []byte{0}, CreatedAt: "2026-11-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("seed integration: %v", err)
	}
}

func TestUpsertReadsBackPerIntegration(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoID := seedRepo(t, db.New(sqlDB), "acme", "site")
	seedIntegration(t, db.New(sqlDB), "01BK", repoID)
	s := checks.NewStore(sqlDB)

	for _, c := range []checks.Check{
		{RepoID: repoID, CommitSHA: "aaa", Integration: checks.GitHubIntegration, Kind: checks.KindGitHub, CheckName: "test", Outcome: checks.OutcomePass, UpdatedAt: "2026-11-22T00:00:01Z"},
		{RepoID: repoID, CommitSHA: "aaa", Integration: "01BK", Kind: checks.KindBuildkite, CheckName: "test", Outcome: checks.OutcomeRunning, URL: "https://buildkite.com/acme/test/builds/7", ExternalID: "7", UpdatedAt: "2026-11-22T00:00:01Z"},
		{RepoID: repoID, CommitSHA: "bbb", Integration: "01BK", Kind: checks.KindBuildkite, CheckName: "test", Outcome: checks.OutcomeFail, UpdatedAt: "2026-11-22T00:00:01Z"},
	} {
		if err := s.Upsert(ctx, c); err != nil {
			t.Fatalf("upsert: %v", err)
		}
	}
	got, err := s.ChecksForCommits(ctx, "acme", "site", []string{"aaa"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got["aaa"]) != 2 || len(got["bbb"]) != 0 {
		t.Fatalf("checks = %+v, want aaa's two rows only", got)
	}
	bk := got["aaa"][0]
	if bk.Integration != "01BK" || bk.Kind != checks.KindBuildkite || bk.Outcome != checks.OutcomeRunning ||
		bk.ExternalID != "7" || bk.Namespace != "acme" || bk.Name != "site" {
		t.Fatalf("buildkite row = %+v", bk)
	}

	// An older report never replaces a newer one; a newer one does.
	if err := s.Upsert(ctx, checks.Check{RepoID: repoID, CommitSHA: "aaa", Integration: "01BK", Kind: checks.KindBuildkite,
		CheckName: "test", Outcome: checks.OutcomeFail, UpdatedAt: "2026-11-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Upsert(ctx, checks.Check{RepoID: repoID, CommitSHA: "aaa", Integration: "01BK", Kind: checks.KindBuildkite,
		CheckName: "test", Outcome: checks.OutcomePass, ExternalID: "7", UpdatedAt: "2026-11-22T00:00:02Z"}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.ChecksForCommits(ctx, "acme", "site", []string{"aaa"})
	if o := got["aaa"][0].Outcome; o != checks.OutcomePass {
		t.Fatalf("outcome after newer pass = %q, want pass", o)
	}
}

func TestChecksForRepoCommitsNarrowsToPairs(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	a := seedRepo(t, q, "acme", "a")
	b := seedRepo(t, q, "acme", "b")
	s := checks.NewStore(sqlDB)
	for _, c := range []checks.Check{
		{RepoID: a, CommitSHA: "x", Integration: "github", Kind: "github", CheckName: "t", Outcome: checks.OutcomePass},
		{RepoID: a, CommitSHA: "y", Integration: "github", Kind: "github", CheckName: "t", Outcome: checks.OutcomePass},
		{RepoID: b, CommitSHA: "y", Integration: "github", Kind: "github", CheckName: "t", Outcome: checks.OutcomeFail},
	} {
		if err := s.Upsert(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ChecksForRepoCommits(ctx, []checks.RepoCommits{{Namespace: "acme", Name: "a", SHAs: []string{"x"}}, {Namespace: "acme", Name: "b", SHAs: []string{"y"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got[0]["x"]) != 1 || len(got[0]["y"]) != 0 || len(got[1]["y"]) != 1 || got[1]["y"][0].Outcome != checks.OutcomeFail {
		t.Fatalf("got %+v", got)
	}
}

func TestRunningAndDeleteIntegration(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoID := seedRepo(t, db.New(sqlDB), "acme", "site")
	seedIntegration(t, db.New(sqlDB), "01BK", repoID)
	seedIntegration(t, db.New(sqlDB), "01OTHER", repoID)
	s := checks.NewStore(sqlDB)
	old := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	for _, c := range []checks.Check{
		{RepoID: repoID, CommitSHA: "a", Integration: "01BK", Kind: "buildkite", CheckName: "p", Outcome: checks.OutcomeRunning, UpdatedAt: old},
		{RepoID: repoID, CommitSHA: "b", Integration: "01BK", Kind: "buildkite", CheckName: "p", Outcome: checks.OutcomePass, UpdatedAt: old},
		{RepoID: repoID, CommitSHA: "c", Integration: "01BK", Kind: "buildkite", CheckName: "p", Outcome: checks.OutcomeRunning},
		{RepoID: repoID, CommitSHA: "a", Integration: "01OTHER", Kind: "buildkite", CheckName: "p", Outcome: checks.OutcomeRunning, UpdatedAt: old},
	} {
		if err := s.Upsert(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	run, err := s.Running(ctx, "01BK", time.Now().Add(-time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(run) != 1 || run[0].CommitSHA != "a" || run[0].Namespace != "acme" {
		t.Fatalf("running = %+v, want only the old running row of 01BK", run)
	}
	if err := s.DeleteIntegration(ctx, "01BK"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.ChecksForCommits(ctx, "acme", "site", []string{"a", "b", "c"})
	if n := len(got["a"]) + len(got["b"]) + len(got["c"]); n != 1 || got["a"][0].Integration != "01OTHER" {
		t.Fatalf("after delete = %+v, want only 01OTHER's row", got)
	}
}

func TestUpsertRefusesIncompleteKey(t *testing.T) {
	s := checks.NewStore(dbtest.Open(t))
	if err := s.Upsert(context.Background(), checks.Check{CommitSHA: "a", Integration: "x", Kind: "k", CheckName: "n"}); err == nil {
		t.Fatal("upsert without a repo id succeeded")
	}
}

func TestRollUp(t *testing.T) {
	row := func(o checks.Outcome) checks.Check { return checks.Check{Outcome: o} }
	for _, tc := range []struct {
		in   []checks.Check
		want checks.State
	}{
		{nil, checks.StateNone},
		{[]checks.Check{row(checks.OutcomePass), row(checks.OutcomeSkipped)}, checks.StateSuccess},
		{[]checks.Check{row(checks.OutcomePass), row(checks.OutcomeRunning)}, checks.StatePending},
		{[]checks.Check{row(checks.OutcomeCancelled)}, checks.StatePending},
		{[]checks.Check{row(checks.OutcomeRunning), row(checks.OutcomeFail)}, checks.StateFailure},
	} {
		if got := checks.RollUp(tc.in); got != tc.want {
			t.Errorf("RollUp(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// On a tie a finished outcome stays: a late "running" never replaces it.
func TestUpsertTieKeepsTheResult(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoID := seedRepo(t, db.New(sqlDB), "acme", "site")
	seedIntegration(t, db.New(sqlDB), "01BK", repoID)
	s := checks.NewStore(sqlDB)
	at := "2026-11-22T10:00:00.000Z"
	for _, o := range []checks.Outcome{checks.OutcomePass, checks.OutcomeRunning} {
		if err := s.Upsert(ctx, checks.Check{RepoID: repoID, CommitSHA: "a", Integration: "01BK", Kind: "buildkite", CheckName: "ci", Outcome: o, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.ChecksForCommits(ctx, "acme", "site", []string{"a"})
	if got["a"][0].Outcome != checks.OutcomePass {
		t.Fatalf("outcome = %q, want pass", got["a"][0].Outcome)
	}
	if err := s.Upsert(ctx, checks.Check{RepoID: repoID, CommitSHA: "a", Integration: "01BK", Kind: "buildkite", CheckName: "ci", Outcome: checks.OutcomeFail, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ChecksForCommits(ctx, "acme", "site", []string{"a"}); got["a"][0].Outcome != checks.OutcomeFail {
		t.Fatalf("a later final outcome on a tie = %q, want fail", got["a"][0].Outcome)
	}
}
