package reviewdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

var (
	dbOnce sync.Once
	shared *DB
	dbErr  error
)

// testDB is the package's DB on its pgtest database, migrated once.
func testDB(t *testing.T) *DB {
	t.Helper()
	url := pgtest.URL(t)
	dbOnce.Do(func() {
		ctx := context.Background()
		pool, err := pgxpool.New(ctx, url)
		if err != nil {
			dbErr = err
			return
		}
		shared = New(pool)
		dbErr = shared.Migrate(ctx)
	})
	if dbErr != nil {
		t.Fatal(dbErr)
	}
	return shared
}

// newRepo is a fresh repo's backend and its id.
func newRepo(t *testing.T) (store.Backend, string) {
	t.Helper()
	id := ulid.Make().String()
	b, err := testDB(t).Backend(id)
	if err != nil {
		t.Fatal(err)
	}
	return b, id
}

func randomSHA(t *testing.T) string {
	var b [20]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b[:])
}

// TestContract runs the review data store's contract suite against Postgres,
// its only implementation.
func TestContract(t *testing.T) {
	storetest.Run(t, func(t *testing.T) storetest.Fixture {
		b, repo := newRepo(t)
		return storetest.Fixture{
			Handle: store.NewHandle(b),
			Open:   func(*testing.T) *store.Handle { return store.NewHandle(b) },
			Commit: randomSHA,
			PlantRecord: func(t *testing.T, reviewID string, body []byte) {
				plantRecord(t, testDB(t), repo, reviewID, body)
			},
			Summarize:  projection.Summarize,
			SummaryOps: projection.SummaryOpFilter,
		}
	})
}

func TestMigrateIsIdempotent(t *testing.T) {
	if err := testDB(t).Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestBackendNeedsRepoID(t *testing.T) {
	if _, err := testDB(t).Backend(""); err == nil {
		t.Fatal("served a backend for a repo with no id")
	}
}

// TestGeneratedColumns pins the columns queries filter on to the record
// and op JSON they come from.
func TestGeneratedColumns(t *testing.T) {
	ctx := context.Background()
	b, repo := newRepo(t)
	h := store.NewHandle(b)
	landed := randomSHA(t)
	r := &store.Review{
		ReviewID: "R7", Repo: "app", BranchName: "feat", BaseBranch: "release", Status: store.StatusLanded,
		AuthorULID: ulid.Make().String(), LandedCommitSHA: landed, DefaultMergeKind: store.MergeKindSquash,
		CreatedAt: "2026-10-20T10:00:00Z",
	}
	commentID, threadID := ulid.Make().String(), ulid.Make().String()
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		if _, err := w.SaveReview(ctx, r, ""); err != nil {
			return err
		}
		created, _ := json.Marshal(map[string]any{"op": "comment_created", "op_id": ulid.Make().String(), "comment_id": commentID, "body": "x"})
		resolved, _ := json.Marshal(map[string]any{"op": "thread_resolved", "op_id": ulid.Make().String(), "thread_id": threadID})
		return w.AppendOps(ctx, store.OpBundle{ReviewID: "R7", AuthorULID: r.AuthorULID, Ops: []json.RawMessage{created, resolved}, At: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	var status, branch, base, sha string
	var version int64
	if err := testDB(t).pool.QueryRow(ctx,
		`SELECT status, branch, base_branch, landed_commit_sha, version FROM reviews WHERE repo_id = $1 AND num = 7`, repo).
		Scan(&status, &branch, &base, &sha, &version); err != nil {
		t.Fatal(err)
	}
	if status != store.StatusLanded || branch != "feat" || base != "release" || sha != landed {
		t.Errorf("columns = %q %q %q %q", status, branch, base, sha)
	}
	_, v, err := h.LoadReview(ctx, "R7")
	if err != nil {
		t.Fatal(err)
	}
	if v != fmt.Sprintf("v%d", version) {
		t.Errorf("version token %q, row version %d: want the v<n> spelling", v, version)
	}
	rows, err := testDB(t).pool.Query(ctx,
		`SELECT kind, comment_id, bundle = min(seq) OVER () FROM review_ops WHERE repo_id = $1 ORDER BY seq`, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := []struct{ kind, id string }{{"comment_created", commentID}, {"thread_resolved", threadID}}
	i := 0
	for rows.Next() {
		var kind, id string
		var firstSeq bool
		if err := rows.Scan(&kind, &id, &firstSeq); err != nil {
			t.Fatal(err)
		}
		if i >= len(want) || kind != want[i].kind || id != want[i].id || !firstSeq {
			t.Errorf("op %d = %s %s (bundle is first seq: %v)", i, kind, id, firstSeq)
		}
		i++
	}
	if i != len(want) {
		t.Errorf("%d ops, want %d", i, len(want))
	}
}

// TestRecordsVersionCountsRecordWrites pins what bumps a repo's
// records_version (the ReviewIndex fingerprint, step 10): record and
// description writes, not ops, counters, journals or CI requests.
func TestRecordsVersionCountsRecordWrites(t *testing.T) {
	ctx := context.Background()
	b, repo := newRepo(t)
	h := store.NewHandle(b)
	recordsVersion := func() int64 {
		var v int64
		if err := testDB(t).pool.QueryRow(ctx,
			`SELECT coalesce((SELECT records_version FROM review_repos WHERE repo_id = $1), 0)`, repo).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	step := func(name string, bumps bool, fn func(w store.Writer) error) {
		t.Helper()
		before := recordsVersion()
		if err := store.Apply(ctx, h, fn); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if moved := recordsVersion() != before; moved != bumps {
			t.Errorf("%s: records_version moved = %v, want %v", name, moved, bumps)
		}
	}
	author := ulid.Make().String()
	r := &store.Review{ReviewID: "R1", Status: store.StatusOpen, AuthorULID: author, DefaultMergeKind: store.MergeKindSquash}
	step("save review", true, func(w store.Writer) error { _, err := w.SaveReview(ctx, r, ""); return err })
	step("append ops", false, func(w store.Writer) error {
		op, _ := json.Marshal(map[string]any{"op": "lgtm_given", "op_id": ulid.Make().String(), "patchset": 1})
		return w.AppendOps(ctx, store.OpBundle{ReviewID: "R1", AuthorULID: author, Ops: []json.RawMessage{op}, At: time.Now()})
	})
	step("allocate", false, func(w store.Writer) error { _, err := w.AllocatePushID(ctx); return err })
	step("journal", false, func(w store.Writer) error { return w.WriteLandJournal(ctx, "J1", []byte(`{}`)) })
	step("CI request", false, func(w store.Writer) error { return w.SetCIRequest(ctx, "R1", randomSHA(t), "") })
	step("save description", true, func(w store.Writer) error {
		_, err := w.SaveBranchDescription(ctx, &store.BranchDescription{Branch: "b", Description: "d", UpdatedAt: "2026-10-20T10:00:00Z"}, "")
		return err
	})
	step("delete absent review", false, func(w store.Writer) error { return w.DeleteReview(ctx, "R9") })
	step("delete review", true, func(w store.Writer) error { return w.DeleteReview(ctx, "R1") })
	step("delete description", true, func(w store.Writer) error { return w.DeleteBranchDescription(ctx, "b") })
}

// TestReviewIDsPastEveryRecord: a review number is past the counter and
// past every record the repo holds, so a counter that fell behind its
// records never hands out a number a record has; and the counter never
// goes down.
func TestReviewIDsPastEveryRecord(t *testing.T) {
	ctx := context.Background()
	b, _ := newRepo(t)
	h := store.NewHandle(b)
	alloc := func() int {
		t.Helper()
		n, err := store.AllocateReviewID(ctx, h)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := alloc(); n != 1 {
		t.Fatalf("first allocation = %d, want 1", n)
	}
	// A record written past the counter (as an import or a restore can
	// leave one).
	r := &store.Review{ReviewID: "R40", Status: store.StatusOpen, AuthorULID: ulid.Make().String(), DefaultMergeKind: store.MergeKindSquash}
	if _, err := store.SaveReview(ctx, h, r, ""); err != nil {
		t.Fatal(err)
	}
	if n := alloc(); n != 41 {
		t.Errorf("allocation after R40's record = %d, want 41", n)
	}
	// Deleting the record does not lower the counter.
	if err := store.Apply(ctx, h, func(w store.Writer) error { return w.DeleteReview(ctx, "R40") }); err != nil {
		t.Fatal(err)
	}
	if n := alloc(); n != 42 {
		t.Errorf("allocation after R40's delete = %d, want 42", n)
	}
	// The push counter is its own.
	if n, err := store.AllocatePushID(ctx, h); err != nil || n != 1 {
		t.Errorf("AllocatePushID = %d, %v; want 1", n, err)
	}
}

// TestConcurrentBundlesStayContiguous: bundles appended at once by several
// writers on one review each come back whole and in order, since the repo
// row lock serializes them.
func TestConcurrentBundlesStayContiguous(t *testing.T) {
	ctx := context.Background()
	b, _ := newRepo(t)
	h := store.NewHandle(b)
	author := ulid.Make().String()
	const writers, size = 6, 20
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := range writers {
		// Each writer is an operation of its own, with its own handle.
		h := store.NewHandle(b)
		wg.Go(func() {
			var bundle []json.RawMessage
			for j := range size {
				op, _ := json.Marshal(map[string]any{"op": "comment_created", "op_id": ulid.Make().String(), "body": fmt.Sprintf("%d/%d", i, j)})
				bundle = append(bundle, op)
			}
			errs <- store.Apply(ctx, h, func(w store.Writer) error {
				return w.AppendOps(ctx, store.OpBundle{ReviewID: "R1", AuthorULID: author, Ops: bundle, At: time.Now()})
			})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	ops, err := h.UserOps(ctx, "R1", author)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != writers*size {
		t.Fatalf("%d ops, want %d", len(ops), writers*size)
	}
	for k := 0; k < len(ops); k += size {
		var first struct{ Body string }
		_ = json.Unmarshal(ops[k], &first)
		var w int
		fmt.Sscanf(first.Body, "%d/", &w)
		for j := range size {
			var o struct{ Body string }
			_ = json.Unmarshal(ops[k+j], &o)
			if want := fmt.Sprintf("%d/%d", w, j); o.Body != want {
				t.Fatalf("op %d = %q, want %q: a bundle was split or reordered", k+j, o.Body, want)
			}
		}
	}
}

// A unit of work that began and ran past its deadline is ErrUnitDeadline
// (and ErrUnavailable, for callers that only ask that); the deadline is
// the one the caller asked for with store.WithUnitTimeout. A unit whose
// caller gave up is neither.
func TestApplyUnitDeadline(t *testing.T) {
	b, _ := newRepo(t)
	h := store.NewHandle(b)
	slow := func(ctx context.Context) error {
		return store.Apply(ctx, h, func(w store.Writer) error {
			if _, err := w.AllocatePushID(ctx); err != nil {
				return err
			}
			time.Sleep(150 * time.Millisecond)
			_, err := w.AllocatePushID(ctx)
			return err
		})
	}
	err := slow(store.WithUnitTimeout(context.Background(), 50*time.Millisecond))
	if !errors.Is(err, store.ErrUnitDeadline) || !errors.Is(err, store.ErrUnavailable) {
		t.Errorf("a unit past its deadline: %v; want ErrUnitDeadline and ErrUnavailable", err)
	}
	if err := slow(store.WithUnitTimeout(context.Background(), time.Second)); err != nil {
		t.Errorf("a unit within the deadline it asked for: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if err := slow(ctx); err == nil || errors.Is(err, store.ErrUnitDeadline) {
		t.Errorf("a unit whose caller gave up: %v; want an error that is not ErrUnitDeadline", err)
	}
}

// CatchupFailing, the review_catchup_failing alarm's gauge, counts the
// branches of every repo with store.CatchupStrikes failures or more in a
// row, and a branch leaves the count once a record clears its failures.
func TestCatchupFailingCountsStruckBranches(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	before, err := db.CatchupFailing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := newRepo(t)
	h := store.NewHandle(b)
	strike := func(branch string) {
		t.Helper()
		if err := store.Apply(ctx, h, func(w store.Writer) error {
			_, err := w.NoteCatchupFailure(ctx, branch, "boom")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for range store.CatchupStrikes - 1 {
		strike("feature")
		strike("other")
	}
	if n, _ := db.CatchupFailing(ctx); n != before {
		t.Errorf("after %d strikes, CatchupFailing = %d; want %d", store.CatchupStrikes-1, n, before)
	}
	strike("feature")
	if n, _ := db.CatchupFailing(ctx); n != before+1 {
		t.Errorf("after %d strikes, CatchupFailing = %d; want %d", store.CatchupStrikes, n, before+1)
	}
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		return w.RecordManifest(ctx, "feature", "", randomSHA(t), []byte(`{}`))
	}); err != nil {
		t.Fatal(err)
	}
	if n, _ := db.CatchupFailing(ctx); n != before {
		t.Errorf("after a record, CatchupFailing = %d; want %d", n, before)
	}
}

// plantRecord stores body as reviewID's record in repo with no checks, the
// way a record written before a check it fails would sit in the table.
func plantRecord(t *testing.T, db *DB, repo, reviewID string, body []byte) {
	t.Helper()
	num, err := reviewNum(reviewID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var v int64
	err = db.pool.QueryRow(ctx,
		`INSERT INTO review_repos (repo_id, records_version) VALUES ($1, 1)
		 ON CONFLICT (repo_id) DO UPDATE SET records_version = review_repos.records_version + 1
		 RETURNING records_version`, repo).Scan(&v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, PlantRecordStatement, repo, num, v, string(body)); err != nil {
		t.Fatal(err)
	}
}

// RoundTrip, server_health's review_pg_rtt_ms, times an empty query on an
// open connection.
func TestRoundTrip(t *testing.T) {
	db := testDB(t)
	d, err := db.RoundTrip(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if d <= 0 || d > 5*time.Second {
		t.Fatalf("round trip = %v, want a short positive time", d)
	}
}

// TestListReviewRecordsByIDs pins Filter.ReviewIDs: only the named
// reviews, in number order, an unknown or malformed id left out, and an
// empty list keeping nothing.
func TestListReviewRecordsByIDs(t *testing.T) {
	ctx := context.Background()
	b, _ := newRepo(t)
	h := store.NewHandle(b)
	for _, id := range []string{"R1", "R2", "R3", "R10"} {
		if err := store.Apply(ctx, h, func(w store.Writer) error {
			_, err := w.SaveReview(ctx, &store.Review{ReviewID: id, Repo: "app", BranchName: "feat", Status: store.StatusOpen,
				AuthorULID: ulid.Make().String(), DefaultMergeKind: store.MergeKindSquash, CreatedAt: "2026-10-20T10:00:00Z"}, "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		ids  []string
		want []string
	}{
		{[]string{"R10", "R2", "R7", "nope"}, []string{"R2", "R10"}},
		{[]string{}, nil},
		{nil, []string{"R1", "R2", "R3", "R10"}},
	} {
		recs, err := h.ListReviewRecords(ctx, store.Filter{ReviewIDs: c.ids})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range recs {
			got = append(got, r.Review.ReviewID)
			if r.Version == "" {
				t.Errorf("%s read with no version", r.Review.ReviewID)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("ReviewIDs %q kept %q, want %q", c.ids, got, c.want)
		}
	}
}

// TestListReviewRecordsNewestLanded pins Filter.NewestLanded and
// BaseBranch: the newest lands onto a branch, a land's reviews kept whole
// when they share the cut's second, every review landed since
// LandedSince, and a landed review with no land time left out.
func TestListReviewRecordsNewestLanded(t *testing.T) {
	ctx := context.Background()
	b, _ := newRepo(t)
	h := store.NewHandle(b)
	for _, r := range []struct{ id, status, base, at string }{
		{"R1", store.StatusLanded, "main", "2026-11-17T10:00:00Z"},
		{"R2", store.StatusLanded, "main", "2026-11-18T11:00:00Z"},
		{"R3", store.StatusLanded, "main", "2026-11-18T12:00:00Z"},
		{"R4", store.StatusLanded, "main", "2026-11-18T12:00:00Z"},
		{"R5", store.StatusLanded, "main", "2026-11-18T13:00:00Z"},
		{"R6", store.StatusLanded, "release", "2026-11-18T14:00:00Z"},
		{"R7", store.StatusOpen, "main", ""},
		{"R8", store.StatusLanded, "main", ""},
	} {
		if err := store.Apply(ctx, h, func(w store.Writer) error {
			_, err := w.SaveReview(ctx, &store.Review{ReviewID: r.id, Repo: "app", BranchName: "feat", BaseBranch: r.base,
				Status: r.status, LandedAt: r.at, AuthorULID: ulid.Make().String(), DefaultMergeKind: store.MergeKindSquash,
				CreatedAt: "2026-11-17T09:00:00Z"}, "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		f    store.Filter
		want []string
	}{
		{"newest two, the cut's land whole", store.Filter{BaseBranch: "main", NewestLanded: 2}, []string{"R3", "R4", "R5"}},
		{"newest one, and today's", store.Filter{BaseBranch: "main", NewestLanded: 1, LandedSince: since}, []string{"R2", "R3", "R4", "R5"}},
		{"newest on any base", store.Filter{NewestLanded: 1}, []string{"R6"}},
		{"more than there are", store.Filter{BaseBranch: "main", NewestLanded: 10, NoPatchsets: true}, []string{"R1", "R2", "R3", "R4", "R5"}},
		{"base branch alone", store.Filter{BaseBranch: "release"}, []string{"R6"}},
	} {
		recs, err := h.ListReviewRecords(ctx, c.f)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var got []string
		for _, r := range recs {
			got = append(got, r.Review.ReviewID)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: kept %q, want %q", c.name, got, c.want)
		}
	}
}
