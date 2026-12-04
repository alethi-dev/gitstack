package reviewdb

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

// Migrations 00003 and 00004 split the records a database holds into
// columns, patchset rows and reviewer rows, and fold every op log into its
// summary: each record reads back as it was, a record that never loaded
// still fails the same way, and the summaries equal their op logs' folds.
func TestMigrationSplitsRecords(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, pgtest.Fresh(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := New(pool)
	sdb := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { sdb.Close() })
	p, err := provider(sdb, goMigrations(db)...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 2); err != nil {
		t.Fatal(err)
	}

	repo := ulid.Make().String()
	author, reviewer := ulid.Make().String(), ulid.Make().String()
	ps := func(n int, kind string) store.Patchset {
		return store.Patchset{
			Num: n, Kind: kind, TipSHA: randomSHA(t), TipTreeSHA: randomSHA(t), BaseSHA: randomSHA(t),
			CommitSHAs: []string{randomSHA(t), randomSHA(t)}, BranchPushID: "P1",
			CreatedAt: "2026-10-20T10:00:0" + string(rune('0'+n)) + "Z", PushedByULID: author,
		}
	}
	open := &store.Review{
		ReviewID: "R2", Repo: "app", BranchName: "feat", BaseBranch: "main", PositionInStack: 1,
		AuthorULID: author, Title: "open", Status: store.StatusOpen, CreatedAt: "2026-10-20T10:00:00Z",
		DefaultMergeKind: store.MergeKindSquash, ReviewerULIDs: []string{"wren", reviewer},
		Patchsets: []store.Patchset{ps(1, store.PatchsetKindInitial), ps(2, store.PatchsetKindForcePush)},
	}
	open.Patchsets[1].OldTipSHA, open.Patchsets[1].Predecessor = open.Patchsets[0].TipSHA, "R2/1"
	landed := &store.Review{
		ReviewID: "R10", Repo: "app", BranchName: "feat", BaseBranch: "main", PositionInStack: 2,
		AuthorULID: author, Title: "landed", Status: store.StatusLanded, CreatedAt: "2026-10-20T10:00:00Z",
		LandedAt: "2026-10-21T10:00:00Z", LandedMergeKind: store.MergeKindSquash, LandedCommitSHA: randomSHA(t),
		DefaultMergeKind: store.MergeKindSquash, Patchsets: []store.Patchset{ps(1, store.PatchsetKindInitial)},
	}
	empty := &store.Review{
		ReviewID: "R3", Repo: "app", BranchName: "other", Status: store.StatusAbandoned, AuthorULID: author,
		DefaultMergeKind: store.MergeKindSquash, Patchsets: []store.Patchset{},
	}
	// Patchsets null, and patchsets whose commit lists are empty and null.
	none := &store.Review{
		ReviewID: "R5", Repo: "app", BranchName: "other", Status: store.StatusAbandoned, AuthorULID: author,
		DefaultMergeKind: store.MergeKindSquash,
	}
	lists := &store.Review{
		ReviewID: "R6", Repo: "app", BranchName: "other", Status: store.StatusOpen, AuthorULID: author,
		DefaultMergeKind: store.MergeKindSquash,
		Patchsets:        []store.Patchset{ps(1, store.PatchsetKindInitial), ps(2, store.PatchsetKindRebase)},
	}
	lists.Patchsets[0].CommitSHAs = []string{}
	lists.Patchsets[1].CommitSHAs = nil
	if _, err := pool.Exec(ctx, `INSERT INTO review_repos (repo_id, cut_over, records_version) VALUES ($1, true, 9)`, repo); err != nil {
		t.Fatal(err)
	}
	plantOld := func(num int, body []byte) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO reviews (repo_id, num, version, record, updated) VALUES ($1, $2, $3, $4::text::jsonb, now())`,
			repo, num, int64(num), string(body)); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []*store.Review{open, landed, empty, none, lists} {
		body, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		plantOld(map[string]int{"R2": 2, "R10": 10, "R3": 3, "R5": 5, "R6": 6}[r.ReviewID], body)
	}
	plantOld(4, []byte(`{"review_id":"R4","status":"open","patchsets":"none"}`))
	root := ulid.Make().String()
	opsOf := func(author string, ops ...map[string]any) {
		t.Helper()
		for _, o := range ops {
			o["op_id"], o["author"], o["created_at"] = ulid.Make().String(), author, "2026-10-20T11:00:00Z"
			body, _ := json.Marshal(o)
			if _, err := pool.Exec(ctx,
				`INSERT INTO review_ops (repo_id, num, author_ulid, bundle, op_id, kind, at, body)
				 VALUES ($1, 2, $2, 0, $3, $4, now(), $5::text::jsonb)`,
				repo, author, o["op_id"], o["op"], string(body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	opsOf(reviewer, map[string]any{"op": "comment_created", "comment_id": root, "body": "why"},
		map[string]any{"op": "lgtm_given", "patchset": 2})
	opsOf(author, map[string]any{"op": "comment_created", "comment_id": ulid.Make().String(), "parent_id": root, "body": "because"})

	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	h := store.NewHandle(mustBackend(t, db, repo))
	for _, want := range []*store.Review{open, landed, empty, none, lists} {
		got, _, err := h.LoadReview(ctx, want.ReviewID)
		if err != nil {
			t.Fatal(err)
		}
		if want == empty {
			// An empty list is kept as it was written.
			if got.Patchsets == nil {
				t.Errorf("R3's empty patchsets read back as null")
			}
		}
		a, _ := json.Marshal(got)
		b, _ := json.Marshal(want)
		if string(a) != string(b) {
			t.Errorf("%s after the migration:\n got %s\nwant %s", want.ReviewID, a, b)
		}
	}
	if _, _, err := h.LoadReview(ctx, "R4"); !errors.Is(err, store.ErrInvalidRecord) {
		t.Errorf("R4 (patchsets not a list) loads: %v", err)
	}
	scan, err := h.ScanReviewRecords(ctx, func(store.Record) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Unloadable) != 1 || scan.Unloadable[0].Kind != store.AuditKindDecode {
		t.Errorf("scan after the migration = %+v, want R4 alone, a decode failure", scan)
	}
	ids, err := h.ListReviewIDs(ctx)
	if err != nil || !slices.Equal(ids, []string{"R2", "R3", "R4", "R5", "R6", "R10"}) {
		t.Errorf("ListReviewIDs = %v, %v", ids, err)
	}
	var reviewers []string
	rows, err := pool.Query(ctx, `SELECT reviewer_ulid FROM review_reviewers WHERE repo_id = $1`, repo)
	if err != nil {
		t.Fatal(err)
	}
	if reviewers, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(reviewers, []string{reviewer}) {
		t.Errorf("review_reviewers = %v, %v; want the ULID entry alone", reviewers, err)
	}
	sums, err := h.ReviewSummaries(ctx, []string{"R2", "R10"})
	if err != nil {
		t.Fatal(err)
	}
	s := sums["R2"]
	if len(sums) != 1 || s.OpenThreads != 1 || len(s.LGTMs) != 1 || s.LGTMs[0].Reviewer != reviewer || s.LGTMs[0].Patchset != 2 {
		t.Errorf("summaries after the migration = %+v; want R2's thread and LGTM", sums)
	}
	replay, err := projection.ReplaySignalStates(ctx, h, []string{"R2"})
	if err != nil {
		t.Fatal(err)
	}
	if replay["R2"].OpenThreads != s.OpenThreads {
		t.Errorf("replay open threads %d, summary %d", replay["R2"].OpenThreads, s.OpenThreads)
	}
	check, err := db.CheckSummaries(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(check.Drift) != 0 || check.Reviews != 1 {
		t.Errorf("check after the migration = %+v; want R2 compared and no drift", check)
	}
	// Down refuses: the way back is a restore.
	if _, err := p.DownTo(ctx, 2); err == nil {
		t.Error("migrated down past 00003")
	}
}

func mustBackend(t *testing.T, db *DB, repo string) store.Backend {
	t.Helper()
	b, err := db.Backend(repo)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The check finds a summary that drifted from its op log, and a summary
// left over with no ops, and with fix rewrites both.
func TestCheckSummariesFindsAndFixesDrift(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	b, repo := newRepo(t)
	h := store.NewHandle(b)
	author := ulid.Make().String()
	lgtm, _ := json.Marshal(map[string]any{"op": "lgtm_given", "op_id": ulid.Make().String(), "patchset": 1, "author": author})
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		return w.AppendOps(ctx, store.OpBundle{ReviewID: "R1", AuthorULID: author, Ops: []json.RawMessage{lgtm}})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE review_lgtms SET withdrawn = true WHERE repo_id = $1`, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx,
		`INSERT INTO review_summaries (repo_id, num, ops_seq, open_threads) VALUES ($1, 9, 1, 3)`, repo); err != nil {
		t.Fatal(err)
	}
	mine := func(c store.SummaryCheck) []string {
		var out []string
		for _, d := range c.Drift {
			if d.Repo == repo {
				out = append(out, d.ReviewID)
			}
		}
		return out
	}
	check, err := db.CheckSummaries(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := mine(check); !slices.Equal(got, []string{"R1", "R9"}) {
		t.Fatalf("check found %v, want R1 (an LGTM marked withdrawn) and R9 (no ops)", got)
	}
	if _, err := db.CheckSummaries(ctx, true); err != nil {
		t.Fatal(err)
	}
	check, err = db.CheckSummaries(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := mine(check); len(got) != 0 {
		t.Errorf("after the fix the check still finds %v", got)
	}
	sums, err := h.ReviewSummaries(ctx, []string{"R1", "R9"})
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 1 || len(sums["R1"].LGTMs) != 1 || sums["R1"].LGTMs[0].Withdrawn {
		t.Errorf("after the fix summaries = %+v; want R1's active LGTM alone", sums)
	}
}

// A build from before 00003 cannot leave half a row: its record writes
// carry the status, which the split record never holds, and are refused.
// A row that holds none of the columns anyway (written around the store)
// is reported by the scan as a record that does not load, and the reads
// that fail closed refuse it as invalid rather than failing to read.
func TestOldBuildRowsAfterTheMigration(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	b, repo := newRepo(t)
	h := store.NewHandle(b)
	good := &store.Review{
		ReviewID: "R1", Repo: "app", BranchName: "feat", BaseBranch: "main", AuthorULID: ulid.Make().String(),
		Title: "good", Status: store.StatusOpen, DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: randomSHA(t), CommitSHAs: []string{randomSHA(t)}}},
	}
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		_, err := w.SaveReview(ctx, good, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	old, err := json.Marshal(&store.Review{ReviewID: "R2", Repo: "app", Status: store.StatusOpen, Patchsets: good.Patchsets})
	if err != nil {
		t.Fatal(err)
	}
	// The old build's insert, as it wrote it.
	if _, err := db.pool.Exec(ctx,
		`INSERT INTO reviews (repo_id, num, version, record, updated) VALUES ($1, 2, 99, $2::text::jsonb, now())`,
		repo, string(old)); err == nil || !strings.Contains(err.Error(), "reviews_record_split") {
		t.Fatalf("an old build's record insert: err = %v, want the reviews_record_split refusal", err)
	}
	// A row with no status column, no record status and no patchset rows.
	if _, err := db.pool.Exec(ctx,
		`INSERT INTO reviews (repo_id, num, version, record, updated) VALUES ($1, 3, 99, '{"review_id":"R3","repo":"app"}', now())`,
		repo); err != nil {
		t.Fatal(err)
	}
	loaded := map[string]bool{}
	scan, err := h.ScanReviewRecords(ctx, func(r store.Record) { loaded[r.Review.ReviewID] = true })
	if err != nil {
		t.Fatal(err)
	}
	if scan.Walked != 2 || !loaded["R1"] || len(scan.Unloadable) != 1 ||
		scan.Unloadable[0].ReviewID != "R3" || scan.Unloadable[0].Kind != store.AuditKindValidation {
		t.Errorf("scan = %+v, loaded %v; want R1 loaded and R3 reported as a validation failure", scan, loaded)
	}
	if _, err := h.ListReviewRecords(ctx, store.Filter{}); !errors.Is(err, store.ErrInvalidRecord) {
		t.Errorf("ListReviewRecords past R3: err = %v, want ErrInvalidRecord", err)
	}
	if _, _, err := h.LoadReview(ctx, "R3"); !errors.Is(err, store.ErrInvalidRecord) {
		t.Errorf("LoadReview(R3): err = %v, want ErrInvalidRecord", err)
	}
}

// The fix locks a repo with a plain FOR UPDATE of its row: a repo deleted
// since the comparison is skipped, and its row is not brought back.
func TestFixSkipsADeletedRepo(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	repo := ulid.Make().String()
	drift := []store.SummaryDrift{{Repo: repo, ReviewID: "R1"}}
	if err := db.fixRepoSummaries(ctx, repo, drift, time.Second); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM review_repos WHERE repo_id = $1`, repo).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("the fix made a review_repos row for a repo that has none")
	}
}
