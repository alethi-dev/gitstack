package githubinbound_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/db/migrations"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
)

// ghCheckMatrix is every kind, status and conclusion GitHub sends, plus an
// unknown conclusion, for comparing the SQL reading of them with Classify.
func ghCheckMatrix() []githubinbound.Check {
	var out []githubinbound.Check
	i := 0
	for _, kind := range []string{"check_run", "status"} {
		statuses := []string{"queued", "in_progress", "completed"}
		if kind == "status" {
			statuses = []string{""}
		}
		for _, status := range statuses {
			for _, conclusion := range []string{"", "success", "failure", "error", "pending", "timed_out", "action_required",
				"startup_failure", "cancelled", "stale", "skipped", "neutral", "brand_new"} {
				i++
				out = append(out, githubinbound.Check{
					Namespace: "acme", Name: "site", CommitSHA: fmt.Sprintf("c%03d", i), CheckName: "build",
					GitHubID: int64(i), Kind: kind, Status: status, Conclusion: conclusion,
					DetailsURL: "https://github.com/acme/site/runs/1", UpdatedAt: "2026-11-22T00:00:00Z",
				})
			}
		}
	}
	return out
}

func TestUpsertCheckProjectsNeutralRowAsClassify(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	s := githubinbound.NewPostgresStore(sqlDB)
	neutral := checks.NewStore(sqlDB)
	matrix := ghCheckMatrix()
	var shas []string
	for _, c := range matrix {
		if err := s.UpsertCheck(ctx, c); err != nil {
			t.Fatal(err)
		}
		shas = append(shas, c.CommitSHA)
	}
	got, err := neutral.ChecksForCommits(ctx, "acme", "site", shas)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range matrix {
		rows := got[c.CommitSHA]
		if len(rows) != 1 {
			t.Fatalf("%s: %d neutral rows, want 1", c.CommitSHA, len(rows))
		}
		r := rows[0]
		if want := githubinbound.Classify(c); r.Outcome != want {
			t.Errorf("kind=%s status=%q conclusion=%q: neutral outcome %q, Classify %q", c.Kind, c.Status, c.Conclusion, r.Outcome, want)
		}
		if r.Integration != checks.GitHubIntegration || r.Kind != checks.KindGitHub || r.CheckName != "build" ||
			r.URL != c.DetailsURL || r.ExternalID != githubinbound.NeutralRow(c).ExternalID {
			t.Errorf("neutral row = %+v", r)
		}
	}
}

func TestUpsertCheckOlderRunLeavesNeutralRow(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	s := githubinbound.NewPostgresStore(sqlDB)
	newer := githubinbound.Check{Namespace: "acme", Name: "site", CommitSHA: "abc", CheckName: "build", GitHubID: 20,
		Kind: "check_run", Status: "in_progress", UpdatedAt: "2026-11-22T00:00:01Z"}
	older := githubinbound.Check{Namespace: "acme", Name: "site", CommitSHA: "abc", CheckName: "build", GitHubID: 10,
		Kind: "check_run", Status: "completed", Conclusion: "cancelled", UpdatedAt: "2026-11-22T00:00:09Z"}
	for _, c := range []githubinbound.Check{newer, older} {
		if err := s.UpsertCheck(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := checks.NewStore(sqlDB).ChecksForCommits(ctx, "acme", "site", []string{"abc"})
	if len(got["abc"]) != 1 || got["abc"][0].Outcome != checks.OutcomeRunning || got["abc"][0].ExternalID != "20" {
		t.Fatalf("neutral = %+v, want run 20 still running", got["abc"])
	}

	// A prune of a name GitHub no longer reports drops its neutral row.
	if err := s.PruneChecksNotIn(ctx, "acme", "site", "abc", []string{"other"}); err != nil {
		t.Fatal(err)
	}
	got, _ = checks.NewStore(sqlDB).ChecksForCommits(ctx, "acme", "site", []string{"abc"})
	if len(got["abc"]) != 0 {
		t.Fatalf("neutral after prune = %+v, want none", got["abc"])
	}
}

// TestChecksMigrationBackfillMatchesClassify runs migration 00017's copy
// of gh_checks rows on rows written before it (raw inserts, so nothing
// projects them) and compares the result with Classify.
func TestChecksMigrationBackfillMatchesClassify(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	body, err := migrations.FS.ReadFile("00017_checks.sql")
	if err != nil {
		t.Fatal(err)
	}
	src := string(body)
	begin, end := strings.Index(src, "-- backfill begin"), strings.Index(src, "-- backfill end")
	if begin < 0 || end < begin {
		t.Fatal("00017_checks.sql has no backfill markers")
	}
	backfill := src[begin+len("-- backfill begin") : end]
	matrix := ghCheckMatrix()
	var shas []string
	for _, c := range matrix {
		if _, err := sqlDB.ExecContext(ctx, `INSERT INTO gh_checks (namespace, name, commit_sha, check_name, github_id, kind, status, conclusion, details_url, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			c.Namespace, c.Name, c.CommitSHA, c.CheckName, c.GitHubID, c.Kind, c.Status, c.Conclusion, c.DetailsURL, c.UpdatedAt); err != nil {
			t.Fatal(err)
		}
		shas = append(shas, c.CommitSHA)
	}
	if _, err := sqlDB.ExecContext(ctx, backfill); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	got, err := checks.NewStore(sqlDB).ChecksForCommits(ctx, "acme", "site", shas)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range matrix {
		if rows := got[c.CommitSHA]; len(rows) != 1 || rows[0].Outcome != githubinbound.Classify(c) {
			t.Errorf("kind=%s status=%q conclusion=%q: backfilled %+v, Classify %q", c.Kind, c.Status, c.Conclusion, rows, githubinbound.Classify(c))
		}
	}
}
