package refstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The daily storage jobs' schedules (storage_schedule): when each last
// ran, kept in Postgres so restarts do not reset them and two servers do
// not both run a job.

// Schedule names a daily job whose last run storage_schedule keeps.
type Schedule string

const (
	// ScheduleAudit is the bucket audit (repocache.Audit).
	ScheduleAudit Schedule = "audit"
	// ScheduleFullCheck is the full integrity check of every repo
	// (repocache.Checker.CheckAll).
	ScheduleFullCheck Schedule = "full_check"
	// ScheduleOrphanSweep, ScheduleTombstones and SchedulePurge are the
	// deleting jobs (repocache.Manager.MaintenanceJobs).
	ScheduleOrphanSweep Schedule = "orphan_sweep"
	ScheduleTombstones  Schedule = "tombstones"
	SchedulePurge       Schedule = "purge"
)

// Schedules lists every schedule, one row each.
var Schedules = []Schedule{ScheduleAudit, ScheduleFullCheck, ScheduleOrphanSweep, ScheduleTombstones, SchedulePurge}

// ErrUnknownSchedule is a schedule with no row: a name no migration made.
var ErrUnknownSchedule = errors.New("refstore: unknown schedule")

// ClaimSchedule claims job's next run when more than every has passed
// since its last run (by Postgres's clock), or it never ran: it records
// now as the last run and returns true with the run it replaced, which
// ReleaseSchedule puts back if the run fails. Otherwise it returns false.
// Two servers claiming at once cannot both win: the row lock orders them.
func (s *Store) ClaimSchedule(ctx context.Context, job Schedule, every time.Duration) (bool, *time.Time, error) {
	var (
		known, won bool
		prev       *time.Time
	)
	err := s.pool.QueryRow(ctx,
		`WITH old AS (SELECT last_run FROM storage_schedule WHERE name = $1 FOR UPDATE),
		 won AS (
		   UPDATE storage_schedule SET last_run = clock_timestamp() FROM old
		    WHERE storage_schedule.name = $1
		      AND (old.last_run IS NULL OR old.last_run < clock_timestamp() - make_interval(secs => $2))
		   RETURNING old.last_run)
		 SELECT EXISTS (SELECT 1 FROM old), EXISTS (SELECT 1 FROM won), (SELECT last_run FROM won)`,
		string(job), every.Seconds()).Scan(&known, &won, &prev)
	switch {
	case err != nil:
		return false, nil, fmt.Errorf("refstore: claim the %s run: %w", job, err)
	case !known:
		return false, nil, fmt.Errorf("%w: %s", ErrUnknownSchedule, job)
	}
	return won, prev, nil
}

// ReleaseSchedule puts back the last run a claim replaced, after a run
// that failed, so the job's next look runs it again.
func (s *Store) ReleaseSchedule(ctx context.Context, job Schedule, prev *time.Time) error {
	return s.setLastRun(ctx, job, `UPDATE storage_schedule SET last_run = $2 WHERE name = $1`, prev)
}

// RecordScheduleRun records now as job's last run, for a run an operator
// made by hand: the next scheduled one waits a full interval from now.
func (s *Store) RecordScheduleRun(ctx context.Context, job Schedule) error {
	return s.setLastRun(ctx, job, `UPDATE storage_schedule SET last_run = clock_timestamp() WHERE name = $1`)
}

func (s *Store) setLastRun(ctx context.Context, job Schedule, sql string, args ...any) error {
	tag, err := s.pool.Exec(ctx, sql, append([]any{string(job)}, args...)...)
	switch {
	case err != nil:
		return fmt.Errorf("refstore: set the %s run: %w", job, err)
	case tag.RowsAffected() == 0:
		return fmt.Errorf("%w: %s", ErrUnknownSchedule, job)
	}
	return nil
}

// LastScheduleRun is when job last ran (or was claimed, for a run under
// way); ok is false when it never did.
func (s *Store) LastScheduleRun(ctx context.Context, job Schedule) (at time.Time, ok bool, err error) {
	var last *time.Time
	err = s.pool.QueryRow(ctx, `SELECT last_run FROM storage_schedule WHERE name = $1`, string(job)).Scan(&last)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return time.Time{}, false, fmt.Errorf("%w: %s", ErrUnknownSchedule, job)
	case err != nil:
		return time.Time{}, false, fmt.Errorf("refstore: last %s run: %w", job, err)
	case last == nil:
		return time.Time{}, false, nil
	}
	return *last, true, nil
}
