package githubinbound

import (
	"context"
	"fmt"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// TestProjectionRowsDieWithTheRegistryRow pins the schema-level guarantee the
// user-deletion cascade (#133) depends on: every gh_* projection table
// carries FOREIGN KEY (namespace, name) REFERENCES repos ON DELETE CASCADE,
// and db.Open runs with PRAGMA foreign_keys(1), so deleting the registry row
// purges the projected issues, comments, checks, review links, PRs, PR
// reviews, and PR review comments with it. If this test starts failing —
// a migration dropped the FK, or a connection path stopped enabling the
// pragma — a freed handle's next claimant would inherit the dead account's
// projected issue and PR bodies the moment they GitHub-link a same-named
// repo, and stale sync watermarks would corrupt incremental sync.
func TestProjectionRowsDieWithTheRegistryRow(t *testing.T) {
	sqlDB := dbtest.Open(t)
	rs := registry.NewSQLiteStore(sqlDB)
	gs := NewSQLiteStore(sqlDB)
	ctx := context.Background()

	seed := func(ns string) {
		t.Helper()
		if err := rs.Create(ctx, registry.Repo{
			ID:        repotest.ID(ns, "site"),
			Namespace: ns, Name: "site", OwnerULID: "01J000000000000000000000A0",
			CreatedAt: "t", Visibility: registry.VisibilityPrivate,
		}); err != nil {
			t.Fatalf("Create %s/site: %v", ns, err)
		}
		if err := gs.UpsertIssue(ctx, Issue{Namespace: ns, Name: "site", Number: 1, Title: "private plan"}); err != nil {
			t.Fatalf("UpsertIssue: %v", err)
		}
		if err := gs.UpsertComment(ctx, IssueComment{Namespace: ns, Name: "site", GitHubID: 11, IssueNumber: 1, Body: "secret"}); err != nil {
			t.Fatalf("UpsertComment: %v", err)
		}
		if err := gs.UpsertCheck(ctx, Check{Namespace: ns, Name: "site", CommitSHA: "deadbeef", CheckName: "ci"}); err != nil {
			t.Fatalf("UpsertCheck: %v", err)
		}
		if err := gs.UpsertPullRequest(ctx, PullRequest{Namespace: ns, Name: "site", Number: 2, Title: "wip feature"}); err != nil {
			t.Fatalf("UpsertPullRequest: %v", err)
		}
		if err := gs.UpsertPRReview(ctx, PRReview{Namespace: ns, Name: "site", GitHubID: 21, PRNumber: 2}); err != nil {
			t.Fatalf("UpsertPRReview: %v", err)
		}
		if err := gs.UpsertPRReviewComment(ctx, PRReviewComment{Namespace: ns, Name: "site", GitHubID: 31, PRNumber: 2, Body: "nit"}); err != nil {
			t.Fatalf("UpsertPRReviewComment: %v", err)
		}
	}
	seed("ghost")
	seed("bystander") // must survive ghost's deletion untouched

	if err := rs.Delete(ctx, "ghost", "site"); err != nil {
		t.Fatalf("registry Delete: %v", err)
	}

	tables := []string{
		"gh_issues", "gh_issue_comments", "gh_checks",
		"gh_pull_requests", "gh_pr_reviews", "gh_pr_review_comments",
	}
	for _, tbl := range tables {
		count := func(ns string) int {
			var n int
			q := fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE namespace = $1", tbl)
			if err := sqlDB.QueryRow(q, ns).Scan(&n); err != nil {
				t.Fatalf("count %s: %v", tbl, err)
			}
			return n
		}
		if n := count("ghost"); n != 0 {
			t.Errorf("%s: %d ghost rows survived the registry-row delete", tbl, n)
		}
		if n := count("bystander"); n == 0 {
			t.Errorf("%s: bystander rows vanished; cascade over-deleted", tbl)
		}
	}
}
