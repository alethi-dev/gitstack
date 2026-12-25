package registry

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// ReviewNumbers is the store's read of the review numbers the app's tables
// name; PostgresStore implements it.
type ReviewNumbers interface {
	HighestReviewNamed(ctx context.Context, ns, name string) (int, error)
}

var _ ReviewNumbers = (*PostgresStore)(nil)

// HighestReviewNamed is the highest review number the app's own tables name
// for the repo ns/name (a pull request's review, an issue link, a reverted
// review or its revert), 0 when none does. The review data cutover raises
// the repo's review counter past it, so a number those rows hold is never
// handed out to a new review (docs/design/2026-10-20-review-data-in-
// postgres.md, Restore and rollback).
func (s *PostgresStore) HighestReviewNamed(ctx context.Context, ns, name string) (int, error) {
	return HighestReviewNamed(ctx, s.q, ns, name)
}

// HighestReviewNamed is PostgresStore.HighestReviewNamed over q, for a caller
// with the database and no store (gitstack-server reviews raise-counters).
func HighestReviewNamed(ctx context.Context, q *db.Queries, ns, name string) (int, error) {
	ids, err := q.ReviewIDsNamedByApp(ctx, db.ReviewIDsNamedByAppParams{Namespace: ns, Name: name})
	if err != nil {
		return 0, fmt.Errorf("review ids the app names for %s/%s: %w", ns, name, err)
	}
	high := 0
	for _, id := range ids {
		if n, err := strconv.Atoi(strings.TrimPrefix(id, "R")); err == nil && strings.HasPrefix(id, "R") && n > high {
			high = n
		}
	}
	return high, nil
}
