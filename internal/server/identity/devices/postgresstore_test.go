package devices

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func TestPostgresStoreContract(t *testing.T) {
	runStoreContract(t, func(t *testing.T) Store { return NewPostgresStore(dbtest.Open(t)) })
}

type flakyDBTX struct {
	real     db.DBTX
	failExec bool
}

func (f *flakyDBTX) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if f.failExec {
		return nil, fmt.Errorf("injected exec failure")
	}
	return f.real.ExecContext(ctx, q, args...)
}
func (f *flakyDBTX) PrepareContext(ctx context.Context, q string) (*sql.Stmt, error) {
	return f.real.PrepareContext(ctx, q)
}
func (f *flakyDBTX) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return f.real.QueryContext(ctx, q, args...)
}
func (f *flakyDBTX) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return f.real.QueryRowContext(ctx, q, args...)
}

func TestTouchFailureDoesNotArmDebounce(t *testing.T) {
	sqlDB := dbtest.Open(t)
	flaky := &flakyDBTX{real: sqlDB}
	s := &PostgresStore{q: db.New(flaky), qw: db.New(flaky), lastTouchedAt: map[string]time.Time{}}

	dULID, _ := ulid.New()
	uULID, _ := ulid.New()
	base := time.Date(2026, 6, 12, 12, 0, 0, 0, time.UTC)
	if err := s.Create(context.Background(), Device{ULID: dULID, UserULID: uULID, Name: "n", TokenHash: "sha256:t",
		CreatedAt: base.Format(time.RFC3339)}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	flaky.failExec = true
	if err := s.Touch(context.Background(), dULID, base.Add(time.Second), "1.1.1.1"); err == nil {
		t.Fatal("Touch with failing exec: want error, got nil")
	}

	// Retry 1s later — well inside the 60s window. Because the failed
	// Touch must not arm the window, this one must land.
	flaky.failExec = false
	if err := s.Touch(context.Background(), dULID, base.Add(2*time.Second), "2.2.2.2"); err != nil {
		t.Fatalf("retry Touch: %v", err)
	}
	got, ok := s.ByULID(context.Background(), dULID)
	if !ok || got.LastSeenAt != base.Add(2*time.Second).Format(time.RFC3339) {
		t.Errorf("retry Touch did not land: %+v ok=%v", got, ok)
	}
}
