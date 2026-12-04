package refstore

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/pressly/goose/v3"
)

// Each daily job's schedule: a claim wins once a day, a failed run
// releases its claim so the next look runs it again, a run by hand
// pushes the next one out, and the last run is readable. The jobs'
// schedules are independent. Its own database: the schedules are per
// database.
func TestSchedules(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, pgtest.Fresh(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	for _, job := range Schedules {
		if _, ok, err := s.LastScheduleRun(ctx, job); err != nil || ok {
			t.Fatalf("%s fresh: ran %v, %v", job, ok, err)
		}
	}
	won, prev, err := s.ClaimSchedule(ctx, ScheduleFullCheck, 24*time.Hour)
	if err != nil || !won || prev != nil {
		t.Fatalf("first claim: %v %v %v", won, prev, err)
	}
	if _, ran, err := s.LastScheduleRun(ctx, ScheduleAudit); err != nil || ran {
		t.Fatalf("the full check's claim moved the audit's schedule: %v %v", ran, err)
	}
	if won, _, err := s.ClaimSchedule(ctx, ScheduleFullCheck, 24*time.Hour); err != nil || won {
		t.Fatalf("a second claim the same day: %v %v", won, err)
	}
	if err := s.ReleaseSchedule(ctx, ScheduleFullCheck, prev); err != nil {
		t.Fatal(err)
	}
	if _, ran, err := s.LastScheduleRun(ctx, ScheduleFullCheck); err != nil || ran {
		t.Fatalf("a released first claim still reads as a run: %v %v", ran, err)
	}
	if won, _, err := s.ClaimSchedule(ctx, ScheduleFullCheck, 24*time.Hour); err != nil || !won {
		t.Fatalf("a claim after a release: %v %v", won, err)
	}
	last, ok, err := s.LastScheduleRun(ctx, ScheduleFullCheck)
	if err != nil || !ok || time.Since(last) > time.Minute {
		t.Fatalf("last run %v %v %v", last, ok, err)
	}
	time.Sleep(5 * time.Millisecond)
	won, prev, err = s.ClaimSchedule(ctx, ScheduleFullCheck, time.Millisecond)
	if err != nil || !won || prev == nil || !prev.Equal(last) {
		t.Fatalf("a claim once the interval passed: %v %v %v, want the last run %v", won, prev, err, last)
	}

	// A run by hand: the next claim waits a full interval from it.
	long := time.Now().Add(-48 * time.Hour)
	if err := s.ReleaseSchedule(ctx, ScheduleAudit, &long); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordScheduleRun(ctx, ScheduleAudit); err != nil {
		t.Fatal(err)
	}
	if won, _, err := s.ClaimSchedule(ctx, ScheduleAudit, 24*time.Hour); err != nil || won {
		t.Fatalf("a claim right after a run by hand: %v %v", won, err)
	}

	// Servers claiming at once: one wins.
	if err := s.ReleaseSchedule(ctx, ScheduleAudit, &long); err != nil {
		t.Fatal(err)
	}
	var (
		wg   sync.WaitGroup
		wins atomic.Int32
	)
	for range 8 {
		wg.Go(func() {
			won, _, err := s.ClaimSchedule(ctx, ScheduleAudit, 24*time.Hour)
			if err != nil {
				t.Error(err)
			}
			if won {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if n := wins.Load(); n != 1 {
		t.Fatalf("%d of 8 claims at once won, want 1", n)
	}

	// A name no migration made is an error, never a quiet "not due".
	if _, _, err := s.ClaimSchedule(ctx, "nightly", time.Hour); !errors.Is(err, ErrUnknownSchedule) {
		t.Fatalf("claim of an unknown schedule: %v", err)
	}
	if err := s.ReleaseSchedule(ctx, "nightly", nil); !errors.Is(err, ErrUnknownSchedule) {
		t.Fatalf("release of an unknown schedule: %v", err)
	}
	if _, _, err := s.LastScheduleRun(ctx, "nightly"); !errors.Is(err, ErrUnknownSchedule) {
		t.Fatalf("last run of an unknown schedule: %v", err)
	}
}

// The migration that made storage_schedule starts the audit's row from
// storage_audit, so a deployed audit keeps its day, and every other
// job's row from never.
func TestScheduleMigrationKeepsTheAuditsLastRun(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("pgx", pgtest.Fresh(t)) // refstore.go's stdlib import registers "pgx"
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"),
		goose.WithTableName(MigrationTable), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 14); err != nil {
		t.Fatal(err)
	}
	var audited time.Time
	if err := db.QueryRowContext(ctx,
		`UPDATE storage_audit SET last_run = clock_timestamp() - interval '3 hours' RETURNING last_run`).Scan(&audited); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 15); err != nil {
		t.Fatal(err)
	}
	var last sql.NullTime
	if err := db.QueryRowContext(ctx, `SELECT last_run FROM storage_schedule WHERE name = 'audit'`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if !last.Valid || !last.Time.Equal(audited) {
		t.Fatalf("the audit's row: %v, want %v", last, audited)
	}
	for _, job := range Schedules[1:] {
		if err := db.QueryRowContext(ctx, `SELECT last_run FROM storage_schedule WHERE name = $1`, string(job)).Scan(&last); err != nil {
			t.Fatalf("%s: %v", job, err)
		}
		if last.Valid {
			t.Fatalf("the %s row: %v, want never", job, last.Time)
		}
	}
}
