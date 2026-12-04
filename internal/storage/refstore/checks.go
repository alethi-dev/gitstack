package refstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CheckBasis is what an integrity check's snapshot saw, for recording its
// result: how many compaction swaps the repo had had, and the generation
// of its check record.
type CheckBasis struct {
	Swaps      int64
	Generation int64
}

// CheckBasis reads the counters an integrity check run on this snapshot
// is judged by.
func (sn *Snapshot) CheckBasis(ctx context.Context) (CheckBasis, error) {
	var b CheckBasis
	err := sn.tx.QueryRow(ctx,
		`SELECT s.swaps, coalesce(c.generation, 0)
		 FROM repo_state s LEFT JOIN repo_checks c ON c.repo_id = s.repo_id
		 WHERE s.repo_id = $1`, sn.State.RepoID).Scan(&b.Swaps, &b.Generation)
	if err != nil {
		return CheckBasis{}, fmt.Errorf("refstore: check basis of %s: %w", sn.State.RepoID, err)
	}
	return b, nil
}

// RecordCheck stores a passing integrity check of the repo, run on a
// snapshot at version with basis. A full check counts as a 15-minute
// check too. It records nothing, and reports false, when a check has
// failed since that snapshot (the generation moved): an older pass that
// finishes late never undoes a newer failure.
func (s *Store) RecordCheck(ctx context.Context, repoID string, full bool, version int64, basis CheckBasis) (bool, error) {
	q := `INSERT INTO repo_checks (repo_id, generation, passed_version, passed_swaps, passed_at)
	      VALUES ($1, $2, $3, $4, now())
	      ON CONFLICT (repo_id) DO UPDATE SET passed_version = excluded.passed_version,
	        passed_swaps = excluded.passed_swaps, passed_at = excluded.passed_at
	      WHERE repo_checks.generation = excluded.generation`
	if full {
		q = `INSERT INTO repo_checks (repo_id, generation, passed_version, passed_swaps, passed_at, full_swaps, full_at)
		     VALUES ($1, $2, $3, $4, now(), $4, now())
		     ON CONFLICT (repo_id) DO UPDATE SET passed_version = excluded.passed_version,
		       passed_swaps = excluded.passed_swaps, passed_at = excluded.passed_at,
		       full_swaps = excluded.full_swaps, full_at = excluded.full_at
		     WHERE repo_checks.generation = excluded.generation`
	}
	tag, err := s.pool.Exec(ctx, q, repoID, basis.Generation, version, basis.Swaps)
	if err != nil {
		return false, fmt.Errorf("refstore: record check of %s: %w", repoID, err)
	}
	return tag.RowsAffected() == 1, nil
}

// FailCheck records a failed check: it raises the generation, so no pass
// from an earlier snapshot records after it, makes the 15-minute check
// due again, and withdraws every swap's coverage until a full check
// passes again, since the replaced packs may then be the only good copy.
func (s *Store) FailCheck(ctx context.Context, repoID string) error {
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO repo_checks (repo_id, generation) VALUES ($1, 1)
		 ON CONFLICT (repo_id) DO UPDATE SET generation = repo_checks.generation + 1,
		   passed_version = NULL, full_swaps = NULL`, repoID); err != nil {
		return fmt.Errorf("refstore: fail check of %s: %w", repoID, err)
	}
	return nil
}

// checkDueSQL is CheckDue's test over repo_state s and repo_checks c:
// no pass stands, a ref row changed after the version the last pass ran
// on, or compaction swapped packs since. A version bump that moved no ref
// (packs recorded ahead of their refs by AddPacks, a default branch
// change) does not make the check due: the check reads refs and the
// objects they reach, and the refs that will reach those packs make it
// due when they commit. The daily full check reads every pack anyway.
const checkDueSQL = `(c.passed_version IS NULL
	OR s.swaps > coalesce(c.passed_swaps, -1)
	OR EXISTS (SELECT 1 FROM repo_refs r WHERE r.repo_id = s.repo_id AND r.version > c.passed_version))`

// CheckDue reports whether the repo's 15-minute check is due: it never
// passed, a check failed since, a ref changed, or compaction swapped
// packs since the snapshot the last pass ran on (checkDueSQL).
func (s *Store) CheckDue(ctx context.Context, repoID string) (bool, error) {
	var due bool
	err := s.pool.QueryRow(ctx,
		`SELECT `+checkDueSQL+`
		 FROM repo_state s LEFT JOIN repo_checks c ON c.repo_id = s.repo_id
		 WHERE s.repo_id = $1`, repoID).Scan(&due)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("%w: %s", ErrRepoNotFound, repoID)
	}
	if err != nil {
		return false, fmt.Errorf("refstore: check due of %s: %w", repoID, err)
	}
	return due, nil
}
