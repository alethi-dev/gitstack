package newaccount

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// An account in its first seven days may make only so many lane pushes
// and comments a day; an older account, and a cap of 0, are not limited.
func TestNewAccountDailyCaps(t *testing.T) {
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	l := NewWithClock(dbtest.Open(t), Limits{Pushes: 2, Comments: 1}, clock)
	ctx := context.Background()
	fresh := &users.User{ULID: "01J000000000000000000000B2", CreatedAt: now.Add(-48 * time.Hour).Format(time.RFC3339)}
	old := &users.User{ULID: "01J000000000000000000000C3", CreatedAt: now.Add(-8 * 24 * time.Hour).Format(time.RFC3339)}

	for i := 0; i < 2; i++ {
		if err := l.Check(ctx, fresh, KindLanePush); err != nil {
			t.Fatalf("push %d: %v", i+1, err)
		}
		l.Record(ctx, fresh.ULID, KindLanePush, 1)
	}
	err := l.Check(ctx, fresh, KindLanePush)
	var capped *CapError
	if !errorsAs(err, &capped) || capped.Limit != 2 || capped.Kind != KindLanePush {
		t.Fatalf("third push: %v; want the cap", err)
	}
	if err := l.Check(ctx, fresh, KindComment); err != nil {
		t.Fatalf("comments count apart from pushes: %v", err)
	}
	for i := 0; i < 5; i++ {
		l.Record(ctx, old.ULID, KindLanePush, 1)
	}
	if err := l.Check(ctx, old, KindLanePush); err != nil {
		t.Fatalf("an account past its first week: %v", err)
	}
	// The next day starts again.
	now = now.Add(24 * time.Hour)
	if err := l.Check(ctx, fresh, KindLanePush); err != nil {
		t.Fatalf("next day: %v", err)
	}
	// A creation time that does not parse is treated as new.
	odd := &users.User{ULID: "01J000000000000000000000D4", CreatedAt: "t"}
	l.Record(ctx, odd.ULID, KindComment, 1)
	if err := l.Check(ctx, odd, KindComment); err == nil {
		t.Fatal("an account whose age is unknown was not capped")
	}
	off := NewWithClock(dbtest.Open(t), Limits{}, clock)
	off.Record(ctx, fresh.ULID, KindComment, 1)
	if err := off.Check(ctx, fresh, KindComment); err != nil {
		t.Fatalf("cap 0 is off: %v", err)
	}
	var nilLimiter *Limiter
	if err := nilLimiter.Check(ctx, fresh, KindComment); err != nil {
		t.Fatalf("a nil limiter limits nothing: %v", err)
	}
}

func errorsAs(err error, target **CapError) bool {
	ce, ok := err.(*CapError)
	if ok {
		*target = ce
	}
	return ok
}
