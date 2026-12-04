package refstore

import (
	"context"
	"fmt"
	"time"
)

// HealthCounts is what the server_health event reads from the storage's
// tables every minute: the counts an alert fires on.
type HealthCounts struct {
	// Mismatched counts the repos the checks say are wrong now: a live
	// repo whose last failed integrity check stands (RepoRecord.
	// CheckFailing), and any repo with an open anomaly.
	Mismatched int
	// CheckOldest is how long ago the live repo checked longest ago last
	// passed an integrity check of either speed; a repo never checked
	// counts from its first pack, and one with no packs not at all. Zero
	// when no repo counts.
	CheckOldest time.Duration
}

// HealthCounts reads the counts in one round trip. Every table it reads
// is small (a row per repo or pack), so it stays cheap as the repos
// grow; it never reads repo_refs.
func (s *Store) HealthCounts(ctx context.Context) (HealthCounts, error) {
	var (
		c      HealthCounts
		oldest float64
	)
	// The check-failing test is RepoRecord.CheckFailing in SQL: a
	// failed full check stands until a full check passes after it, a
	// failed connectivity check until any check passes after it.
	err := s.pool.QueryRow(ctx,
		`SELECT
		   (SELECT count(*) FROM (
		      SELECT sh.repo_id FROM repo_shadow sh
		        LEFT JOIN repo_state s ON s.repo_id = sh.repo_id
		        LEFT JOIN repo_checks c ON c.repo_id = sh.repo_id
		       WHERE s.deleted_at IS NULL
		         AND sh.check_failed_at IS NOT NULL AND
		             CASE WHEN sh.check_kind = 'full'
		                  THEN c.full_at IS NULL OR c.full_at <= sh.check_failed_at
		                  ELSE c.passed_at IS NULL OR c.passed_at <= sh.check_failed_at END
		      UNION
		      SELECT repo_id FROM repo_ref_anomalies WHERE resolved_at IS NULL) m),
		   (SELECT coalesce(max(extract(epoch FROM clock_timestamp() - coalesce(c.passed_at,
		              (SELECT min(p.added) FROM repo_packs p WHERE p.repo_id = s.repo_id)))), 0)::float8
		      FROM repo_state s LEFT JOIN repo_checks c ON c.repo_id = s.repo_id
		     WHERE s.deleted_at IS NULL)`).
		Scan(&c.Mismatched, &oldest)
	if err != nil {
		return HealthCounts{}, fmt.Errorf("refstore: health counts: %w", err)
	}
	c.CheckOldest = time.Duration(max(oldest, 0) * float64(time.Second))
	return c, nil
}
