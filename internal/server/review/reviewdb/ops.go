package reviewdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Op logs: one review_ops row per op. Reads order by author, then seq, so
// each author's ops come back as the list their op ref held, for the
// per-author folds.

// DeleteReviewOps implements store.Writer: every op row of the review,
// and its summary. A malformed id names no op log.
func (w *writer) DeleteReviewOps(ctx context.Context, reviewID string) error {
	num, err := reviewNum(reviewID)
	if err != nil {
		return nil
	}
	w.lock()
	if _, err := w.q.Exec(ctx,
		`WITH s AS (DELETE FROM review_summaries WHERE repo_id = $1 AND num = $2),
		      l AS (DELETE FROM review_lgtms WHERE repo_id = $1 AND num = $2)
		 DELETE FROM review_ops WHERE repo_id = $1 AND num = $2`, w.repo, num); err != nil {
		return fmt.Errorf("reviewdb: delete ops of %s: %w", reviewID, err)
	}
	return nil
}

// AppendOps implements store.Writer: the bundle's ops get consecutive
// seqs, reserved under the repo's lock so a later bundle on the review
// always sorts after this one, and are inserted in bundle order. A Unique
// bundle is checked against every op the author wrote on the review (git
// checks the last 200 bundles). An lgtm_given on a patchset a later
// LGTM-resetting patchset replaced is refused (checkLGTMs); git did not
// check that. The review's summary is rewritten in the same transaction
// (resummarize).
func (w *writer) AppendOps(ctx context.Context, b store.OpBundle) error {
	num, err := reviewNum(b.ReviewID)
	if err != nil {
		return err
	}
	if !ulid.Valid(b.AuthorULID) {
		return fmt.Errorf("invalid user_ulid %q", b.AuthorULID)
	}
	if len(b.Ops) == 0 {
		return errors.New("reviewdb: append ops: empty bundle")
	}
	ids := make([]string, len(b.Ops))
	kinds := make([]string, len(b.Ops))
	bodies := make([]string, len(b.Ops))
	var lgtmOn []int
	for i, op := range b.Ops {
		if err := ops.CheckOpText(op); err != nil {
			return fmt.Errorf("op %d: %w", i, err)
		}
		var env struct {
			Op       string `json:"op"`
			OpID     string `json:"op_id"`
			Patchset int    `json:"patchset"`
		}
		if err := json.Unmarshal(op, &env); err != nil {
			return fmt.Errorf("op %d: %w", i, err)
		}
		ids[i], kinds[i], bodies[i] = env.OpID, env.Op, string(op)
		if env.Op == "lgtm_given" {
			lgtmOn = append(lgtmOn, env.Patchset)
		}
	}
	w.lock()
	if b.Unique {
		if err := ops.CheckUnique(ctx, ids, existingOpIDs{w: w, num: num, author: b.AuthorULID, ids: ids}); err != nil {
			return err
		}
	}
	if len(lgtmOn) > 0 {
		if err := w.checkLGTMs(ctx, b.ReviewID, num, lgtmOn); err != nil {
			return err
		}
	}
	rows, err := w.q.Query(ctx,
		`SELECT nextval(pg_get_serial_sequence('review_ops', 'seq')) FROM generate_series(1, $1)`, len(b.Ops))
	if err != nil {
		return fmt.Errorf("reviewdb: append ops: %w", err)
	}
	seqs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return fmt.Errorf("reviewdb: append ops: %w", err)
	}
	slices.Sort(seqs)
	// The insert goes out with the summary's read of the ops, or with the
	// unit's next statement or commit: nothing waits for its answer.
	w.later(`INSERT INTO review_ops (repo_id, num, seq, author_ulid, bundle, op_id, kind, at, body)
		 OVERRIDING SYSTEM VALUE
		 SELECT $1, $2, s, $3, $4, o, k, $5, b::jsonb
		 FROM unnest($6::bigint[], $7::text[], $8::text[], $9::text[]) AS t(s, o, k, b)`,
		func(err error) error { return fmt.Errorf("reviewdb: append ops: %w", err) },
		w.repo, num, b.AuthorULID, seqs[0], b.At, seqs, ids, kinds, bodies)
	return w.resummarize(ctx, b.ReviewID, num, seqs[len(seqs)-1], kinds)
}

// checkLGTMs refuses the bundle (store.ErrLGTMOutdated) when one of its
// LGTMs is on a patchset that a later patchset of a kind that resets LGTMs
// replaced, or names no patchset at all (store.CheckLGTMCurrent). It reads
// the review's patchset rows under the repo's lock, which a push's
// recording takes too, so the patchsets it reads are the ones the LGTM
// commits against. A review with no patchsets has nothing to check.
func (w *writer) checkLGTMs(ctx context.Context, id string, num int32, patchsets []int) error {
	rows, err := w.q.Query(ctx,
		`SELECT patchset, kind FROM review_patchsets WHERE repo_id = $1 AND num = $2 ORDER BY patchset`, w.repo, num)
	if err != nil {
		return fmt.Errorf("reviewdb: patchsets of %s: %w", id, err)
	}
	rev := &store.Review{ReviewID: id}
	var (
		n    int32
		kind string
	)
	if _, err := pgx.ForEachRow(rows, []any{&n, &kind}, func() error {
		rev.Patchsets = append(rev.Patchsets, store.Patchset{Num: int(n), Kind: kind})
		return nil
	}); err != nil {
		return fmt.Errorf("reviewdb: patchsets of %s: %w", id, err)
	}
	for _, p := range patchsets {
		if err := store.CheckLGTMCurrent(rev, p); err != nil {
			return err
		}
	}
	return nil
}

// existingOpIDs is the ops.CheckUnique lookup: the bundle's op ids that the
// author already wrote on the review, found through the op-id index.
type existingOpIDs struct {
	w      *writer
	num    int32
	author string
	ids    []string
}

func (l existingOpIDs) Recent(ctx context.Context) ([]string, error) {
	rows, err := l.w.q.Query(ctx,
		`SELECT DISTINCT op_id FROM review_ops
		 WHERE repo_id = $1 AND num = $2 AND author_ulid = $3 AND op_id = ANY($4)`,
		l.w.repo, l.num, l.author, l.ids)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: op ids: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ReviewOps implements store.Reader.
func (r reader) ReviewOps(ctx context.Context, id string) ([]store.AuthorOps, error) {
	num, err := reviewNum(id)
	if err != nil {
		return nil, nil
	}
	rows, err := r.q.Query(ctx,
		`SELECT num, author_ulid, body FROM review_ops WHERE repo_id = $1 AND num = $2
		 ORDER BY author_ulid COLLATE "C", seq`, r.repo, num)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: review ops: %w", err)
	}
	byReview, err := collectOps(rows)
	if err != nil {
		return nil, err
	}
	return byReview[id], nil
}

// UserOps implements store.Reader.
func (r reader) UserOps(ctx context.Context, id, authorULID string) ([]json.RawMessage, error) {
	num, err := reviewNum(id)
	if err != nil || !ulid.Valid(authorULID) {
		return nil, nil
	}
	rows, err := r.q.Query(ctx,
		`SELECT body FROM review_ops WHERE repo_id = $1 AND num = $2 AND author_ulid = $3 ORDER BY seq`,
		r.repo, num, authorULID)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: user ops: %w", err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return nil, fmt.Errorf("reviewdb: user ops: %w", err)
	}
	if len(bodies) == 0 {
		return nil, nil
	}
	out := make([]json.RawMessage, len(bodies))
	for i, b := range bodies {
		out[i] = b
	}
	return out, nil
}

// ReviewsOps implements store.Reader: one query for every review asked,
// filtered by kind and stripped of bodies in SQL.
func (r reader) ReviewsOps(ctx context.Context, ids []string, f store.OpFilter) (map[string][]store.AuthorOps, error) {
	nums := reviewNums(ids)
	if len(nums) == 0 {
		return map[string][]store.AuthorOps{}, nil
	}
	kinds := f.Kinds
	if kinds == nil {
		kinds = []string{}
	}
	rows, err := r.q.Query(ctx,
		`SELECT num, author_ulid, CASE WHEN $4 THEN body - 'body' ELSE body END FROM review_ops
		 WHERE repo_id = $1 AND num = ANY($2) AND (cardinality($3::text[]) = 0 OR kind = ANY($3))
		 ORDER BY num, author_ulid COLLATE "C", seq`, r.repo, nums, kinds, f.NoBodies)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: reviews ops: %w", err)
	}
	return collectOps(rows)
}

// collectOps groups rows of (num, author_ulid, body), ordered by num, then
// author, then seq, into per-author lists per review.
func collectOps(rows pgx.Rows) (map[string][]store.AuthorOps, error) {
	defer rows.Close()
	out := map[string][]store.AuthorOps{}
	for rows.Next() {
		var (
			num    int32
			author string
			body   []byte
		)
		if err := rows.Scan(&num, &author, &body); err != nil {
			return nil, fmt.Errorf("reviewdb: ops: %w", err)
		}
		id := reviewID(num)
		lists := out[id]
		if n := len(lists); n == 0 || lists[n-1].AuthorULID != author {
			lists = append(lists, store.AuthorOps{AuthorULID: author})
		}
		last := &lists[len(lists)-1]
		last.Ops = append(last.Ops, body)
		out[id] = lists
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewdb: ops: %w", err)
	}
	return out, nil
}

// OpVersions implements store.Reader: a review's token is its last op's
// seq, which every append moves, as its summary row keeps it.
func (r reader) OpVersions(ctx context.Context, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	nums := reviewNums(ids)
	if len(nums) == 0 {
		return out, nil
	}
	rows, err := r.q.Query(ctx,
		`SELECT num, ops_seq FROM review_summaries WHERE repo_id = $1 AND num = ANY($2)`, r.repo, nums)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: op versions: %w", err)
	}
	var (
		num int32
		seq int64
	)
	if _, err := pgx.ForEachRow(rows, []any{&num, &seq}, func() error {
		out[reviewID(num)] = version(seq)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reviewdb: op versions: %w", err)
	}
	return out, nil
}

// ReviewsActivity implements store.Reader: one aggregate query for every
// review asked, one row back per review, so the ops themselves never
// leave the database.
//
// created_at is always stamped by the server in OpTime's 20-byte form
// (ops.ApplyServerOverrides). The fixed-width LIKE keeps out other
// spellings, and with COLLATE "C" text order is byte order, which is time
// order for that form, so max() over the text needs no cast that a bad
// value could fail.
func (r reader) ReviewsActivity(ctx context.Context, ids []string) (map[string]store.OpActivity, error) {
	out := make(map[string]store.OpActivity, len(ids))
	nums := reviewNums(ids)
	if len(nums) == 0 {
		return out, nil
	}
	rows, err := r.q.Query(ctx,
		`SELECT num,
		        max(body->>'created_at' COLLATE "C") FILTER (WHERE body->>'created_at' LIKE '____-__-__T__:__:__Z'),
		        coalesce(array_agg(DISTINCT author_ulid) FILTER (WHERE kind = ANY($3)), '{}')
		 FROM review_ops WHERE repo_id = $1 AND num = ANY($2) GROUP BY num`,
		r.repo, nums, store.ParticipantOpKinds)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: reviews activity: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			num    int32
			last   *string
			people []string
		)
		if err := rows.Scan(&num, &last, &people); err != nil {
			return nil, fmt.Errorf("reviewdb: reviews activity: %w", err)
		}
		var act store.OpActivity
		if last != nil {
			act.LastAt, _ = store.OpTime(*last)
		}
		if len(people) > 0 {
			slices.Sort(people)
			act.Participants = people
		}
		out[reviewID(num)] = act
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewdb: reviews activity: %w", err)
	}
	return out, nil
}

// CommentReview implements store.Reader, through the comment_id index.
func (r reader) CommentReview(ctx context.Context, commentID string) (string, error) {
	if commentID == "" {
		return "", store.ErrNotFound
	}
	var num int32
	err := r.q.QueryRow(ctx,
		`SELECT num FROM review_ops WHERE repo_id = $1 AND comment_id = $2 AND kind = 'comment_created'
		 ORDER BY seq LIMIT 1`, r.repo, commentID).Scan(&num)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", store.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("reviewdb: comment %s: %w", commentID, err)
	}
	return reviewID(num), nil
}
