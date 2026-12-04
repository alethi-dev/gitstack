// Package newaccount holds the rate limits on an account's first days:
// GitStack lets anyone sign up and send a fix in one sitting (a lane push, a
// comment), so instead of a waiting period a new account may do only so many
// of each a day. Counts are per account ULID and UTC day, in the app
// database (Postgres) table account_daily_usage.
package newaccount

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// Window is how long an account counts as new.
const Window = 7 * 24 * time.Hour

// Kind is what is counted.
type Kind string

const (
	// KindLanePush is an accepted push that moved only lanes.
	KindLanePush Kind = "lane_push"
	// KindComment is a comment or reply.
	KindComment Kind = "comment"
)

// Limits are the daily caps; 0 turns one off.
type Limits struct {
	Pushes   int // GITSTACK_NEW_ACCOUNT_DAILY_PUSHES
	Comments int // GITSTACK_NEW_ACCOUNT_DAILY_COMMENTS
}

// Limiter checks and records a new account's daily actions. A nil Limiter
// limits nothing.
type Limiter struct {
	q      *db.Queries
	limits Limits
	now    func() time.Time
}

// New returns a Limiter over the app database.
func New(sqlDB *sql.DB, limits Limits) *Limiter { return NewWithClock(sqlDB, limits, time.Now) }

// NewWithClock is New with an injected clock, for tests.
func NewWithClock(sqlDB *sql.DB, limits Limits, now func() time.Time) *Limiter {
	return &Limiter{q: db.New(sqlDB), limits: limits, now: now}
}

// CapError is a refused action: the account is new and did Limit of Kind
// today already.
type CapError struct {
	Kind  Kind
	Limit int
}

func (e *CapError) Error() string {
	what := "lane pushes"
	if e.Kind == KindComment {
		what = "comments"
	}
	return fmt.Sprintf("a new account may make %d %s a day in its first %d days; try again tomorrow", e.Limit, what, int(Window.Hours()/24))
}

// IsNew reports whether u is in its first Window. An account whose
// creation time does not parse counts as new: the limits fail closed.
func (l *Limiter) IsNew(u *users.User) bool {
	if l == nil || u == nil {
		return false
	}
	created, err := time.Parse(time.RFC3339, u.CreatedAt)
	if err != nil {
		return true
	}
	return l.now().Sub(created) < Window
}

func (l *Limiter) limit(kind Kind) int {
	if kind == KindComment {
		return l.limits.Comments
	}
	return l.limits.Pushes
}

func dayKey(t time.Time) string { return t.UTC().Format("2006-01-02") }

// Check returns a *CapError when u is new and has used today's allowance of
// kind, nil otherwise. A count that cannot be read refuses: it is a limit.
func (l *Limiter) Check(ctx context.Context, u *users.User, kind Kind) error {
	if l == nil || u == nil {
		return nil
	}
	limit := l.limit(kind)
	if limit <= 0 || !l.IsNew(u) {
		return nil
	}
	n, err := l.q.GetAccountDailyUsage(ctx, db.GetAccountDailyUsageParams{UserULID: u.ULID, Day: dayKey(l.now()), Kind: string(kind)})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read today's %s count: %w", kind, err)
	}
	if int(n) >= limit {
		return &CapError{Kind: kind, Limit: limit}
	}
	return nil
}

// Record counts n of kind for the account today, best-effort: a failure
// is logged. Called after the actions succeeded.
func (l *Limiter) Record(ctx context.Context, userULID string, kind Kind, n int) {
	if l == nil || userULID == "" || n <= 0 || l.limit(kind) <= 0 {
		return
	}
	if err := l.q.AddAccountDailyUsage(ctx, db.AddAccountDailyUsageParams{UserULID: userULID, Day: dayKey(l.now()), Kind: string(kind), N: int64(n)}); err != nil {
		log.WarnContext(ctx, "record new-account daily usage", "user", userULID, "kind", kind, "err", err)
	}
}

// Forget drops an account's counts, on account deletion.
func (l *Limiter) Forget(ctx context.Context, userULID string) error {
	if l == nil {
		return nil
	}
	return l.q.DeleteAccountDailyUsageForUser(ctx, userULID)
}
