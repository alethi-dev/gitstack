package reviewdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The push log (store/pushlog.go): review_branches, each stacked branch's
// recorded manifest and its catch-up failures, and review_pushes, one row
// per manifest push. Like every write here, the writes lock the repo's
// review_repos row first, then a review_branches row, so a catch-up that
// goes on to write reviews rows keeps the lock order.

// RecordedBranch implements store.PushLogReader.
func (r reader) RecordedBranch(ctx context.Context, branch string) (store.RecordedBranch, error) {
	if err := refs.ValidStackKey(branch); err != nil {
		return store.RecordedBranch{}, err
	}
	rows, err := r.q.Query(ctx, recordedBranchSelect+` AND branch = $2`, r.repo, branch)
	if err != nil {
		return store.RecordedBranch{}, fmt.Errorf("reviewdb: recorded manifest of %s: %w", branch, err)
	}
	got, err := collectRecordedBranches(rows)
	if err != nil {
		return store.RecordedBranch{}, fmt.Errorf("reviewdb: recorded manifest of %s: %w", branch, err)
	}
	if b, ok := got[branch]; ok {
		return b, nil
	}
	return store.RecordedBranch{Branch: branch}, nil
}

// RecordedBranches implements store.PushLogReader.
func (r reader) RecordedBranches(ctx context.Context) (map[string]store.RecordedBranch, error) {
	rows, err := r.q.Query(ctx, recordedBranchSelect, r.repo)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: recorded manifests: %w", err)
	}
	got, err := collectRecordedBranches(rows)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: recorded manifests: %w", err)
	}
	return got, nil
}

const recordedBranchSelect = `SELECT branch, recorded_manifest, recorded_body::text, catchup_failures, catchup_error, failing_since
	FROM review_branches WHERE repo_id = $1`

func collectRecordedBranches(rows pgx.Rows) (map[string]store.RecordedBranch, error) {
	defer rows.Close()
	out := map[string]store.RecordedBranch{}
	for rows.Next() {
		var (
			b        store.RecordedBranch
			manifest *string
			body     *string
			msg      *string
			since    *time.Time
		)
		if err := rows.Scan(&b.Branch, &manifest, &body, &b.Failures, &msg, &since); err != nil {
			return nil, err
		}
		if manifest != nil {
			b.Manifest = *manifest
		}
		if body != nil && b.Manifest != "" {
			b.Body = []byte(*body)
		}
		if msg != nil {
			b.Error = *msg
		}
		if since != nil {
			b.FailingSince = since.UTC()
		}
		out[b.Branch] = b
	}
	return out, rows.Err()
}

// RecordManifest implements store.PushLogWriter: a compare and set on the
// recorded manifest, which also ends a run of failures.
func (w *writer) RecordManifest(ctx context.Context, branch, oldBlob, blob string, body []byte) error {
	if err := refs.ValidStackKey(branch); err != nil {
		return err
	}
	var (
		recorded *string
		stored   *string
	)
	if blob != "" {
		if !json.Valid(body) {
			return fmt.Errorf("reviewdb: recorded manifest of %s is not JSON", branch)
		}
		recorded = &blob
		s := string(body)
		stored = &s
	}
	w.lock()
	var q string
	args := []any{w.repo, branch, recorded, stored}
	if oldBlob == "" {
		q = `INSERT INTO review_branches (repo_id, branch, recorded_manifest, recorded_body)
		     VALUES ($1, $2, $3, $4::text::jsonb)
		     ON CONFLICT (repo_id, branch) DO UPDATE
		       SET recorded_manifest = EXCLUDED.recorded_manifest, recorded_body = EXCLUDED.recorded_body,
		           catchup_failures = 0, catchup_error = NULL, failing_since = NULL
		       WHERE review_branches.recorded_manifest IS NULL`
	} else {
		q = `UPDATE review_branches
		     SET recorded_manifest = $3, recorded_body = $4::text::jsonb,
		         catchup_failures = 0, catchup_error = NULL, failing_since = NULL
		     WHERE repo_id = $1 AND branch = $2 AND recorded_manifest = $5`
		args = append(args, oldBlob)
	}
	tag, err := w.q.Exec(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("reviewdb: record manifest of %s: %w", branch, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: the recorded manifest of %s is not %s", store.ErrContention, branch, describe(oldBlob))
	}
	return nil
}

// describe spells a recorded manifest for an error message.
func describe(blob string) string {
	if blob == "" {
		return "empty"
	}
	return blob
}

// RecordPush implements store.PushLogWriter.
func (w *writer) RecordPush(ctx context.Context, p store.Push) error {
	if p.ID == "" {
		return errors.New("reviewdb: a push row needs the push's id")
	}
	if err := refs.ValidStackKey(p.Branch); err != nil {
		return err
	}
	if !store.ValidSHA(p.ManifestBlob) {
		return fmt.Errorf("reviewdb: push %s: %q is not a full object id", p.ID, p.ManifestBlob)
	}
	var pusher *string
	if p.PusherULID != "" {
		pusher = &p.PusherULID
	}
	w.lock()
	// The row goes out with the unit's next statement or its commit, so a
	// unit that writes only it is one round trip; a second row with the
	// id fails there, as the primary key refuses it.
	w.later(`INSERT INTO review_pushes (repo_id, push, branch, manifest_blob, pusher_ulid, pusher_agent, pushed)
		 VALUES ($1, $2, $3, $4, $5, $6, clock_timestamp())`,
		func(err error) error {
			if isUniqueViolation(err) {
				return fmt.Errorf("reviewdb: push %s is already recorded", p.ID)
			}
			return fmt.Errorf("reviewdb: record push %s: %w", p.ID, err)
		},
		w.repo, p.ID, p.Branch, p.ManifestBlob, pusher, p.PusherAgent)
	return nil
}

const pushSelect = `SELECT push, branch, manifest_blob, pusher_ulid, pusher_agent, output, pushed, recorded IS NOT NULL
	FROM review_pushes WHERE repo_id = $1`

func scanPush(row pgx.Row) (*store.Push, error) {
	var (
		p      store.Push
		pusher *string
		output *string
	)
	if err := row.Scan(&p.ID, &p.Branch, &p.ManifestBlob, &pusher, &p.PusherAgent, &output, &p.Pushed, &p.Recorded); err != nil {
		return nil, err
	}
	if pusher != nil {
		p.PusherULID = *pusher
	}
	if output != nil {
		p.Output = *output
	}
	p.Pushed = p.Pushed.UTC()
	return &p, nil
}

// Push implements store.PushLogReader.
func (r reader) Push(ctx context.Context, id string) (*store.Push, error) {
	p, err := scanPush(r.q.QueryRow(ctx, pushSelect+` AND push = $2`, r.repo, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: push %s", store.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("reviewdb: push %s: %w", id, err)
	}
	return p, nil
}

// NewestPush implements store.PushLogReader. Pushes are ordered by when
// their row was written, then by id (a ulid), so two rows written in the
// same instant still have an order.
func (r reader) NewestPush(ctx context.Context, branch, blob string) (*store.Push, error) {
	p, err := scanPush(r.q.QueryRow(ctx,
		pushSelect+` AND branch = $2 AND manifest_blob = $3 ORDER BY pushed DESC, push DESC LIMIT 1`,
		r.repo, branch, blob))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: no push of %s to %s", store.ErrNotFound, blob, branch)
	}
	if err != nil {
		return nil, fmt.Errorf("reviewdb: newest push of %s to %s: %w", blob, branch, err)
	}
	return p, nil
}

// SetPushOutput implements store.PushLogWriter. The update goes out with
// the unit's next statement or its commit: a catch-up's last write, so its
// commit rides with it.
func (w *writer) SetPushOutput(_ context.Context, branch, blob, output string) error {
	w.lock()
	w.later(`UPDATE review_pushes SET output = $4, recorded = clock_timestamp()
		 WHERE repo_id = $1 AND push = (
		   SELECT push FROM review_pushes WHERE repo_id = $1 AND branch = $2 AND manifest_blob = $3
		   ORDER BY pushed DESC, push DESC LIMIT 1)`,
		func(err error) error {
			return fmt.Errorf("reviewdb: store the output of the push of %s to %s: %w", blob, branch, err)
		},
		w.repo, branch, blob, output)
	return nil
}

// NoteCatchupFailure implements store.PushLogWriter. The text is scrubbed
// of what a text column cannot hold, since it quotes whatever failed.
func (w *writer) NoteCatchupFailure(ctx context.Context, branch, msg string) (int, error) {
	if err := refs.ValidStackKey(branch); err != nil {
		return 0, err
	}
	w.lock()
	var n int
	err := w.q.QueryRow(ctx,
		`INSERT INTO review_branches (repo_id, branch, catchup_failures, catchup_error, failing_since)
		 VALUES ($1, $2, 1, $3, clock_timestamp())
		 ON CONFLICT (repo_id, branch) DO UPDATE
		   SET catchup_failures = review_branches.catchup_failures + 1, catchup_error = EXCLUDED.catchup_error,
		       failing_since = coalesce(review_branches.failing_since, EXCLUDED.failing_since)
		 RETURNING catchup_failures`, w.repo, branch, ops.ScrubString(msg)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("reviewdb: count a catch-up failure on %s: %w", branch, err)
	}
	return n, nil
}

// ClearCatchupFailures implements store.PushLogWriter.
func (w *writer) ClearCatchupFailures(ctx context.Context, branch string) error {
	w.lock()
	w.later(`UPDATE review_branches SET catchup_failures = 0, catchup_error = NULL, failing_since = NULL
		 WHERE repo_id = $1 AND branch = $2 AND catchup_failures > 0`,
		func(err error) error {
			return fmt.Errorf("reviewdb: clear the catch-up failures of %s: %w", branch, err)
		},
		w.repo, branch)
	return nil
}

// PrunePushes implements store.PushLogWriter.
func (w *writer) PrunePushes(ctx context.Context, now time.Time, current map[string]string) (int, error) {
	w.lock()
	branches := make([]string, 0, len(current))
	blobs := make([]string, 0, len(current))
	for b, blob := range current {
		branches = append(branches, b)
		blobs = append(blobs, blob)
	}
	tag, err := w.q.Exec(ctx,
		`DELETE FROM review_pushes p WHERE p.repo_id = $1
		 AND ((p.recorded IS NOT NULL AND p.recorded < $2)
		   OR (p.recorded IS NULL AND p.pushed < $3 AND NOT EXISTS (
		         SELECT 1 FROM unnest($4::text[], $5::text[]) AS c(branch, blob)
		         WHERE c.branch = p.branch AND c.blob = p.manifest_blob)))`,
		w.repo, now.Add(-store.RecordedPushKeep), now.Add(-store.OrphanPushKeep), branches, blobs)
	if err != nil {
		return 0, fmt.Errorf("reviewdb: prune push rows: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// CatchupFailing counts the branches, across every repo, whose catch-up has
// failed store.CatchupStrikes times or more in a row: the
// review_catchup_failing alarm holds while it is above zero.
func (db *DB) CatchupFailing(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	var n int
	err := db.pool.QueryRow(ctx,
		`SELECT count(*) FROM review_branches WHERE catchup_failures >= $1`, store.CatchupStrikes).Scan(&n)
	if err != nil {
		return 0, transient(fmt.Errorf("reviewdb: count failing catch-ups: %w", err))
	}
	return n, nil
}

// CatchupFailing is DB.CatchupFailing on the connected database;
// store.ErrUnavailable while Connect has not reached it.
func (c *Conn) CatchupFailing(ctx context.Context) (int, error) {
	db, err := c.DB()
	if err != nil {
		return 0, err
	}
	return db.CatchupFailing(ctx)
}

// RoundTrip times one empty query to Postgres on a connection already
// open, so it measures the network and the server, not the wait for a
// connection or a dial: what every query a request makes pays at least.
func (db *DB) RoundTrip(ctx context.Context) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		return 0, transient(fmt.Errorf("reviewdb: round trip: %w", err))
	}
	defer conn.Release()
	start := time.Now()
	if err := conn.Ping(ctx); err != nil {
		return 0, transient(fmt.Errorf("reviewdb: round trip: %w", err))
	}
	return time.Since(start), nil
}

// RoundTrip is DB.RoundTrip on the connected database;
// store.ErrUnavailable while Connect has not reached it.
func (c *Conn) RoundTrip(ctx context.Context) (time.Duration, error) {
	db, err := c.DB()
	if err != nil {
		return 0, err
	}
	return db.RoundTrip(ctx)
}
