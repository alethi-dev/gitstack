package refstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Read-only views for an operator's debugging tools (gsadmin storage
// explain, doctor and history): the raw rows behind a repo's state. None
// of these writes; each is one plain query outside any lock.

// RepoRow is one repo_state row, lease included.
type RepoRow struct {
	RepoID           string
	Version          int64
	DefaultBranch    string
	TombstoneHorizon int64
	Swaps            int64
	DeletedAt        time.Time
	// LeaseHolder is "" when nobody holds the lease; LeaseLive is true
	// while it is unexpired by Postgres's clock.
	LeaseHolder  string
	LeaseEpoch   int64
	LeaseExpires time.Time
	LeaseLive    bool
}

const repoRowSelect = `SELECT repo_id, version, default_branch, tombstone_horizon, swaps, deleted_at,
	coalesce(lease_holder, ''), lease_epoch, lease_expires,
	lease_holder IS NOT NULL AND lease_expires > clock_timestamp()
	FROM repo_state`

func scanRepoRow(row pgx.Row) (RepoRow, error) {
	var (
		r                RepoRow
		deleted, expires *time.Time
	)
	err := row.Scan(&r.RepoID, &r.Version, &r.DefaultBranch, &r.TombstoneHorizon, &r.Swaps, &deleted,
		&r.LeaseHolder, &r.LeaseEpoch, &expires, &r.LeaseLive)
	r.DeletedAt, r.LeaseExpires = orZero(deleted), orZero(expires)
	return r, err
}

// RepoRow reads the repo's repo_state row; ErrRepoNotFound when it has
// none. A deleted repo is returned with DeletedAt set.
func (s *Store) RepoRow(ctx context.Context, repoID string) (RepoRow, error) {
	r, err := scanRepoRow(s.pool.QueryRow(ctx, repoRowSelect+` WHERE repo_id = $1`, repoID))
	if errors.Is(err, pgx.ErrNoRows) {
		return RepoRow{}, fmt.Errorf("%w: %s", ErrRepoNotFound, repoID)
	}
	if err != nil {
		return RepoRow{}, fmt.Errorf("refstore: repo row of %s: %w", repoID, err)
	}
	return r, nil
}

// HeldLeases lists every repo whose lease has a holder, live or expired.
func (s *Store) HeldLeases(ctx context.Context) ([]RepoRow, error) {
	rows, err := s.pool.Query(ctx, repoRowSelect+` WHERE lease_holder IS NOT NULL ORDER BY repo_id`)
	if err != nil {
		return nil, fmt.Errorf("refstore: held leases: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (RepoRow, error) { return scanRepoRow(r) })
	if err != nil {
		return nil, fmt.Errorf("refstore: held leases: %w", err)
	}
	return out, nil
}

// CheckRow is one repo_checks row. HasPassed is false while
// passed_version is NULL (no check stands passed), HasFull while
// full_swaps is NULL (coverage withdrawn, or never earned).
type CheckRow struct {
	Exists        bool
	Generation    int64
	HasPassed     bool
	PassedVersion int64
	PassedSwaps   int64
	PassedAt      time.Time
	HasFull       bool
	FullSwaps     int64
	FullAt        time.Time
}

// CheckRow reads the repo's repo_checks row; Exists is false without one.
func (s *Store) CheckRow(ctx context.Context, repoID string) (CheckRow, error) {
	var (
		c                CheckRow
		pv, ps, fs       *int64
		passedAt, fullAt *time.Time
	)
	err := s.pool.QueryRow(ctx,
		`SELECT generation, passed_version, passed_swaps, passed_at, full_swaps, full_at
		 FROM repo_checks WHERE repo_id = $1`, repoID).Scan(&c.Generation, &pv, &ps, &passedAt, &fs, &fullAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CheckRow{}, nil
	}
	if err != nil {
		return CheckRow{}, fmt.Errorf("refstore: check row of %s: %w", repoID, err)
	}
	c.Exists = true
	if pv != nil {
		c.HasPassed, c.PassedVersion = true, *pv
	}
	if ps != nil {
		c.PassedSwaps = *ps
	}
	if fs != nil {
		c.HasFull, c.FullSwaps = true, *fs
	}
	c.PassedAt, c.FullAt = orZero(passedAt), orZero(fullAt)
	return c, nil
}

// RefRow is one repo_refs row with its change time. Target "" is a
// tombstone.
type RefRow struct {
	Name    string
	Target  string
	Version int64
	Changed time.Time
}

// RefRows lists every ref row of the repo, tombstones included, by name.
func (s *Store) RefRows(ctx context.Context, repoID string) ([]RefRow, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT name, coalesce(target, ''), version, changed FROM repo_refs WHERE repo_id = $1 ORDER BY name`, repoID)
	if err != nil {
		return nil, fmt.Errorf("refstore: ref rows of %s: %w", repoID, err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (RefRow, error) {
		var rr RefRow
		err := r.Scan(&rr.Name, &rr.Target, &rr.Version, &rr.Changed)
		return rr, err
	})
	if err != nil {
		return nil, fmt.Errorf("refstore: ref rows of %s: %w", repoID, err)
	}
	return out, nil
}

// PackRow is one repo_packs row with its ages.
type PackRow struct {
	File         string
	Seq          int64
	Bytes        int64
	Objects      int
	Added        time.Time
	ReplacedBy   string
	ReplacedAt   time.Time
	ReplacedSwap int64
}

// PackRows lists every pack row of the repo, live and replaced, by seq.
func (s *Store) PackRows(ctx context.Context, repoID string) ([]PackRow, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT file, seq, bytes, objects, added, coalesce(replaced_by, ''), replaced_at, coalesce(replaced_swap, 0)
		 FROM repo_packs WHERE repo_id = $1 ORDER BY seq, file`, repoID)
	if err != nil {
		return nil, fmt.Errorf("refstore: pack rows of %s: %w", repoID, err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (PackRow, error) {
		var (
			p  PackRow
			at *time.Time
		)
		err := r.Scan(&p.File, &p.Seq, &p.Bytes, &p.Objects, &p.Added, &p.ReplacedBy, &at, &p.ReplacedSwap)
		p.ReplacedAt = orZero(at)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("refstore: pack rows of %s: %w", repoID, err)
	}
	return out, nil
}

// FileRecord is a file one of the storage's tables names: an upload
// record (repo_pack_uploads) or a sweep claim (repo_pack_sweeps).
type FileRecord struct {
	RepoID string
	File   string
	At     time.Time
}

// Uploads lists the upload records of the repo, or of every repo when
// repoID is "", oldest first.
func (s *Store) Uploads(ctx context.Context, repoID string) ([]FileRecord, error) {
	return s.fileRecords(ctx, `SELECT repo_id, file, started FROM repo_pack_uploads`, repoID, "started")
}

// Sweeps lists the sweep claims of the repo, or of every repo when repoID
// is "", oldest first.
func (s *Store) Sweeps(ctx context.Context, repoID string) ([]FileRecord, error) {
	return s.fileRecords(ctx, `SELECT repo_id, file, swept FROM repo_pack_sweeps`, repoID, "swept")
}

func (s *Store) fileRecords(ctx context.Context, q, repoID, at string) ([]FileRecord, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if repoID == "" {
		rows, err = s.pool.Query(ctx, q+` ORDER BY `+at+`, file`)
	} else {
		rows, err = s.pool.Query(ctx, q+` WHERE repo_id = $1 ORDER BY `+at+`, file`, repoID)
	}
	if err != nil {
		return nil, fmt.Errorf("refstore: file records: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (FileRecord, error) {
		var f FileRecord
		err := r.Scan(&f.RepoID, &f.File, &f.At)
		return f, err
	})
	if err != nil {
		return nil, fmt.Errorf("refstore: file records: %w", err)
	}
	return out, nil
}

// File accounts, as FileAccounts reports them.
const (
	AccountLive     = "live"
	AccountReplaced = "replaced"
	AccountUpload   = "upload"
	AccountSwept    = "swept"
)

// FileAccounts maps every pack file a row names to what names it, per
// repo: a live or replaced pack row, an upload record, or a sweep claim.
// A bucket file missing from it is unrecorded.
func (s *Store) FileAccounts(ctx context.Context) (map[string]map[string]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT repo_id, file, CASE WHEN replaced_by IS NULL THEN 'live' ELSE 'replaced' END FROM repo_packs
		 UNION ALL SELECT repo_id, file, 'upload' FROM repo_pack_uploads
		 UNION ALL SELECT repo_id, file, 'swept' FROM repo_pack_sweeps`)
	if err != nil {
		return nil, fmt.Errorf("refstore: file accounts: %w", err)
	}
	out := map[string]map[string]string{}
	var repo, file, account string
	if _, err := pgx.ForEachRow(rows, []any{&repo, &file, &account}, func() error {
		m := out[repo]
		if m == nil {
			m = map[string]string{}
			out[repo] = m
		}
		// A pack row outranks an upload record or a claim of the same file.
		if have, ok := m[file]; !ok || have == AccountUpload || have == AccountSwept {
			m[file] = account
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("refstore: file accounts: %w", err)
	}
	return out, nil
}

// OpenAnomalyCounts counts the open anomalies per repo.
func (s *Store) OpenAnomalyCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT repo_id, count(*) FROM repo_ref_anomalies WHERE resolved_at IS NULL GROUP BY repo_id`)
	if err != nil {
		return nil, fmt.Errorf("refstore: anomalies: %w", err)
	}
	out := map[string]int{}
	var (
		repo string
		n    int
	)
	if _, err := pgx.ForEachRow(rows, []any{&repo, &n}, func() error {
		out[repo] = n
		return nil
	}); err != nil {
		return nil, fmt.Errorf("refstore: anomalies: %w", err)
	}
	return out, nil
}

// Ping checks that Postgres answers.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.pool.Ping(ctx); err != nil {
		return fmt.Errorf("refstore: ping: %w", err)
	}
	return nil
}

// Queries an operator runs by hand (`mage storage psql "..."`), which the
// debugging views print as fixes. They live here because this package owns
// the tables; nothing runs them.
const (
	// BindingQuery shows the database's half of the bucket binding.
	BindingQuery = "SELECT * FROM storage_binding"
)

// ResolveAnomalyQuery marks anomaly id resolved, once an operator has
// restored the ref or confirmed the delete was meant.
func ResolveAnomalyQuery(id int64) string {
	return fmt.Sprintf("UPDATE repo_ref_anomalies SET resolved_at = now() WHERE id = %d AND resolved_at IS NULL", id)
}

// PurgedQuery shows whether the purge removed the repo (its repo_purged
// row), for a repo the app lists and the truth has no row for.
func PurgedQuery(repoID string) string {
	return "SELECT * FROM repo_purged WHERE repo_id = '" + strings.ReplaceAll(repoID, "'", "''") + "'"
}

// RepoStateQuery shows the repo's repo_state row.
func RepoStateQuery(repoID string) string {
	return "SELECT * FROM repo_state WHERE repo_id = '" + strings.ReplaceAll(repoID, "'", "''") + "'"
}
