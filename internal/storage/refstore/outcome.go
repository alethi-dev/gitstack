package refstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ErrOutcomeMixed is Outcome's answer when the rows show neither req's old
// values nor its new ones: some refs moved and others did not, which one
// Commit transaction cannot leave. Something else changed them.
var ErrOutcomeMixed = errors.New("refstore: the rows hold neither the old values nor the new")

// Outcome answers whether req, a Commit whose answer never arrived (the
// connection dropped during its COMMIT, say), committed. It reads the
// rows req names, in one transaction that first waits on repo_state's row
// lock, so a transaction Postgres is still running when the client gave
// up has ended before the read.
//
// The evidence, most exact first: req's pack files (each upload's name
// is unique, so a pack row names this transaction) or its pending-push
// row; then the ref rows, which must all hold their new values (committed)
// or all their old ones (not). version is the version the transaction
// committed: the packs' seq, or the newest of the named rows'. Mixed rows
// are ErrOutcomeMixed; any other error leaves the answer unknown.
//
// Two answers are approximate. A request whose lines were all already
// done commits nothing (no pack row, no pending row, no version bump):
// with packs or a pending push it reads as not committed, so git aborts
// and the retry succeeds; without, its rows hold its new values and it
// reads as committed at the rows' own version. (The commit step reports
// every resolved commit as Changed.) And a refs-only match (no pack, no
// pending row) can be another holder's identical write, made after this
// lease was lost; version is then theirs.
func (s *Store) Outcome(ctx context.Context, req CommitRequest) (committed bool, version int64, err error) {
	repo := req.Lease.RepoID
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, 0, fmt.Errorf("refstore: outcome %s: %w", repo, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))

	var current int64
	switch err := tx.QueryRow(ctx, `SELECT version FROM repo_state WHERE repo_id = $1 FOR SHARE`, repo).Scan(&current); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, 0, fmt.Errorf("%w: %s", ErrRepoNotFound, repo)
	case err != nil:
		return false, 0, fmt.Errorf("refstore: outcome %s: %w", repo, err)
	}

	names := make([]string, len(req.Updates))
	for i, u := range req.Updates {
		names[i] = u.Name
	}
	rows, err := tx.Query(ctx,
		`SELECT name, coalesce(target, ''), version FROM repo_refs WHERE repo_id = $1 AND name = ANY($2)`, repo, names)
	if err != nil {
		return false, 0, fmt.Errorf("refstore: outcome %s: %w", repo, err)
	}
	type row struct {
		target  string
		version int64
	}
	stored := map[string]row{}
	var (
		name string
		r    row
	)
	if _, err := pgx.ForEachRow(rows, []any{&name, &r.target, &r.version}, func() error {
		stored[name] = r
		return nil
	}); err != nil {
		return false, 0, fmt.Errorf("refstore: outcome %s: %w", repo, err)
	}
	atNew, atOld := true, true
	var newest int64
	for _, u := range req.Updates {
		got := stored[u.Name]
		if got.target != u.New {
			atNew = false
		}
		if got.target != u.Old {
			atOld = false
		}
		newest = max(newest, got.version)
	}

	if len(req.Packs) > 0 {
		files := make([]string, len(req.Packs))
		for i, p := range req.Packs {
			files[i] = p.File
		}
		var seq *int64
		if err := tx.QueryRow(ctx, `SELECT max(seq) FROM repo_packs WHERE repo_id = $1 AND file = ANY($2)`, repo, files).Scan(&seq); err != nil {
			return false, 0, fmt.Errorf("refstore: outcome %s: %w", repo, err)
		}
		if seq != nil {
			return true, *seq, nil
		}
		return false, 0, nil
	}
	if req.Pending != nil {
		var found bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM repo_push_pending WHERE repo_id = $1 AND push = $2)`,
			repo, req.Pending.ID).Scan(&found); err != nil {
			return false, 0, fmt.Errorf("refstore: outcome %s: %w", repo, err)
		}
		if !found {
			return false, 0, nil
		}
		if atNew {
			return true, newest, nil
		}
		return true, current, nil
	}
	switch {
	case atOld:
		return false, 0, nil
	case atNew:
		return true, newest, nil
	}
	return false, 0, fmt.Errorf("%w: %s", ErrOutcomeMixed, repo)
}
