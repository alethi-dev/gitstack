package db_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// TestGitStackIssuesGivesEveryRepoATracker runs the GitStack issues
// migration (00028) over repos made before it: each gets one gitstack
// tracker answering to "I", with a ULID-shaped id and no secrets, and an
// issue counter at 0. Numbers then come from the counter, one per repo.
// Down removes the trackers and the tables.
func TestGitStackIssuesGivesEveryRepoATracker(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	if err := db.MigrateDownTo(ctx, sqlDB, 27); err != nil {
		t.Fatalf("down to 00027: %v", err)
	}
	q := db.New(sqlDB)
	for _, r := range []db.InsertRepoParams{
		{ID: "01AAAAAAAAAAAAAAAAAAAAAAAA", Namespace: "acme", Name: "one", OwnerULID: "O", CreatedAt: "t", Visibility: "public", DefaultBranch: "main"},
		{ID: "01BBBBBBBBBBBBBBBBBBBBBBBB", Namespace: "acme", Name: "two", OwnerULID: "O", CreatedAt: "t", Visibility: "private", DefaultBranch: "main"},
	} {
		if err := q.InsertRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Migrate(ctx, sqlDB); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rows, err := sqlDB.Query(`SELECT id, repo_id, settings_json, length(secrets_sealed) FROM integrations WHERE kind = 'gitstack' AND job = 'issues' ORDER BY repo_id`)
	if err != nil {
		t.Fatal(err)
	}
	var repos []string
	for rows.Next() {
		var id, repo, settings string
		var box int
		if err := rows.Scan(&id, &repo, &settings, &box); err != nil {
			t.Fatal(err)
		}
		if settings != `{"prefixes":"I"}` || box != 0 || !ulid.Valid(id) {
			t.Errorf("tracker of %s = %s %s %d", repo, id, settings, box)
		}
		repos = append(repos, repo)
	}
	rows.Close()
	if len(repos) != 2 {
		t.Fatalf("trackers for %v, want both repos", repos)
	}
	for i, want := range []int64{1, 2} {
		iss, err := q.InsertGitStackIssue(ctx, db.InsertGitStackIssueParams{RepoID: "01AAAAAAAAAAAAAAAAAAAAAAAA", Title: "t", AuthorID: "U", Now: "2026-11-24T00:00:00.000000Z"})
		if err != nil || iss.Number != want {
			t.Fatalf("issue %d = %+v, %v; want number %d", i+1, iss, err, want)
		}
	}
	if iss, err := q.InsertGitStackIssue(ctx, db.InsertGitStackIssueParams{RepoID: "01BBBBBBBBBBBBBBBBBBBBBBBB", Title: "t", AuthorID: "U", Now: "x"}); err != nil || iss.Number != 1 {
		t.Fatalf("the other repo's first issue = %+v, %v; want number 1", iss, err)
	}

	if err := db.MigrateDownTo(ctx, sqlDB, 27); err != nil {
		t.Fatalf("down: %v", err)
	}
	var n int
	if err := sqlDB.QueryRow(`SELECT count(*) FROM integrations WHERE kind = 'gitstack'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("gitstack trackers after down = %d, %v; want none", n, err)
	}
}
