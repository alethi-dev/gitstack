package reviewdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Review summaries (docs/design/2026-10-24-storage-performance.md, The
// review data schema): review_summaries and review_lgtms hold the fold of
// each review's op log (projection.Summarize). AppendOps rewrites the
// review's rows in its own transaction, under the repo lock it already
// holds, so a reader of the rows and a replay of the log cannot disagree.
// CheckSummaries compares every stored summary with a replay and, asked
// to, rewrites the ones that differ; migration 00004 runs it to fill the
// tables the first time.

// summaryRow is one review's summary as written: its num, its last op's
// seq, and the fold.
type summaryRow struct {
	num int32
	seq int64
	store.Summary
}

// putSummaries writes rows, replacing each review's summary and LGTM rows,
// in one statement.
func putSummaries(ctx context.Context, q querier, repo string, rows []summaryRow) error {
	if len(rows) == 0 {
		return nil
	}
	sql, args := summariesStatement(repo, rows)
	if _, err := q.Exec(ctx, sql, args...); err != nil {
		return wrapSummaries(err)
	}
	return nil
}

func wrapSummaries(err error) error { return fmt.Errorf("reviewdb: write summaries: %w", err) }

// summariesStatement is putSummaries' statement and its arguments; rows
// is not empty.
func summariesStatement(repo string, rows []summaryRow) (string, []any) {
	var (
		nums, opens            []int32
		seqs                   []int64
		lNums, lPatchsets      []int32
		lReviewers, lAt, lOpID []string
		lKinds                 []string
		lWithdrawn             []bool
	)
	for _, r := range rows {
		nums, seqs, opens = append(nums, r.num), append(seqs, r.seq), append(opens, int32(r.OpenThreads))
		for _, l := range r.LGTMs {
			lNums, lReviewers, lWithdrawn = append(lNums, r.num), append(lReviewers, l.Reviewer), append(lWithdrawn, l.Withdrawn)
			lPatchsets, lAt, lOpID, lKinds = append(lPatchsets, int32(l.Patchset)), append(lAt, l.At), append(lOpID, l.OpID), append(lKinds, l.ClientKind)
		}
	}
	return `WITH s AS (
			SELECT * FROM unnest($2::int[], $3::bigint[], $4::int[]) AS t(num, seq, open_threads)
		 ),
		 l AS (
			SELECT * FROM unnest($5::int[], $6::text[], $7::bool[], $8::int[], $9::text[], $10::text[], $11::text[])
				AS t(num, reviewer, withdrawn, patchset, at, op_id, client_kind)
		 ),
		 sum_put AS (
			INSERT INTO review_summaries (repo_id, num, ops_seq, open_threads)
			SELECT $1, s.num, s.seq, s.open_threads FROM s
			ON CONFLICT (repo_id, num) DO UPDATE SET ops_seq = excluded.ops_seq, open_threads = excluded.open_threads
		 ),
		 lgtm_gone AS (
			DELETE FROM review_lgtms d
			WHERE d.repo_id = $1 AND d.num IN (SELECT s.num FROM s)
			  AND NOT EXISTS (SELECT 1 FROM l WHERE l.num = d.num AND l.reviewer = d.reviewer_ulid)
		 )
		 INSERT INTO review_lgtms (repo_id, num, reviewer_ulid, withdrawn, patchset, at, op_id, client_kind)
		 SELECT $1, l.num, l.reviewer, l.withdrawn, l.patchset, l.at, l.op_id, l.client_kind FROM l
		 ON CONFLICT (repo_id, num, reviewer_ulid) DO UPDATE SET withdrawn = excluded.withdrawn,
			patchset = excluded.patchset, at = excluded.at, op_id = excluded.op_id, client_kind = excluded.client_kind
		 WHERE (review_lgtms.withdrawn, review_lgtms.patchset, review_lgtms.at, review_lgtms.op_id, review_lgtms.client_kind)
			IS DISTINCT FROM (excluded.withdrawn, excluded.patchset, excluded.at, excluded.op_id, excluded.client_kind)`,
		[]any{repo, nums, seqs, opens, lNums, lReviewers, lWithdrawn, lPatchsets, lAt, lOpID, lKinds}
}

// resummarize brings the summary of review id (num) up to an append whose
// last op is seq. Only ops the signals fold reads change the fold; an
// append of none of them (an edit, a re-review request) moves the op
// version alone. The summary write waits to go out with the unit's next
// statement or its commit (later): nothing reads its answer.
func (w *writer) resummarize(ctx context.Context, id string, num int32, seq int64, kinds []string) error {
	signal := false
	for _, k := range kinds {
		signal = signal || slices.Contains(projection.SummaryOpFilter.Kinds, k)
	}
	if !signal {
		w.later(`INSERT INTO review_summaries (repo_id, num, ops_seq, open_threads) VALUES ($1, $2, $3, 0)
			 ON CONFLICT (repo_id, num) DO UPDATE SET ops_seq = excluded.ops_seq`,
			func(err error) error { return fmt.Errorf("reviewdb: write summary of %s: %w", id, err) },
			w.repo, num, seq)
		return nil
	}
	rows, err := w.ReviewsOps(ctx, []string{id}, projection.SummaryOpFilter)
	if err != nil {
		return err
	}
	sql, args := summariesStatement(w.repo, []summaryRow{{num: num, seq: seq, Summary: projection.Summarize(ctx, id, rows[id])}})
	w.later(sql, wrapSummaries, args...)
	return nil
}

// ReviewSummaries implements store.Reader: one query over the summary and
// LGTM rows of the reviews asked.
func (r reader) ReviewSummaries(ctx context.Context, ids []string) (map[string]store.Summary, error) {
	out := make(map[string]store.Summary, len(ids))
	nums := reviewNums(ids)
	if len(nums) == 0 {
		return out, nil
	}
	rows, err := r.storedSummaries(ctx, nums)
	if err != nil {
		return nil, err
	}
	for _, s := range rows {
		out[reviewID(s.num)] = s.Summary
	}
	return out, nil
}

// storedSummaries reads the summary rows of nums, or of every review of
// the repo when nums is nil, by num.
func (r reader) storedSummaries(ctx context.Context, nums []int32) ([]summaryRow, error) {
	rows, err := r.q.Query(ctx,
		`SELECT s.num, `+summaryColumns+`
		 FROM review_summaries s
		 LEFT JOIN review_lgtms l ON l.repo_id = s.repo_id AND l.num = s.num
		 WHERE s.repo_id = $1 AND ($2::int[] IS NULL OR s.num = ANY($2))
		 GROUP BY s.num, s.ops_seq, s.open_threads
		 ORDER BY s.num`, r.repo, nums)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: summaries: %w", err)
	}
	defer rows.Close()
	var out []summaryRow
	for rows.Next() {
		var s summaryRow
		if err := scanSummary(rows, &s, &s.num); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewdb: summaries: %w", err)
	}
	return out, nil
}

// summaryColumns is the select list after the key columns of a summary
// read: the summary row with its LGTM rows folded into arrays, which
// scanSummary reads.
const summaryColumns = `s.ops_seq, s.open_threads,
	coalesce(array_agg(l.reviewer_ulid ORDER BY l.reviewer_ulid COLLATE "C") FILTER (WHERE l.num IS NOT NULL), '{}'),
	coalesce(array_agg(l.withdrawn ORDER BY l.reviewer_ulid COLLATE "C") FILTER (WHERE l.num IS NOT NULL), '{}'),
	coalesce(array_agg(l.patchset ORDER BY l.reviewer_ulid COLLATE "C") FILTER (WHERE l.num IS NOT NULL), '{}'),
	coalesce(array_agg(l.at ORDER BY l.reviewer_ulid COLLATE "C") FILTER (WHERE l.num IS NOT NULL), '{}'),
	coalesce(array_agg(l.op_id ORDER BY l.reviewer_ulid COLLATE "C") FILTER (WHERE l.num IS NOT NULL), '{}'),
	coalesce(array_agg(l.client_kind ORDER BY l.reviewer_ulid COLLATE "C") FILTER (WHERE l.num IS NOT NULL), '{}')`

// scanSummary reads one summary row into s: keys first (the columns
// before summaryColumns), then the summary.
func scanSummary(rows pgx.Rows, s *summaryRow, keys ...any) error {
	var (
		open                 int32
		reviewers, at, opIDs []string
		kinds                []string
		withdrawn            []bool
		patchsets            []int32
	)
	dest := append(keys, &s.seq, &open, &reviewers, &withdrawn, &patchsets, &at, &opIDs, &kinds)
	if err := rows.Scan(dest...); err != nil {
		return fmt.Errorf("reviewdb: summaries: %w", err)
	}
	s.OpenThreads = int(open)
	for i := range reviewers {
		s.LGTMs = append(s.LGTMs, store.SummaryLGTM{
			Reviewer: reviewers[i], Withdrawn: withdrawn[i], Patchset: int(patchsets[i]),
			At: at[i], OpID: opIDs[i], ClientKind: kinds[i],
		})
	}
	return nil
}

// CommentOps implements store.Reader, through the comment_id index.
func (r reader) CommentOps(ctx context.Context, id, commentID string) ([]store.AuthorOps, error) {
	num, err := reviewNum(id)
	if err != nil || commentID == "" {
		return nil, nil
	}
	rows, err := r.q.Query(ctx,
		`SELECT num, author_ulid, body FROM review_ops WHERE repo_id = $1 AND comment_id = $2 AND num = $3
		 ORDER BY author_ulid COLLATE "C", seq`, r.repo, commentID, num)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: comment ops: %w", err)
	}
	byReview, err := collectOps(rows)
	if err != nil {
		return nil, err
	}
	return byReview[id], nil
}

// replaySummaries folds the op log of each review of the repo that has
// ops, of nums only when nums is not nil: the summaries the stored rows
// must equal, by num.
func (r reader) replaySummaries(ctx context.Context, nums []int32) ([]summaryRow, error) {
	var out []summaryRow
	rows, err := r.q.Query(ctx,
		`SELECT num, max(seq) FROM review_ops WHERE repo_id = $1 AND ($2::int[] IS NULL OR num = ANY($2))
		 GROUP BY num ORDER BY num`, r.repo, nums)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: op logs: %w", err)
	}
	var (
		num int32
		seq int64
	)
	_, err = pgx.ForEachRow(rows, []any{&num, &seq}, func() error {
		out = append(out, summaryRow{num: num, seq: seq})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reviewdb: op logs: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	ids := make([]string, len(out))
	for i, s := range out {
		ids[i] = reviewID(s.num)
	}
	ops, err := r.ReviewsOps(ctx, ids, projection.SummaryOpFilter)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Summary = projection.Summarize(ctx, ids[i], ops[ids[i]])
	}
	return out, nil
}

// CheckSummaries compares every stored summary of every repo with the
// fold of its op log and reports each that differs. Each repo is compared
// in one read-only snapshot, holding no lock, so an append in flight
// cannot show as drift and a long op log never holds up the repo's
// writes. With fix, a repo that drifted is then locked for a short unit
// of work that re-reads only the drifted reviews' ops, folds them again
// and writes their summaries (removing the summaries of reviews with no
// ops left): the rebuild.
func (db *DB) CheckSummaries(ctx context.Context, fix bool) (store.SummaryCheck, error) {
	return db.checkSummaries(ctx, fix, db.applyTimeout)
}

// checkSummaries is CheckSummaries, each fix's locked unit bounded by
// fixTimeout.
func (db *DB) checkSummaries(ctx context.Context, fix bool, fixTimeout time.Duration) (store.SummaryCheck, error) {
	rep := store.SummaryCheck{Fixed: fix, Drift: []store.SummaryDrift{}}
	rows, err := db.pool.Query(ctx, `SELECT repo_id FROM review_repos ORDER BY repo_id`)
	if err != nil {
		return rep, transient(fmt.Errorf("reviewdb: list repos: %w", err))
	}
	repos, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return rep, transient(fmt.Errorf("reviewdb: list repos: %w", err))
	}
	for _, repo := range repos {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		n, drift, err := db.compareRepoSummaries(ctx, repo)
		if err != nil {
			return rep, fmt.Errorf("reviewdb: summaries of %s: %w", repo, err)
		}
		if fix && len(drift) > 0 {
			if err := db.fixRepoSummaries(ctx, repo, drift, fixTimeout); err != nil {
				return rep, fmt.Errorf("reviewdb: fix summaries of %s: %w", repo, err)
			}
		}
		rep.Repos++
		rep.Reviews += n
		rep.Drift = append(rep.Drift, drift...)
	}
	return rep, nil
}

// summaryRepoTimeout bounds one repo's comparison: a read of every op the
// signals fold needs and of every stored summary, in one snapshot.
const summaryRepoTimeout = 30 * time.Second

// compareRepoSummaries is the check's read of one repo: how many reviews
// it compared and how they drifted. It runs in a read-only snapshot and
// takes no lock.
func (db *DB) compareRepoSummaries(ctx context.Context, repo string) (int, []store.SummaryDrift, error) {
	ctx, cancel := context.WithTimeout(ctx, summaryRepoTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	var (
		compared int
		drift    []store.SummaryDrift
	)
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error {
			r := reader{repo: repo, q: limited{q: tx, deadline: deadline}}
			want, err := r.replaySummaries(ctx, nil)
			if err != nil {
				return err
			}
			got, err := r.storedSummaries(ctx, nil)
			if err != nil {
				return err
			}
			compared, drift = compareSummaries(repo, want, got)
			return nil
		})
	if err != nil {
		return 0, nil, transient(err)
	}
	return compared, drift, nil
}

// fixRepoSummaries rewrites the summaries of drift's reviews from their op
// logs, under the repo's lock, within timeout. The lock is a plain FOR
// UPDATE of the repo's row: a repo whose row is gone (deleted since the
// comparison) is skipped, never brought back.
func (db *DB) fixRepoSummaries(ctx context.Context, repo string, drift []store.SummaryDrift, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	nums := make([]int32, 0, len(drift))
	for _, d := range drift {
		if n, err := reviewNum(d.ReviewID); err == nil {
			nums = append(nums, n)
		}
	}
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		r := reader{repo: repo, q: limited{q: tx, deadline: deadline}}
		var one int
		err := r.q.QueryRow(ctx, `SELECT 1 FROM review_repos WHERE repo_id = $1 FOR UPDATE`, repo).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reviewdb: lock repo: %w", err)
		}
		want, err := r.replaySummaries(ctx, nums)
		if err != nil {
			return err
		}
		if err := putSummaries(ctx, r.q, repo, want); err != nil {
			return err
		}
		keep := make([]int32, len(want))
		for i, s := range want {
			keep[i] = s.num
		}
		if _, err := r.q.Exec(ctx,
			`WITH s AS (DELETE FROM review_summaries WHERE repo_id = $1 AND num = ANY($2::int[]) AND num <> ALL($3::int[]))
			 DELETE FROM review_lgtms WHERE repo_id = $1 AND num = ANY($2::int[]) AND num <> ALL($3::int[])`,
			repo, nums, keep); err != nil {
			return fmt.Errorf("reviewdb: drop left over summaries: %w", err)
		}
		return nil
	})
	return transient(err)
}

// compareSummaries pairs the op logs' folds (want) with the stored rows
// (got), both by num, and lists each review where they differ.
func compareSummaries(repo string, want, got []summaryRow) (int, []store.SummaryDrift) {
	stored := make(map[int32]summaryRow, len(got))
	for _, g := range got {
		stored[g.num] = g
	}
	var drift []store.SummaryDrift
	compared := len(want)
	for _, w := range want {
		g, ok := stored[w.num]
		delete(stored, w.num)
		if ok && sameSummary(w, g) {
			continue
		}
		d := store.SummaryDrift{Repo: repo, ReviewID: reviewID(w.num), Want: stateOf(w)}
		if ok {
			d.Got = stateOf(g)
		}
		drift = append(drift, d)
	}
	left := make([]int32, 0, len(stored))
	for num := range stored {
		left = append(left, num)
	}
	slices.Sort(left)
	for _, num := range left {
		compared++
		drift = append(drift, store.SummaryDrift{Repo: repo, ReviewID: reviewID(num), Got: stateOf(stored[num])})
	}
	return compared, drift
}

func sameSummary(a, b summaryRow) bool {
	if a.seq != b.seq || a.OpenThreads != b.OpenThreads || len(a.LGTMs) != len(b.LGTMs) {
		return false
	}
	return len(a.LGTMs) == 0 || reflect.DeepEqual(a.LGTMs, b.LGTMs)
}

func stateOf(s summaryRow) *store.SummaryState {
	return &store.SummaryState{OpsSeq: s.seq, Summary: s.Summary}
}

// rebuildSummaries is migration 00004: the summaries the schema change
// added, filled from every op log. It is CheckSummaries with fix (what an
// operator reruns: gsadmin reviews check-summaries --fix), each repo's
// write given the comparison's longer deadline: nothing else writes while
// the server migrates.
func (db *DB) rebuildSummaries(ctx context.Context, _ *sql.DB) error {
	start := time.Now()
	rep, err := db.checkSummaries(ctx, true, summaryRepoTimeout)
	if err != nil {
		return err
	}
	log.Info("reviewdb: review summaries built from the op logs", "repos", rep.Repos,
		"reviews", rep.Reviews, "written", len(rep.Drift), "ms", strconv.FormatInt(time.Since(start).Milliseconds(), 10))
	return nil
}
