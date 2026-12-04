package refstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Update moves one ref: from Old to New, only if the ref still holds Old.
// "" stands for "absent" on either side, so Old "" is a create and New ""
// a delete.
type Update struct {
	Name string `json:"name"`
	Old  string `json:"old,omitempty"`
	New  string `json:"new,omitempty"`
}

// Pack is a pack file a commit's objects were uploaded in.
type Pack struct {
	// File is the upload's name, <pack checksum>-<ulid>. The bucket holds
	// it as repos/<repo>/packs/<File>.pack and .idx.
	File    string
	Bytes   int64
	Objects int
}

// PendingPush is a receive-pack transaction's record that post-receive
// has work left for it (docs: "A push").
type PendingPush struct {
	// ID is a fresh ULID per ref transaction.
	ID string
	// Refs are the ref lines git committed.
	Refs []Update
	// Env is the push's environment that its post-receive reads (who
	// pushed, the push's id, the repo), for whoever finishes that work
	// later.
	Env map[string]string
}

// CommitRequest is one ref transaction.
type CommitRequest struct {
	// Lease is the repo's write lease; Commit refuses unless it is the
	// repo's current, unexpired lease (rule 5).
	Lease   Lease
	Updates []Update
	// Packs were uploaded before Commit was called (rule 2).
	Packs []Pack
	// Pending is set for receive-pack's own transactions only.
	Pending *PendingPush
}

// CommitResult says what a commit did.
type CommitResult struct {
	// Version is the repo's version after the commit.
	Version int64
	// Changed is false when every update was already in place (a line
	// git sent twice; see TestPackedRefDeleteCallsTheHookTwice in
	// internal/gitbehavior): nothing was written and Version did not move.
	Changed bool
}

// Commit applies one ref transaction as the design's commit step, step 7:
//
//	BEGIN;
//	SELECT lease_holder, lease_epoch FROM repo_state
//	  WHERE repo_id = $1 FOR UPDATE;          -- must be ours, else abort
//	UPDATE repo_state SET version = $v WHERE repo_id = $1;  -- $v: version + 1
//	-- per ref line ($new is null for a delete):
//	INSERT INTO repo_refs (repo_id, name, target, version)
//	  VALUES ($1, $ref, $new, $v)
//	  ON CONFLICT (repo_id, name) DO UPDATE
//	    SET target = excluded.target, version = excluded.version
//	    WHERE repo_refs.target IS NOT DISTINCT FROM $old;  -- 0 rows: abort
//	INSERT INTO repo_packs (...) VALUES (...);
//	INSERT INTO repo_push_pending (...) VALUES (...);  -- receive-pack only
//	COMMIT;
//
// in four round trips: BEGIN with the fencing lock; the compare, with the
// sweep check; the version bump with the writes, as one batch; COMMIT.
// The version bump needs no answer: the row lock holds the version, so
// the new one is the locked one plus one, and the writes carry it.
//
// The compare, under the row lock, reads the rows the updates name and
// checks each one:
//
//		SELECT name, target FROM repo_refs
//		  WHERE repo_id = $1 AND name = ANY($names);
//
//	  - A ref that already holds its New value is done (the design's Risks
//	    table: "a duplicate call is harmless"). git 2.39 sends a packed
//	    ref's delete through the hook twice, and without this the second
//	    call would fail its compare-and-swap. A transaction left with
//	    nothing commits without bumping the version or adding packs.
//	  - Otherwise the ref must hold Old, with no row counting as absent, or
//	    the whole transaction aborts with a *RefMovedError. The upsert alone
//	    would not catch a missing row: its INSERT finds no conflict and
//	    skips the compare, so an update expecting a ref that has no row
//	    would create one, and the answer would flip once that ref's
//	    tombstone was dropped. The upsert's WHERE stays as a second check.
//
// The fencing check also requires the lease to be unexpired by the clock
// at that moment (clock_timestamp(), not the transaction's start), so a
// server that paused past its expiry cannot commit even when nobody has
// taken the lease since. A pack the orphan sweep has claimed is refused
// with ErrPackSwept: its files are gone, or going. Errors: ErrLeaseLost,
// ErrRefMoved (a *RefMovedError), ErrPackSwept, ErrRepoNotFound,
// ErrRepoDeleted. On any error nothing is written, and every error raised
// before COMMIT was sent matches ErrNotCommitted, so a caller knows it
// was definitely not committed; an error from the COMMIT itself (its
// answer lost) leaves the outcome open (Outcome reads it back).
func (s *Store) Commit(ctx context.Context, req CommitRequest) (_ CommitResult, err error) {
	committing := false
	defer func() {
		if err != nil && !committing {
			err = notCommitted{err}
		}
	}()
	if err := validUpdates(req.Updates); err != nil {
		return CommitResult{}, err
	}
	repo := req.Lease.RepoID
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return CommitResult{}, fmt.Errorf("refstore: commit %s: %w", repo, err)
	}
	// A transaction left open (an error before COMMIT) rolls back here; a
	// connection the rollback cannot reach is not idle, and the pool
	// closes it on release.
	open := false
	defer func() {
		if open {
			_, _ = conn.Exec(context.WithoutCancel(ctx), "rollback")
		}
		conn.Release()
	}()

	b := &pgx.Batch{}
	b.Queue("begin isolation level read committed")
	b.Queue(fenceSQL, repo)
	br := conn.SendBatch(ctx, b)
	open = true
	if _, err := br.Exec(); err != nil {
		br.Close()
		return CommitResult{}, fmt.Errorf("refstore: commit %s: %w", repo, err)
	}
	version, err := checkFence(br.QueryRow(), req.Lease)
	if cerr := br.Close(); err == nil && cerr != nil {
		err = fmt.Errorf("refstore: commit %s: %w", repo, cerr)
	}
	if err != nil {
		return CommitResult{}, err
	}

	files := make([]string, len(req.Packs))
	for i, p := range req.Packs {
		files[i] = p.File
	}
	todo, swept, err := pendingUpdates(ctx, conn, repo, req.Updates, files)
	if err != nil {
		return CommitResult{}, err
	}
	if len(todo) == 0 {
		committing = true
		if err := commitTx(ctx, conn); err != nil {
			return CommitResult{}, fmt.Errorf("refstore: commit %s: %w", repo, err)
		}
		open = false
		return CommitResult{Version: version}, nil
	}
	if len(swept) > 0 {
		return CommitResult{}, fmt.Errorf("%w: %s: %v", ErrPackSwept, repo, swept)
	}

	version++
	b = &pgx.Batch{}
	b.Queue(`UPDATE repo_state SET version = $2 WHERE repo_id = $1 AND version = $3`, repo, version, version-1)
	for _, u := range todo {
		b.Queue(`INSERT INTO repo_refs (repo_id, name, target, version, changed)
			VALUES ($1, $2, $3::text, $4, clock_timestamp())
			ON CONFLICT (repo_id, name) DO UPDATE
			  SET target = excluded.target, version = excluded.version, changed = excluded.changed
			  WHERE repo_refs.target IS NOT DISTINCT FROM $5::text`,
			repo, u.Name, nullable(u.New), version, nullable(u.Old))
	}
	for _, p := range req.Packs {
		b.Queue(`INSERT INTO repo_packs (repo_id, file, seq, bytes, objects) VALUES ($1, $2, $3, $4, $5)`,
			repo, p.File, version, p.Bytes, p.Objects)
	}
	if len(files) > 0 {
		// The upload is recorded now; its intent row is done.
		b.Queue(`DELETE FROM repo_pack_uploads WHERE repo_id = $1 AND file = ANY($2)`, repo, files)
	}
	if req.Pending != nil {
		refs, err := json.Marshal(req.Pending.Refs)
		if err != nil {
			return CommitResult{}, fmt.Errorf("refstore: commit %s: %w", repo, err)
		}
		env := req.Pending.Env
		if env == nil {
			env = map[string]string{}
		}
		envJSON, err := json.Marshal(env)
		if err != nil {
			return CommitResult{}, fmt.Errorf("refstore: commit %s: %w", repo, err)
		}
		b.Queue(`INSERT INTO repo_push_pending (repo_id, push, refs, env, created) VALUES ($1, $2, $3, $4, now())`,
			repo, req.Pending.ID, refs, envJSON)
	}
	br = conn.SendBatch(ctx, b)
	if tag, err := br.Exec(); err != nil || tag.RowsAffected() != 1 {
		br.Close()
		if err == nil {
			// The row lock holds the version; this cannot happen.
			err = errors.New("the version moved under the row lock")
		}
		return CommitResult{}, fmt.Errorf("refstore: commit %s: version: %w", repo, err)
	}
	for _, u := range todo {
		tag, err := br.Exec()
		if err != nil {
			br.Close()
			return CommitResult{}, fmt.Errorf("refstore: commit %s: ref %s: %w", repo, u.Name, err)
		}
		if tag.RowsAffected() == 0 {
			br.Close()
			return CommitResult{}, &RefMovedError{Name: u.Name, Old: u.Old}
		}
	}
	for range len(req.Packs) + boolInt(len(files) > 0) + boolInt(req.Pending != nil) {
		if _, err := br.Exec(); err != nil {
			br.Close()
			return CommitResult{}, fmt.Errorf("refstore: commit %s: %w", repo, err)
		}
	}
	if err := br.Close(); err != nil {
		return CommitResult{}, fmt.Errorf("refstore: commit %s: %w", repo, err)
	}
	// Until here no COMMIT was sent, so a dropped connection rolled the
	// transaction back. From here an error may come after Postgres
	// committed.
	committing = true
	if err := commitTx(ctx, conn); err != nil {
		return CommitResult{}, fmt.Errorf("refstore: commit %s: %w", repo, err)
	}
	open = false
	return CommitResult{Version: version, Changed: true}, nil
}

// commitTx sends COMMIT for the transaction open on conn. A transaction
// Postgres had already failed answers ROLLBACK, which is an error.
func commitTx(ctx context.Context, conn *pgxpool.Conn) error {
	tag, err := conn.Exec(ctx, "commit")
	if err != nil {
		return err
	}
	if tag.String() == "ROLLBACK" {
		return pgx.ErrTxCommitRollback
	}
	return nil
}

// ErrNotCommitted matches every Commit error raised before its COMMIT was
// sent: the transaction did not commit, whatever else the error says
// (ErrLeaseLost, ErrRefMoved and the rest still match as well).
var ErrNotCommitted = errors.New("refstore: not committed")

// notCommitted marks err as raised before COMMIT, leaving its text and
// its chain as they are.
type notCommitted struct{ err error }

func (e notCommitted) Error() string        { return e.err.Error() }
func (e notCommitted) Unwrap() error        { return e.err }
func (e notCommitted) Is(target error) bool { return target == ErrNotCommitted }

// pendingUpdates drops the updates whose ref already holds the new value
// and refuses the transaction when any other update's ref does not hold
// its old value (a missing row is an absent ref). In the same query it
// lists which of files the orphan sweep has claimed (refuseSwept's
// check), sorted. The caller holds the repo_state row lock, which every
// writer of the repo's refs takes first, and the sweep takes before it
// claims a file, so both answers hold until the commit.
func pendingUpdates(ctx context.Context, q pgxQuerier, repo string, updates []Update, files []string) (todo []Update, swept []string, _ error) {
	names := make([]string, len(updates))
	for i, u := range updates {
		names[i] = u.Name
	}
	rows, err := q.Query(ctx,
		`SELECT name, coalesce(target, ''), false FROM repo_refs WHERE repo_id = $1 AND name = ANY($2)
		 UNION ALL
		 SELECT file, '', true FROM repo_pack_sweeps WHERE repo_id = $1 AND file = ANY($3)`, repo, names, files)
	if err != nil {
		return nil, nil, fmt.Errorf("refstore: commit %s: %w", repo, err)
	}
	stored := map[string]string{}
	var (
		name, target string
		isSwept      bool
	)
	if _, err := pgx.ForEachRow(rows, []any{&name, &target, &isSwept}, func() error {
		if isSwept {
			swept = append(swept, name)
		} else {
			stored[name] = target
		}
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("refstore: commit %s: %w", repo, err)
	}
	slices.Sort(swept)
	for _, u := range updates {
		switch have := stored[u.Name]; {
		case have == u.New:
			// Already done.
		case have != u.Old:
			return nil, nil, &RefMovedError{Name: u.Name, Old: u.Old}
		default:
			todo = append(todo, u)
		}
	}
	return todo, swept, nil
}

// pgxQuerier is a connection or a transaction.
type pgxQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func validUpdates(updates []Update) error {
	if len(updates) == 0 {
		return errors.New("refstore: commit with no updates")
	}
	seen := map[string]bool{}
	for _, u := range updates {
		if !strings.HasPrefix(u.Name, "refs/") {
			return fmt.Errorf("refstore: ref %q is not under refs/", u.Name)
		}
		if seen[u.Name] {
			return fmt.Errorf("refstore: ref %s updated twice in one transaction", u.Name)
		}
		seen[u.Name] = true
		for _, v := range []string{u.Old, u.New} {
			if v != "" && !ValidOID(v) {
				return fmt.Errorf("refstore: ref %s: bad object id %q", u.Name, v)
			}
		}
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// fenceSQL takes repo_state's row lock for a repo and reads what the
// fence checks (checkFence), with the database's clock.
const fenceSQL = `SELECT lease_holder, lease_epoch, lease_expires, clock_timestamp(),
		        deleted_at IS NOT NULL, version
		 FROM repo_state WHERE repo_id = $1 FOR UPDATE`

// lockFenced takes repo_state's row lock for l's repo inside tx, the lock
// every writer of the repo's rows takes first, and checks the fence
// (checkFence). It returns the repo's version.
func lockFenced(ctx context.Context, tx pgx.Tx, l Lease) (int64, error) {
	return checkFence(tx.QueryRow(ctx, fenceSQL, l.RepoID), l)
}

// checkFence reads fenceSQL's row for l's repo and checks the fence (rule
// 5): the repo exists and is not deleted, and l is its current lease,
// unexpired by the clock at this moment (clock_timestamp(), not the
// transaction's start), so a server that paused past its expiry cannot
// write even when nobody has taken the lease since. A refusal says how
// the lease was lost (leaseRow.lost). It returns the repo's version.
func checkFence(row pgx.Row, l Lease) (int64, error) {
	var (
		lease   leaseRow
		deleted bool
		version int64
	)
	err := row.Scan(&lease.holder, &lease.epoch, &lease.expires, &lease.now, &deleted, &version)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, fmt.Errorf("%w: %s", ErrRepoNotFound, l.RepoID)
	case err != nil:
		return 0, fmt.Errorf("refstore: lock %s: %w", l.RepoID, err)
	case deleted:
		return 0, fmt.Errorf("%w: %s", ErrRepoDeleted, l.RepoID)
	case !lease.live(l):
		return 0, lease.lost(l)
	}
	return version, nil
}
