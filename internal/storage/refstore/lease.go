package refstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// DefaultLeaseTTL is how long a lease lives without a renewal.
const DefaultLeaseTTL = 30 * time.Second

// Lease is one holding of a repo's write lease. Epoch rises on every
// acquire, so an old holding can never pass for the current one.
type Lease struct {
	RepoID string
	Holder string
	Epoch  int64
}

// AcquireLease takes repo's write lease for holder (a server instance id)
// when it is free or expired:
//
//	UPDATE repo_state SET lease_holder = $me, lease_epoch = lease_epoch + 1,
//	  lease_expires = clock_timestamp() + interval '30 seconds'
//	WHERE repo_id = $1 AND (lease_holder IS NULL OR lease_expires < clock_timestamp())
//	RETURNING lease_epoch
//
// It does not wait: while another holding is live it fails with
// ErrLeaseHeld, and the caller retries. A deleted repo cannot be leased.
func (s *Store) AcquireLease(ctx context.Context, repoID, holder string, ttl time.Duration) (Lease, error) {
	l, _, err := s.AcquireLeaseState(ctx, repoID, holder, ttl)
	return l, err
}

// AcquireLeaseState is AcquireLease, also returning the repo's state as
// the same statement left it (what State would read): a write's first
// sync needs it, and no other writer can change it while the lease is
// held, so the sync does not read it again.
func (s *Store) AcquireLeaseState(ctx context.Context, repoID, holder string, ttl time.Duration) (Lease, State, error) {
	if holder == "" {
		return Lease{}, State{}, errors.New("refstore: lease holder is empty")
	}
	var epoch int64
	st := State{RepoID: repoID}
	err := s.pool.QueryRow(ctx,
		`UPDATE repo_state SET lease_holder = $2, lease_epoch = lease_epoch + 1,
		   lease_expires = clock_timestamp() + make_interval(secs => $3)
		 WHERE repo_id = $1 AND deleted_at IS NULL
		   AND (lease_holder IS NULL OR lease_expires < clock_timestamp())
		 RETURNING lease_epoch, version, default_branch, tombstone_horizon,
		   EXISTS (SELECT 1 FROM repo_push_pending p WHERE p.repo_id = $1)`, repoID, holder, leaseTTLArg(ttl)).
		Scan(&epoch, &st.Version, &st.DefaultBranch, &st.TombstoneHorizon, &st.PendingPushes)
	if errors.Is(err, pgx.ErrNoRows) {
		return Lease{}, State{}, s.whyNot(ctx, repoID, ErrLeaseHeld)
	}
	if err != nil {
		return Lease{}, State{}, fmt.Errorf("refstore: acquire lease on %s: %w", repoID, err)
	}
	return Lease{RepoID: repoID, Holder: holder, Epoch: epoch}, st, nil
}

// RenewLease extends l by ttl from now. It fails with ErrLeaseLost once l
// has expired or another holder has taken the lease: a late renewal never
// revives a lease, since an expired lease may already be someone else's.
func (s *Store) RenewLease(ctx context.Context, l Lease, ttl time.Duration) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE repo_state SET lease_expires = clock_timestamp() + make_interval(secs => $4)
		 WHERE repo_id = $1 AND lease_holder = $2 AND lease_epoch = $3 AND lease_expires > clock_timestamp()`,
		l.RepoID, l.Holder, l.Epoch, leaseTTLArg(ttl))
	if err != nil {
		return fmt.Errorf("refstore: renew lease on %s: %w", l.RepoID, err)
	}
	if tag.RowsAffected() == 0 {
		return s.whyLost(ctx, l)
	}
	return nil
}

// ReleaseLease frees l. It fails with ErrLeaseLost when l is no longer the
// repo's lease, in which case it changes nothing.
func (s *Store) ReleaseLease(ctx context.Context, l Lease) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE repo_state SET lease_holder = NULL, lease_expires = NULL
		 WHERE repo_id = $1 AND lease_holder = $2 AND lease_epoch = $3`,
		l.RepoID, l.Holder, l.Epoch)
	if err != nil {
		return fmt.Errorf("refstore: release lease on %s: %w", l.RepoID, err)
	}
	if tag.RowsAffected() == 0 {
		return s.whyLost(ctx, l)
	}
	return nil
}

// LeaseLive reports whether l is still the repo's current, unexpired
// lease. It changes nothing; the commit step uses it to tell a lost lease
// from a cache that is behind the truth under a live one.
func (s *Store) LeaseLive(ctx context.Context, l Lease) (bool, error) {
	var live bool
	err := s.pool.QueryRow(ctx,
		`SELECT lease_holder IS NOT DISTINCT FROM $2 AND lease_epoch = $3
		        AND coalesce(lease_expires > clock_timestamp(), false)
		 FROM repo_state WHERE repo_id = $1`, l.RepoID, l.Holder, l.Epoch).Scan(&live)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("%w: %s", ErrRepoNotFound, l.RepoID)
	}
	if err != nil {
		return false, fmt.Errorf("refstore: check lease on %s: %w", l.RepoID, err)
	}
	return live, nil
}

// leaseRow is a repo's lease columns as one statement read them, with
// the database's clock at that moment: Postgres's clock is the one every
// lease is judged by, so it is read with the row, not compared with ours.
type leaseRow struct {
	holder  *string
	epoch   int64
	expires *time.Time
	now     time.Time
}

// live reports whether the row holds l, unexpired.
func (r leaseRow) live(l Lease) bool {
	return r.holder != nil && *r.holder == l.Holder && r.epoch == l.Epoch &&
		r.expires != nil && r.expires.After(r.now)
}

// lost is ErrLeaseLost for l, saying how the row says it was lost. A
// takeover, a release and an expiry need different fixes, and an expiry
// that no holder had time to see (the database's clock jumped ahead) only
// shows as how long ago it expired.
func (r leaseRow) lost(l Lease) error {
	var why string
	switch {
	case r.epoch != l.Epoch && r.holder != nil && *r.holder == l.Holder:
		why = fmt.Sprintf("leased again by this holder at epoch %d", r.epoch)
	case r.epoch != l.Epoch && r.holder != nil:
		why = fmt.Sprintf("taken over: held by %s at epoch %d", *r.holder, r.epoch)
	case r.epoch != l.Epoch:
		why = fmt.Sprintf("taken over at epoch %d, and released since", r.epoch)
	case r.holder == nil:
		why = "released (by its holder, or by that holder's restart freeing its leases)"
	case *r.holder != l.Holder:
		why = fmt.Sprintf("held by %s", *r.holder)
	case r.expires == nil:
		why = "it has no expiry"
	case !r.expires.After(r.now):
		why = fmt.Sprintf("expired %s ago by the database's clock (at %s)",
			r.now.Sub(*r.expires).Round(time.Millisecond), r.expires.UTC().Format(time.RFC3339Nano))
	default:
		why = "the row shows it live now (did the database's clock move back?)"
	}
	return fmt.Errorf("%w: %s (epoch %d): %s", ErrLeaseLost, l.RepoID, l.Epoch, why)
}

// whyLost is ErrLeaseLost for l after a statement fenced on l changed
// nothing, saying how the lease stands now (leaseRow.lost). Nothing makes a
// lost lease live again (the epoch only rises), so what it reads is the
// loss, or what came after it.
func (s *Store) whyLost(ctx context.Context, l Lease) error {
	var r leaseRow
	err := s.pool.QueryRow(ctx,
		`SELECT lease_holder, lease_epoch, lease_expires, clock_timestamp() FROM repo_state WHERE repo_id = $1`,
		l.RepoID).Scan(&r.holder, &r.epoch, &r.expires, &r.now)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("%w: %s (epoch %d): the repo's row is gone", ErrLeaseLost, l.RepoID, l.Epoch)
	case err != nil:
		return fmt.Errorf("%w: %s (epoch %d) (reading why failed: %v)", ErrLeaseLost, l.RepoID, l.Epoch, err)
	}
	return r.lost(l)
}

// ReleaseHolderLeases frees every lease holder has, live or expired,
// whatever its epoch, and returns how many it freed. It is for a server
// starting under a persistent identity (one per storage core folder,
// which one live process at a time holds): any lease under that name
// belongs to a process of its that died, so waiting out the TTL protects nothing. The
// fence stays whole: a freed lease has no holder, so the dead holding's
// commits and renewals are refused, and the next acquire bumps the epoch,
// so they stay refused after it too.
func (s *Store) ReleaseHolderLeases(ctx context.Context, holder string) (int64, error) {
	if holder == "" {
		return 0, errors.New("refstore: lease holder is empty")
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE repo_state SET lease_holder = NULL, lease_expires = NULL WHERE lease_holder = $1`, holder)
	if err != nil {
		return 0, fmt.Errorf("refstore: release the leases of %s: %w", holder, err)
	}
	return tag.RowsAffected(), nil
}
