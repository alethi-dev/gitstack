package adminstate

import (
	"context"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
	"github.com/alethi-dev/gitstack/internal/server/db"
)

// topNamespaceLimit caps the per-namespace breakdown in ActivityReport: the
// admin overview shows the heaviest namespaces, not the whole table.
const topNamespaceLimit = 5

// NamespaceOps is one namespace's git sync-op count for the report month.
type NamespaceOps struct {
	Namespace string `json:"namespace"`
	Ops       int64  `json:"ops"`
}

// ActivityReport aggregates recent usage for the operator overview: how many
// distinct users have been active (a device seen) in the trailing windows,
// how many accounts were created recently, and this month's git sync-op
// volume from sync_usage, total plus the heaviest namespaces.
type ActivityReport struct {
	ActiveUsers1d  int64 `json:"active_users_1d"`
	ActiveUsers7d  int64 `json:"active_users_7d"`
	ActiveUsers30d int64 `json:"active_users_30d"`

	NewUsers7d  int64 `json:"new_users_7d"`
	NewUsers30d int64 `json:"new_users_30d"`

	// Month is the UTC "YYYY-MM" bucket the op counts cover, the same key
	// syncmeter writes, so the report and the metering can never disagree
	// about which month "current" is.
	Month         string         `json:"month"`
	MonthOps      int64          `json:"month_ops"`
	TopNamespaces []NamespaceOps `json:"top_namespaces"`
}

// Activity computes the ActivityReport as of now. Windows are trailing
// 24h/7d/30d cutoffs; a user is active when a device of theirs was seen,
// a sign-in method used, or a browser session signed in within one
// (CountActiveUsersSince), the users list's Last seen.
func Activity(ctx context.Context, q *db.Queries, now time.Time) (ActivityReport, error) {
	cutoff := func(d time.Duration) string {
		return now.UTC().Add(-d).Format(time.RFC3339)
	}
	var rep ActivityReport
	var err error
	if rep.ActiveUsers1d, err = q.CountActiveUsersSince(ctx, cutoff(24*time.Hour)); err != nil {
		return ActivityReport{}, fmt.Errorf("count active users 1d: %w", err)
	}
	if rep.ActiveUsers7d, err = q.CountActiveUsersSince(ctx, cutoff(7*24*time.Hour)); err != nil {
		return ActivityReport{}, fmt.Errorf("count active users 7d: %w", err)
	}
	if rep.ActiveUsers30d, err = q.CountActiveUsersSince(ctx, cutoff(30*24*time.Hour)); err != nil {
		return ActivityReport{}, fmt.Errorf("count active users 30d: %w", err)
	}
	if rep.NewUsers7d, err = q.CountUsersCreatedSince(ctx, cutoff(7*24*time.Hour)); err != nil {
		return ActivityReport{}, fmt.Errorf("count new users 7d: %w", err)
	}
	if rep.NewUsers30d, err = q.CountUsersCreatedSince(ctx, cutoff(30*24*time.Hour)); err != nil {
		return ActivityReport{}, fmt.Errorf("count new users 30d: %w", err)
	}

	rep.Month = syncmeter.MonthKey(now)
	if rep.MonthOps, err = q.SumSyncOpsForMonth(ctx, rep.Month); err != nil {
		return ActivityReport{}, fmt.Errorf("sum sync ops: %w", err)
	}
	top, err := q.TopSyncNamespacesForMonth(ctx, db.TopSyncNamespacesForMonthParams{
		Month: rep.Month, Limit: topNamespaceLimit,
	})
	if err != nil {
		return ActivityReport{}, fmt.Errorf("top sync namespaces: %w", err)
	}
	for _, row := range top {
		rep.TopNamespaces = append(rep.TopNamespaces, NamespaceOps{Namespace: row.Namespace, Ops: row.Ops})
	}
	return rep, nil
}
