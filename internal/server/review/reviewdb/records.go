package reviewdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Review records: one reviews row per review. The fields pages show and
// filter on are columns, the patchsets are review_patchsets rows, and the
// record (jsonb) holds the rest of store.Review. A read puts the three back
// together; a save splits them, in one statement.

// recordSelect is the select list every record read scans with scanRecord:
// the row's num, record and version, its columns, and its patchsets as one
// JSON array in patchset order (null with none).
const recordSelect = recordColumns + `,
	(SELECT jsonb_agg(jsonb_build_object(
		'num', p.patchset, 'kind', p.kind, 'tip_sha', p.tip_sha, 'tip_tree_sha', p.tip_tree_sha,
		'base_sha', p.base_sha, 'base_tree_sha', p.base_tree_sha, 'commit_shas', p.commit_shas,
		'old_tip_sha', p.old_tip_sha, 'predecessor', p.predecessor, 'branch_push_id', p.branch_push_id,
		'created_at', p.created, 'pushed_by_ulid', p.pushed_by_ulid,
		'pushed_by_github_id', p.pushed_by_github_id, 'pushed_by_agent', p.pushed_by_agent,
		'rewrite_id', p.rewrite_id) ORDER BY p.patchset)
	 FROM review_patchsets p WHERE p.repo_id = r.repo_id AND p.num = r.num)`

// recordColumns is recordSelect without the patchsets.
const recordColumns = `r.num, r.record, r.version, coalesce(r.status, ''), coalesce(r.branch, ''),
	coalesce(r.base_branch, ''), coalesce(r.landed_commit_sha, ''), r.author_ulid, r.title, r.created`

// storedRow is one reviews row as recordSelect reads it.
type storedRow struct {
	num                          int32
	record                       []byte
	v                            int64
	status, branch, base, landed string
	author, title, created       string
	patchsets                    []byte
}

func scanRecord(row pgx.Row) (storedRow, error) {
	return scanRecordKeyed(row)
}

// scanRecordKeyed is scanRecord for a select whose columns before
// recordSelect's are keys.
func scanRecordKeyed(row pgx.Row, keys ...any) (storedRow, error) {
	var x storedRow
	err := row.Scan(append(keys, &x.num, &x.record, &x.v, &x.status, &x.branch, &x.base, &x.landed,
		&x.author, &x.title, &x.created, &x.patchsets)...)
	return x, err
}

// columnKeys are the record's JSON fields that live in columns or rows
// rather than in the stored record.
var columnKeys = []string{"status", "branch_name", "base_branch", "landed_commit_sha", "author_ulid", "title", "created_at"}

// LoadReview implements store.Reader.
func (r reader) LoadReview(ctx context.Context, id string) (*store.Review, string, error) {
	num, err := reviewNum(id)
	if err != nil {
		// A malformed id names no review; callers render not found.
		return nil, "", fmt.Errorf("%w: %w", store.ErrNotFound, err)
	}
	x, err := scanRecord(r.q.QueryRow(ctx,
		`SELECT `+recordSelect+` FROM reviews r WHERE r.repo_id = $1 AND r.num = $2`, r.repo, num))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", store.ErrNotFound
	}
	if err != nil {
		return nil, "", fmt.Errorf("reviewdb: load %s: %w", id, err)
	}
	rev, err := decodeRecord(id, x)
	if err != nil {
		return nil, "", err
	}
	return rev, version(x.v), nil
}

// decodeRecord puts the row for id back together and checks it as a save
// does. Unknown fields are ignored, as the git reader ignored them.
func decodeRecord(id string, x storedRow) (*store.Review, error) {
	rev, _, err := checkRecord(id, x)
	if err != nil {
		return nil, store.InvalidRecord(err)
	}
	return rev, nil
}

// checkRecord is decodeRecord with the audit kind of a record that fails:
// store.AuditKindDecode for a body that is not a Review,
// store.AuditKindValidation for one that fails the checks a save makes.
// The columns and patchset rows win over the record's own fields; a
// record holds those only when it was planted around a save (a test, or
// one with no patchsets to move).
func checkRecord(id string, x storedRow) (*store.Review, string, error) {
	var rev store.Review
	if err := json.Unmarshal(x.record, &rev); err != nil {
		return nil, store.AuditKindDecode, fmt.Errorf("reviewdb: parse record %s: %w", id, err)
	}
	rev.Status, rev.BranchName, rev.BaseBranch, rev.LandedCommitSHA = x.status, x.branch, x.base, x.landed
	rev.AuthorULID, rev.Title, rev.CreatedAt = x.author, x.title, x.created
	if x.patchsets != nil {
		rev.Patchsets = nil
		if err := json.Unmarshal(x.patchsets, &rev.Patchsets); err != nil {
			return nil, store.AuditKindDecode, fmt.Errorf("reviewdb: parse patchsets of %s: %w", id, err)
		}
	}
	if rev.ReviewID != id {
		return nil, store.AuditKindValidation, fmt.Errorf("reviewdb: record %s holds review %q", id, rev.ReviewID)
	}
	if err := store.CheckReview(&rev); err != nil {
		return nil, store.AuditKindValidation, fmt.Errorf("reviewdb: record %s: %w", id, err)
	}
	return &rev, "", nil
}

// queryRecords runs a record query (recordSelect from reviews r) and reads
// every row before it returns, so no caller works with a query open.
func (r reader) queryRecords(ctx context.Context, what, query string, args ...any) ([]storedRow, error) {
	rows, err := r.q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: %s: %w", what, err)
	}
	defer rows.Close()
	var all []storedRow
	for rows.Next() {
		x, err := scanRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("reviewdb: %s: %w", what, err)
		}
		all = append(all, x)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewdb: %s: %w", what, err)
	}
	return all, nil
}

// ScanReviewRecords implements store.Reader: every row of the repo in one
// query, each record that fails decodeRecord reported rather than fatal.
// The rows are read before fn runs, so fn never runs with a query open.
func (r reader) ScanReviewRecords(ctx context.Context, fn func(store.Record)) (store.RecordScan, error) {
	all, err := r.queryRecords(ctx, "scan reviews",
		`SELECT `+recordSelect+` FROM reviews r WHERE r.repo_id = $1 ORDER BY r.num`, r.repo)
	if err != nil {
		return store.RecordScan{}, err
	}
	scan := store.RecordScan{Walked: len(all)}
	for _, x := range all {
		id := reviewID(x.num)
		rev, kind, err := checkRecord(id, x)
		if err != nil {
			scan.Unloadable = append(scan.Unloadable, store.AuditFinding{
				ReviewID: id, BlobSHA: version(x.v), Kind: kind, Error: err.Error(),
			})
			continue
		}
		fn(store.Record{Review: rev, Version: version(x.v)})
	}
	return scan, nil
}

// SaveReview implements store.Writer: an insert when oldVersion is "", an
// update compared on the version otherwise. The row, its patchset rows and
// its reviewer rows are written by one statement, and only when the
// insert or the compare succeeds.
func (w *writer) SaveReview(ctx context.Context, rev *store.Review, oldVersion string) (string, error) {
	if err := store.CheckReview(rev); err != nil {
		return "", err
	}
	num, err := reviewNum(rev.ReviewID)
	if err != nil {
		return "", err
	}
	seen := make(map[int]bool, len(rev.Patchsets))
	for _, p := range rev.Patchsets {
		if seen[p.Num] {
			return "", fmt.Errorf("reviewdb: save %s: patchset %d appears twice", rev.ReviewID, p.Num)
		}
		seen[p.Num] = true
	}
	body, err := storedRecord(rev)
	if err != nil {
		return "", err
	}
	patchsets := []byte("[]")
	if len(rev.Patchsets) > 0 {
		if patchsets, err = json.Marshal(rev.Patchsets); err != nil {
			return "", fmt.Errorf("reviewdb: marshal %s: %w", rev.ReviewID, err)
		}
	}
	var (
		tip, pushed *string
		current     *int32
	)
	if n := len(rev.Patchsets); n > 0 {
		last := rev.Patchsets[n-1]
		ps := int32(last.Num)
		tip, current, pushed = &last.TipSHA, &ps, &last.CreatedAt
	}
	var old int64
	if oldVersion != "" {
		var ok bool
		if old, ok = parseVersion(oldVersion); !ok {
			return "", store.ErrContention
		}
	}
	w.lock()
	// The row takes the repo's records_version, bumped in the same
	// statement (ver): one round trip for the bump and the save.
	write := `INSERT INTO reviews (repo_id, num, version, record, status, branch, base_branch, landed_commit_sha,
		                     author_ulid, title, created, tip_sha, patchset, pushed, updated)
		 VALUES ($1, $2, (SELECT v FROM ver), $3::text::jsonb, $4, $5, $6, nullif($7, ''), $8, $9, $10, $11, $12, $13, now())
		 ON CONFLICT (repo_id, num) DO NOTHING
		 RETURNING num`
	if oldVersion != "" {
		write = `UPDATE reviews SET version = (SELECT v FROM ver), record = $3::text::jsonb, status = $4, branch = $5,
		        base_branch = $6, landed_commit_sha = nullif($7, ''), author_ulid = $8, title = $9, created = $10,
		        tip_sha = $11, patchset = $12, pushed = $13, updated = now()
		 WHERE repo_id = $1 AND num = $2 AND version = $16
		 RETURNING num`
	}
	args := []any{w.repo, num, string(body), rev.Status, rev.BranchName, rev.BaseBranch, rev.LandedCommitSHA,
		rev.AuthorULID, rev.Title, rev.CreatedAt, tip, current, pushed, string(patchsets), reviewerULIDs(rev.ReviewerULIDs)}
	if oldVersion != "" {
		args = append(args, old)
	}
	var (
		saved int
		v     *int64
	)
	if err := w.q.QueryRow(ctx, `WITH ver AS (`+bumpVersion+`), rec AS (`+write+`)`+saveRows+`
		 SELECT (SELECT count(*) FROM rec), (SELECT v FROM ver)`, args...).Scan(&saved, &v); err != nil {
		return "", fmt.Errorf("reviewdb: save %s: %w", rev.ReviewID, err)
	}
	if v == nil {
		return "", fmt.Errorf("reviewdb: save %s: the repo has no review_repos row to version it", rev.ReviewID)
	}
	if saved == 0 {
		return "", store.ErrContention
	}
	return version(*v), nil
}

// bumpVersion bumps the repo's ($1) records_version and returns the new
// value as v: a CTE of the statement that writes the record or
// description taking it.
const bumpVersion = `UPDATE review_repos SET records_version = records_version + 1 WHERE repo_id = $1 RETURNING records_version AS v`

// saveRows is the rest of a save's statement after its rec CTE (the
// reviews row written, or nothing when the insert or compare refused):
// the patchset rows set to $14 (the patchsets as JSON) and the reviewer
// rows to $15, each written only when rec holds the row.
const saveRows = `,
	ps AS (
		SELECT * FROM jsonb_to_recordset($14::text::jsonb) AS p(num integer, kind text, tip_sha text,
			tip_tree_sha text, base_sha text, base_tree_sha text, commit_shas text[], old_tip_sha text,
			predecessor text, branch_push_id text, created_at text, pushed_by_ulid text, pushed_by_github_id bigint,
			pushed_by_agent boolean)
	),
	ps_gone AS (
		DELETE FROM review_patchsets d USING rec
		WHERE d.repo_id = $1 AND d.num = $2 AND d.patchset NOT IN (SELECT ps.num FROM ps)
	),
	ps_put AS (
		INSERT INTO review_patchsets (repo_id, num, patchset, kind, tip_sha, tip_tree_sha, base_sha,
			base_tree_sha, commit_shas, old_tip_sha, predecessor, branch_push_id, created, pushed_by_ulid, pushed_by_github_id,
			pushed_by_agent)
		SELECT $1, $2, ps.num, coalesce(ps.kind, ''), coalesce(ps.tip_sha, ''), coalesce(ps.tip_tree_sha, ''),
			coalesce(ps.base_sha, ''), coalesce(ps.base_tree_sha, ''), ps.commit_shas,
			coalesce(ps.old_tip_sha, ''), coalesce(ps.predecessor, ''), coalesce(ps.branch_push_id, ''),
			coalesce(ps.created_at, ''), coalesce(ps.pushed_by_ulid, ''), coalesce(ps.pushed_by_github_id, 0),
			coalesce(ps.pushed_by_agent, false)
		FROM ps, rec
		ON CONFLICT (repo_id, num, patchset) DO UPDATE SET kind = excluded.kind, tip_sha = excluded.tip_sha,
			tip_tree_sha = excluded.tip_tree_sha, base_sha = excluded.base_sha,
			base_tree_sha = excluded.base_tree_sha, commit_shas = excluded.commit_shas,
			old_tip_sha = excluded.old_tip_sha, predecessor = excluded.predecessor,
			branch_push_id = excluded.branch_push_id, created = excluded.created,
			pushed_by_ulid = excluded.pushed_by_ulid, pushed_by_github_id = excluded.pushed_by_github_id,
			pushed_by_agent = excluded.pushed_by_agent
		WHERE (review_patchsets.kind, review_patchsets.tip_sha, review_patchsets.tip_tree_sha,
			review_patchsets.base_sha, review_patchsets.base_tree_sha, review_patchsets.commit_shas,
			review_patchsets.old_tip_sha, review_patchsets.predecessor, review_patchsets.branch_push_id,
			review_patchsets.created, review_patchsets.pushed_by_ulid, review_patchsets.pushed_by_github_id,
			review_patchsets.pushed_by_agent)
		IS DISTINCT FROM (excluded.kind, excluded.tip_sha, excluded.tip_tree_sha, excluded.base_sha,
			excluded.base_tree_sha, excluded.commit_shas, excluded.old_tip_sha, excluded.predecessor,
			excluded.branch_push_id, excluded.created, excluded.pushed_by_ulid, excluded.pushed_by_github_id,
			excluded.pushed_by_agent)
	),
	rv_gone AS (
		DELETE FROM review_reviewers d USING rec
		WHERE d.repo_id = $1 AND d.num = $2 AND d.reviewer_ulid <> ALL($15::text[])
	),
	rv_put AS (
		INSERT INTO review_reviewers (repo_id, num, reviewer_ulid)
		SELECT $1, $2, u FROM unnest($15::text[]) AS u, rec
		ON CONFLICT DO NOTHING
	)`

// storedRecord is the record column for rev: rev as it marshals, less
// the fields columns and rows hold. The patchsets stay in it only when
// there are none to move, so an empty list reads back as it was written.
func storedRecord(rev *store.Review) ([]byte, error) {
	full, err := json.Marshal(rev)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: marshal %s: %w", rev.ReviewID, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(full, &fields); err != nil {
		return nil, fmt.Errorf("reviewdb: marshal %s: %w", rev.ReviewID, err)
	}
	for _, k := range columnKeys {
		delete(fields, k)
	}
	if len(rev.Patchsets) > 0 {
		delete(fields, "patchsets")
	}
	return json.Marshal(fields)
}

// reviewerULIDs is the review_reviewers rows of a record's reviewer list:
// its entries that are user ULIDs, each once.
func reviewerULIDs(entries []string) []string {
	out := []string{}
	for _, e := range entries {
		if ulid.Valid(e) && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out
}

// DeleteReview implements store.Writer, with the review's patchset and
// reviewer rows. Its ops and their summary stay, as its op refs did in
// git.
func (w *writer) DeleteReview(ctx context.Context, id string) error {
	num, err := reviewNum(id)
	if errors.Is(err, errNoSuchReview) {
		return nil
	}
	if err != nil {
		return err
	}
	w.lock()
	var deleted int
	err = w.q.QueryRow(ctx,
		`WITH gone AS (DELETE FROM reviews WHERE repo_id = $1 AND num = $2 RETURNING num),
		      ps AS (DELETE FROM review_patchsets WHERE repo_id = $1 AND num = $2),
		      rv AS (DELETE FROM review_reviewers WHERE repo_id = $1 AND num = $2)
		 SELECT count(*) FROM gone`, w.repo, num).Scan(&deleted)
	if err != nil {
		return fmt.Errorf("reviewdb: delete %s: %w", id, err)
	}
	if deleted > 0 {
		if _, err := w.nextVersion(ctx); err != nil {
			return err
		}
	}
	return nil
}

// ListReviewRecords implements store.Reader: one query, filtered in SQL,
// ordered by review number, with each record's patchsets unless the
// filter leaves them out. A record that fails its checks fails the whole
// list: the land and rebase paths pick patchsets out of it and must not
// plan around a hole.
func (r reader) ListReviewRecords(ctx context.Context, f store.Filter) ([]store.Record, error) {
	args := []any{r.repo, f.Status, f.Branch, f.Repo, f.AuthorULID}
	// The landed commit, branch set and reviewer are plain predicates, so
	// the lookup uses reviews_by_landed_commit, reviews_by_branch or the
	// reviewer rows whatever plan the statement gets.
	where := ""
	if f.LandedCommitSHA != "" {
		args = append(args, f.LandedCommitSHA)
		where += fmt.Sprintf(" AND r.landed_commit_sha = $%d", len(args))
	}
	if len(f.Branches) > 0 {
		args = append(args, f.Branches)
		where += fmt.Sprintf(" AND r.branch = ANY($%d)", len(args))
	}
	if f.ReviewerULID != "" {
		args = append(args, f.ReviewerULID)
		where += fmt.Sprintf(` AND EXISTS (SELECT 1 FROM review_reviewers v
			WHERE v.repo_id = r.repo_id AND v.num = r.num AND v.reviewer_ulid = $%d)`, len(args))
	}
	if f.BaseBranch != "" {
		args = append(args, f.BaseBranch)
		where += fmt.Sprintf(" AND r.base_branch = $%d", len(args))
	}
	if f.Lanes {
		where += " AND r.branch LIKE '@%'"
	}
	if f.ReviewIDs != nil {
		nums := reviewNums(f.ReviewIDs)
		if len(nums) == 0 {
			return nil, nil
		}
		args = append(args, nums)
		where += fmt.Sprintf(" AND r.num = ANY($%d)", len(args))
	}
	sel := recordSelect
	if f.NoPatchsets {
		sel = recordColumns + `, NULL::jsonb`
	}
	where += `
		   AND ($2 = '' OR r.status = $2)
		   AND ($3 = '' OR r.branch = $3)
		   AND ($4 = '' OR r.record->>'repo' = $4)
		   AND ($5 = '' OR r.author_ulid = $5)`
	query := `SELECT ` + sel + ` FROM reviews r WHERE r.repo_id = $1` + where + ` ORDER BY r.num`
	if f.NewestLanded > 0 {
		query, args = newestLanded(sel, where, args, f)
	}
	all, err := r.queryRecords(ctx, "list reviews", query, args...)
	if err != nil {
		return nil, err
	}
	var out []store.Record
	for _, x := range all {
		rev, err := decodeRecord(reviewID(x.num), x)
		if err != nil {
			return nil, err
		}
		out = append(out, store.Record{Review: rev, Version: version(x.v)})
	}
	return out, nil
}

// newestLanded is ListReviewRecords' query for a Filter with NewestLanded
// set: the landed rows that match where, numbered by land time, keep the
// ones that landed at or after the NewestLanded'th newest's time, or
// LandedSince when that is earlier. Only those rows' records and
// patchsets are read; the rest of the history costs the scan of its land
// times.
func newestLanded(sel, where string, args []any, f store.Filter) (string, []any) {
	since := ""
	if !f.LandedSince.IsZero() {
		since = f.LandedSince.UTC().Format(time.RFC3339)
	}
	args = append(args, f.NewestLanded, since)
	n, s := "$"+strconv.Itoa(len(args)-1), "$"+strconv.Itoa(len(args))
	return `SELECT ` + sel + ` FROM reviews r
		 WHERE r.repo_id = $1 AND r.num IN (
		   SELECT k.num FROM (
		     SELECT r.num, r.record->>'landed_at' COLLATE "C" AS at,
		            nth_value(r.record->>'landed_at', ` + n + `) OVER (ORDER BY r.record->>'landed_at' COLLATE "C" DESC NULLS LAST
		              ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING) AS cut
		       FROM reviews r
		      WHERE r.repo_id = $1 AND r.status = 'landed'` + where + `) k
		    WHERE k.at >= least(nullif(` + s + `, ''), coalesce(k.cut, '')))
		 ORDER BY r.num`, args
}

// ListReviewIDs implements store.Reader.
func (r reader) ListReviewIDs(ctx context.Context) ([]string, error) {
	rows, err := r.q.Query(ctx,
		`SELECT num FROM reviews WHERE repo_id = $1 ORDER BY num`, r.repo)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: list review ids: %w", err)
	}
	nums, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		return nil, fmt.Errorf("reviewdb: list review ids: %w", err)
	}
	out := make([]string, len(nums))
	for i, n := range nums {
		out[i] = reviewID(n)
	}
	return out, nil
}

// PatchsetTips implements store.Reader, from the patchset rows alone.
func (r reader) PatchsetTips(ctx context.Context) ([]store.PatchsetTip, error) {
	rows, err := r.q.Query(ctx,
		`SELECT num, patchset, tip_sha FROM review_patchsets
		 WHERE repo_id = $1 AND tip_sha ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'
		 ORDER BY num, patchset`, r.repo)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: patchset tips: %w", err)
	}
	defer rows.Close()
	var out []store.PatchsetTip
	for rows.Next() {
		var (
			num, ps int32
			tip     string
		)
		if err := rows.Scan(&num, &ps, &tip); err != nil {
			return nil, fmt.Errorf("reviewdb: patchset tips: %w", err)
		}
		out = append(out, store.PatchsetTip{ReviewID: reviewID(num), Num: int(ps), TipSHA: tip})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewdb: patchset tips: %w", err)
	}
	return out, nil
}

// RecordsVersion implements store.Reader: the repo's records_version,
// which every record and description write bumps; v0 before the repo's
// first write.
func (r reader) RecordsVersion(ctx context.Context) (string, error) {
	var v int64
	err := r.q.QueryRow(ctx, `SELECT records_version FROM review_repos WHERE repo_id = $1`, r.repo).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return version(0), nil
	}
	if err != nil {
		return "", fmt.Errorf("reviewdb: records version: %w", err)
	}
	return version(v), nil
}

// ReviewVersions implements store.Reader.
func (r reader) ReviewVersions(ctx context.Context, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	nums := reviewNums(ids)
	if len(nums) == 0 {
		return out, nil
	}
	rows, err := r.q.Query(ctx,
		`SELECT num, version FROM reviews WHERE repo_id = $1 AND num = ANY($2)`, r.repo, nums)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: review versions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			num int32
			v   int64
		)
		if err := rows.Scan(&num, &v); err != nil {
			return nil, fmt.Errorf("reviewdb: review versions: %w", err)
		}
		out[reviewID(num)] = version(v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewdb: review versions: %w", err)
	}
	return out, nil
}
