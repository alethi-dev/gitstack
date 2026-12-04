package plans

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// ErrNamespaceNotFound is returned by ResolveOwner when a namespace is neither a
// known user handle nor a known org handle.
var ErrNamespaceNotFound = errors.New("namespace not found")

// Owner identifies the account a namespace's plan is keyed by. A user
// namespace is owned by that user; an org namespace is its own billing
// identity, so its plan row lives under the org handle itself rather than
// redirecting to whichever user first imported it.
type Owner struct {
	Handle string // the canonical plan key: a user handle or an org handle
	Kind   string // "user" or "org": how the namespace resolved
}

// ManagedManual and ManagedStripe are the two account_plans.managed_by
// values. A manual row is a comp set by an admin (gsadmin / admin API) and
// is never overwritten by Stripe webhook processing; a stripe row follows
// its subscription.
const (
	ManagedManual = "manual"
	ManagedStripe = "stripe"
)

// Store reads and writes plan rows in account_plans, keyed by an account
// handle (user or org), and resolves namespaces to their plan identity.
type Store struct {
	q *db.Queries
}

// New wraps the app database (Postgres) handle. Pass the same *sql.DB the
// rest of the server uses.
func New(sqlDB *sql.DB) *Store {
	return &Store{q: db.New(sqlDB)}
}

// TierFor returns the tier stored under key, or TierFree when no row exists. key
// is a plan key (an Owner.Handle), not a raw namespace — resolve a namespace
// through ResolveOwner first.
func TierFor(ctx context.Context, q *db.Queries, key string) (Tier, error) {
	row, err := q.GetAccountPlan(ctx, key)
	if errors.Is(err, sql.ErrNoRows) {
		return TierFree, nil
	}
	if err != nil {
		return TierFree, err
	}
	return Tier(row.Tier), nil
}

// ResolveOwner maps a namespace to its plan identity. A user handle resolves
// to that user; an org handle resolves to the org itself — orgs are
// first-class billing accounts, so an org's plan never rides on the user who
// happened to import it first. Returns ErrNamespaceNotFound when ns is
// neither a user nor an org.
func ResolveOwner(ctx context.Context, q *db.Queries, ns string) (Owner, error) {
	if u, err := q.GetUserByHandle(ctx, ns); err == nil {
		return Owner{Handle: u.Handle, Kind: "user"}, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Owner{}, err
	}
	org, err := q.GetOrgNamespaceByHandle(ctx, ns)
	if errors.Is(err, sql.ErrNoRows) {
		return Owner{}, ErrNamespaceNotFound
	}
	if err != nil {
		return Owner{}, err
	}
	return Owner{Handle: org.Handle, Kind: "org"}, nil
}

// Tier returns the tier stored under key, or TierFree when no row exists.
func (s *Store) Tier(ctx context.Context, key string) (Tier, error) {
	return TierFor(ctx, s.q, key)
}

// ResolveOwner resolves a namespace to its plan identity using the store's DB.
func (s *Store) ResolveOwner(ctx context.Context, ns string) (Owner, error) {
	return ResolveOwner(ctx, s.q, ns)
}

// Set assigns a tier under key (a user or org handle) as a manual grant;
// insert or update. This is the admin/gsadmin path: manual rows are
// webhook-proof, so an admin comp never gets clobbered by Stripe state.
func (s *Store) Set(ctx context.Context, key string, tier Tier) error {
	return s.SetManaged(ctx, key, tier, ManagedManual)
}

// SetManaged assigns a tier under key with an explicit managed_by ("manual"
// or "stripe"); insert or update. Stripe webhook processing should call this
// directly with ManagedStripe rather than going through Set.
func (s *Store) SetManaged(ctx context.Context, key string, tier Tier, managedBy string) error {
	return s.q.UpsertAccountPlan(ctx, db.UpsertAccountPlanParams{
		Namespace: key,
		Tier:      string(tier),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		ManagedBy: managedBy,
	})
}

// ClearManual removes key's plan row when, and only when, it is a manual
// (staff-managed) row, and reports whether a row was removed. It is the way
// back to self-serve: a manual row at any tier makes the Stripe webhook skip
// the namespace and /buy refuse checkout, so without it an admin freeze or a
// retired comp would be a permanent dead end. Afterwards the namespace reads
// free and unmanaged and a checkout can drive it again. A Stripe-managed row
// is never removed here (removed=false): it follows its subscription.
func (s *Store) ClearManual(ctx context.Context, key string) (bool, error) {
	n, err := s.q.DeleteManualAccountPlan(ctx, key)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// Info returns the tier stored under key, who manages it, and whether an
// account_plans row exists for key at all. A missing row reports
// (TierFree, ManagedManual, false, nil) -- sensible tier/managedBy
// defaults, but exists=false is the only reliable signal that this is
// "never written" rather than an explicit admin row that happens to sit
// at (free, manual) (e.g. a fraud-freeze via `gsadmin plan set ns free`).
// Callers protecting manual grants must key off exists, not tier.
func (s *Store) Info(ctx context.Context, key string) (Tier, string, bool, error) {
	row, err := s.q.GetAccountPlan(ctx, key)
	if errors.Is(err, sql.ErrNoRows) {
		return TierFree, ManagedManual, false, nil
	}
	if err != nil {
		return TierFree, "", false, err
	}
	return Tier(row.Tier), row.ManagedBy, true, nil
}

// Plan is one stored plan row: its tier and who manages it.
type Plan struct {
	Tier      Tier
	ManagedBy string
}

// All returns every stored plan row in one read, keyed by plan key. A key
// with no row is absent; Info's defaults (free, manual) describe it.
func (s *Store) All(ctx context.Context) (map[string]Plan, error) {
	rows, err := s.q.ListAccountPlans(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Plan, len(rows))
	for _, r := range rows {
		out[r.Namespace] = Plan{Tier: Tier(r.Tier), ManagedBy: r.ManagedBy}
	}
	return out, nil
}
