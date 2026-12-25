package registry

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// The highest review number the app's tables name for a repo, across pull
// requests, issue links, and reverted reviews and their reverts; other
// repos' rows do not count.
func TestHighestReviewNamed(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s := NewPostgresStore(sqlDB)
	for _, r := range []Repo{
		{ID: "01HV0000000000000000000RP1", Namespace: "acme", Name: "web", OwnerULID: "01HV0000000000000000000OWN", CreatedAt: "2026-10-20T00:00:00Z"},
		{ID: "01HV0000000000000000000RP2", Namespace: "acme", Name: "other", OwnerULID: "01HV0000000000000000000OWN", CreatedAt: "2026-10-20T00:00:00Z"},
	} {
		if err := s.Create(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if n, err := s.HighestReviewNamed(ctx, "acme", "web"); err != nil || n != 0 {
		t.Fatalf("with no rows: %d, %v", n, err)
	}
	for _, q := range []string{
		`INSERT INTO gh_pull_requests (namespace, name, number, review_id) VALUES ('acme', 'web', 1, 'R7')`,
		`INSERT INTO gh_pull_requests (namespace, name, number, review_id) VALUES ('acme', 'web', 2, '')`,
		`INSERT INTO reverted_reviews (namespace, name, review_id, revert_review_id, base_branch, red_sha, reverted_at)
		 VALUES ('acme', 'web', 'R9', 'R31', 'main', 'abc', '2026-10-20T00:00:00Z')`,
		`INSERT INTO gh_pull_requests (namespace, name, number, review_id) VALUES ('acme', 'other', 1, 'R99')`,
	} {
		if _, err := sqlDB.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if n, err := s.HighestReviewNamed(ctx, "acme", "web"); err != nil || n != 31 {
		t.Errorf("highest for acme/web = %d, %v; want R31, the revert", n, err)
	}
}
