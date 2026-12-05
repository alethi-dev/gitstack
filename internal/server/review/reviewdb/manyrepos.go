package reviewdb

import (
	"context"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Reads over many repos at once (store.RepoAdmin): the open records, the
// stack descriptions and the review summaries of every repo a dashboard
// shows, one query each rather than one per repo. Each reads by repo key,
// as the repos' own readers do.

// openRecords reads the open records of each of keys, by key, in review
// number order. A record that fails its checks fails the read, as it fails
// the repo's own list.
func (db *DB) openRecords(ctx context.Context, keys []string) (map[string][]store.Record, error) {
	out := make(map[string][]store.Record, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	rows, err := db.pool.Query(ctx, `SELECT r.repo_id, `+recordSelect+` FROM reviews r
		 WHERE r.repo_id = ANY($1) AND r.status = $2
		 ORDER BY r.repo_id, r.num`, keys, store.StatusOpen)
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: open records: %w", err))
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		x, err := scanRecordKeyed(rows, &key)
		if err != nil {
			return nil, transient(fmt.Errorf("reviewdb: open records: %w", err))
		}
		rev, err := decodeRecord(reviewID(x.num), x)
		if err != nil {
			return nil, err
		}
		out[key] = append(out[key], store.Record{Review: rev, Version: version(x.v)})
	}
	if err := rows.Err(); err != nil {
		return nil, transient(fmt.Errorf("reviewdb: open records: %w", err))
	}
	return out, nil
}

// branchDescriptions reads the stack descriptions of each of keys, by key
// and then branch.
func (db *DB) branchDescriptions(ctx context.Context, keys []string) (map[string]map[string]*store.BranchDescription, error) {
	out := make(map[string]map[string]*store.BranchDescription, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT repo_id, branch, description, updated_at, updated_by FROM stack_descriptions WHERE repo_id = ANY($1)`, keys)
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: descriptions: %w", err))
	}
	defer rows.Close()
	for rows.Next() {
		var (
			key string
			d   store.BranchDescription
			at  time.Time
			by  *string
		)
		if err := rows.Scan(&key, &d.Branch, &d.Description, &at, &by); err != nil {
			return nil, transient(fmt.Errorf("reviewdb: descriptions: %w", err))
		}
		d.UpdatedAt = at.UTC().Format(time.RFC3339Nano)
		if by != nil {
			d.UpdatedBy = *by
		}
		if out[key] == nil {
			out[key] = map[string]*store.BranchDescription{}
		}
		out[key][d.Branch] = &d
	}
	if err := rows.Err(); err != nil {
		return nil, transient(fmt.Errorf("reviewdb: descriptions: %w", err))
	}
	return out, nil
}

// readyLines reads the ready lines of the repos keys name, by key and then
// branch, in one query.
func (db *DB) readyLines(ctx context.Context, keys []string) (map[string]map[string]string, error) {
	out := make(map[string]map[string]string, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT repo_id, branch, num FROM stack_ready_lines WHERE repo_id = ANY($1) AND num IS NOT NULL`, keys)
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: ready lines: %w", err))
	}
	defer rows.Close()
	for rows.Next() {
		var (
			key, branch string
			num         int32
		)
		if err := rows.Scan(&key, &branch, &num); err != nil {
			return nil, transient(fmt.Errorf("reviewdb: ready lines: %w", err))
		}
		if out[key] == nil {
			out[key] = map[string]string{}
		}
		out[key][branch] = reviewID(num)
	}
	if err := rows.Err(); err != nil {
		return nil, transient(fmt.Errorf("reviewdb: ready lines: %w", err))
	}
	return out, nil
}

// reviewSummaries reads the summaries of the reviews keys[i]/nums[i] name,
// by key and then review id. A review with no summary row is left out; a
// pair named twice is read once (its LGTM rows would be folded twice).
func (db *DB) reviewSummaries(ctx context.Context, keys []string, nums []int32) (map[string]map[string]store.Summary, error) {
	out := map[string]map[string]store.Summary{}
	if len(keys) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT s.repo_id, s.num, `+summaryColumns+`
		 FROM (SELECT DISTINCT u.repo_id, u.num FROM unnest($1::text[], $2::int[]) AS u(repo_id, num)) AS w
		 JOIN review_summaries s ON s.repo_id = w.repo_id AND s.num = w.num
		 LEFT JOIN review_lgtms l ON l.repo_id = s.repo_id AND l.num = s.num
		 GROUP BY s.repo_id, s.num, s.ops_seq, s.open_threads`, keys, nums)
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: summaries: %w", err))
	}
	defer rows.Close()
	for rows.Next() {
		var (
			key string
			s   summaryRow
		)
		if err := scanSummary(rows, &s, &key, &s.num); err != nil {
			return nil, transient(err)
		}
		if out[key] == nil {
			out[key] = map[string]store.Summary{}
		}
		out[key][reviewID(s.num)] = s.Summary
	}
	if err := rows.Err(); err != nil {
		return nil, transient(fmt.Errorf("reviewdb: summaries: %w", err))
	}
	return out, nil
}

// OpenRecords implements store.RepoAdmin.
func (c *Conn) OpenRecords(ctx context.Context, repos []store.Repo) ([][]store.Record, error) {
	keys, db, err := c.keyedMany(repos)
	if err != nil {
		return nil, err
	}
	byKey, err := db.openRecords(ctx, keys)
	if err != nil {
		return nil, err
	}
	out := make([][]store.Record, len(keys))
	for i, key := range keys {
		out[i] = byKey[key]
	}
	return out, nil
}

// BranchDescriptionsOf implements store.RepoAdmin.
func (c *Conn) BranchDescriptionsOf(ctx context.Context, repos []store.Repo) ([]map[string]*store.BranchDescription, error) {
	keys, db, err := c.keyedMany(repos)
	if err != nil {
		return nil, err
	}
	byKey, err := db.branchDescriptions(ctx, keys)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]*store.BranchDescription, len(keys))
	for i, key := range keys {
		out[i] = byKey[key]
		if out[i] == nil {
			out[i] = map[string]*store.BranchDescription{}
		}
	}
	return out, nil
}

// ReadyLinesOf implements store.RepoAdmin.
func (c *Conn) ReadyLinesOf(ctx context.Context, repos []store.Repo) ([]map[string]string, error) {
	keys, db, err := c.keyedMany(repos)
	if err != nil {
		return nil, err
	}
	byKey, err := db.readyLines(ctx, keys)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]string, len(keys))
	for i, key := range keys {
		out[i] = byKey[key]
		if out[i] == nil {
			out[i] = map[string]string{}
		}
	}
	return out, nil
}

// ReviewSummariesOf implements store.RepoAdmin.
func (c *Conn) ReviewSummariesOf(ctx context.Context, repos []store.Repo, reviewIDs [][]string) ([]map[string]store.Summary, error) {
	if len(reviewIDs) != len(repos) {
		return nil, fmt.Errorf("reviewdb: summaries: %d repos and %d id lists", len(repos), len(reviewIDs))
	}
	keys, db, err := c.keyedMany(repos)
	if err != nil {
		return nil, err
	}
	type pair struct {
		key string
		num int32
	}
	seen := map[pair]bool{}
	var pairKeys []string
	var pairNums []int32
	for i, ids := range reviewIDs {
		for _, n := range reviewNums(ids) {
			if p := (pair{keys[i], n}); !seen[p] {
				seen[p] = true
				pairKeys = append(pairKeys, keys[i])
				pairNums = append(pairNums, n)
			}
		}
	}
	byKey, err := db.reviewSummaries(ctx, pairKeys, pairNums)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]store.Summary, len(keys))
	for i, key := range keys {
		out[i] = make(map[string]store.Summary, len(reviewIDs[i]))
		for _, id := range reviewIDs[i] {
			// A review with no ops has no summary row: its summary is the
			// zero one, as the repo's own read gives it.
			out[i][id] = byKey[key][id]
		}
	}
	return out, nil
}

// keyedMany is each of repos' key and the connected database.
func (c *Conn) keyedMany(repos []store.Repo) ([]string, *DB, error) {
	keys := make([]string, len(repos))
	for i, repo := range repos {
		key, err := c.keyOf(repo)
		if err != nil {
			return nil, nil, err
		}
		keys[i] = key
	}
	db, err := c.DB()
	if err != nil {
		return nil, nil, err
	}
	return keys, db, nil
}
