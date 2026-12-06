package cirequests_test

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

func seed(t *testing.T) (*cirequests.Store, *time.Time, string) {
	t.Helper()
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	repoID := repotest.ID("acme", "site")
	if err := q.InsertRepo(ctx, db.InsertRepoParams{ID: repoID, Namespace: "acme", Name: "site", OwnerULID: "01OWNER",
		CreatedAt: "2026-11-22T00:00:00Z", Visibility: "private", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertIntegration(ctx, db.InsertIntegrationParams{ID: "01BK", RepoID: repoID, Kind: "buildkite", Job: "ci",
		SettingsJSON: "{}", SecretsSealed: []byte{0}, CreatedAt: "2026-11-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	return cirequests.NewStore(sqlDB, sqlDB).WithClock(func() time.Time { return now }), &now, repoID
}

func TestBackoff(t *testing.T) {
	for n, want := range map[int]time.Duration{0: 30 * time.Second, 1: 30 * time.Second, 2: time.Minute, 3: 2 * time.Minute, 20: time.Hour} {
		if got := cirequests.Backoff(n); got != want {
			t.Errorf("Backoff(%d) = %s, want %s", n, got, want)
		}
	}
}
