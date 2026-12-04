package reviewdb

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/pgtrace"
	"github.com/alethi-dev/gitstack/internal/tally"
)

// tracedRepo is a fresh repo's handle on a DB whose pool counts each round
// trip in the request's totals, as the server's does.
func tracedRepo(t *testing.T) (*store.Handle, string) {
	t.Helper()
	testDB(t) // migrated tables
	cfg, err := pgxpool.ParseConfig(pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = pgtrace.Tracer{Pool: "test"}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	repo := ulid.Make().String()
	b, err := New(pool).Backend(repo)
	if err != nil {
		t.Fatal(err)
	}
	return store.NewHandle(b), repo
}

// roundTrips is how many round trips to Postgres a unit of work doing fn
// makes, its commit included.
func roundTrips(t *testing.T, h *store.Handle, fn func(ctx context.Context, w store.Writer) error) int64 {
	t.Helper()
	ctx, totals := tally.With(context.Background())
	if err := store.Apply(ctx, h, func(w store.Writer) error { return fn(ctx, w) }); err != nil {
		t.Fatal(err)
	}
	return totals.Count(tally.Postgres)
}

func newPush(t *testing.T) store.Push {
	return store.Push{ID: ulid.Make().String(), Branch: "feature", ManifestBlob: randomSHA(t)}
}

func openReview(id string) *store.Review {
	return &store.Review{ReviewID: id, Status: store.StatusOpen, BranchName: "feature", Title: "t",
		CreatedAt: "2026-11-01T00:00:00Z", DefaultMergeKind: store.MergeKindSquash}
}

// A unit's BEGIN goes out with its first statement, its lock with its
// first write, and the writes nothing waits for with the next statement
// or the COMMIT.
func TestUnitRoundTrips(t *testing.T) {
	h, _ := tracedRepo(t)
	nothing := roundTrips(t, h, func(context.Context, store.Writer) error { return nil })
	if nothing != 0 {
		t.Errorf("a unit with no statement made %d round trips, want 0", nothing)
	}
	push := roundTrips(t, h, func(ctx context.Context, w store.Writer) error {
		return w.RecordPush(ctx, newPush(t))
	})
	if push != 1 {
		t.Errorf("a unit writing a push row made %d round trips, want 1 (begin, lock, insert and commit together)", push)
	}
	save := roundTrips(t, h, func(ctx context.Context, w store.Writer) error {
		_, err := w.SaveReview(ctx, openReview("R1"), "")
		return err
	})
	if save != 2 {
		t.Errorf("a unit saving a record made %d round trips, want 2 (begin, lock and the save with its version; commit)", save)
	}
	comment := roundTrips(t, h, func(ctx context.Context, w store.Writer) error {
		op, _ := json.Marshal(map[string]any{"op": "comment_created", "op_id": ulid.Make().String(),
			"comment_id": ulid.Make().String(), "body": "x"})
		return w.AppendOps(ctx, store.OpBundle{ReviewID: "R1", AuthorULID: ulid.Make().String(),
			Ops: []json.RawMessage{op}, At: time.Now()})
	})
	if comment != 3 {
		t.Errorf("a unit appending a comment made %d round trips, want 3 (begin, lock and the seqs; the insert and the summary's read; the summary and commit)", comment)
	}
	readFirst := roundTrips(t, h, func(ctx context.Context, w store.Writer) error {
		if _, _, err := w.LoadReview(ctx, "R1"); err != nil {
			return err
		}
		_, err := w.AllocatePushID(ctx)
		return err
	})
	if readFirst != 3 {
		t.Errorf("a unit reading R1, then allocating a push id made %d round trips, want 3 (begin and the read; the lock and the allocation; commit)", readFirst)
	}
}

// A unit's first write takes the repo's review_repos row, as SELECT ...
// FOR UPDATE takes it, in the round trip that sends the write, and holds
// it until the unit ends; a read before the write takes nothing, and a
// unit that only reads makes no row.
func TestWriteHoldsTheRepoRow(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := ulid.Make().String()
	b, err := db.Backend(repo)
	if err != nil {
		t.Fatal(err)
	}
	h := store.NewHandle(b)
	exists := func() bool {
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM review_repos WHERE repo_id = $1`, repo).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		_, _, err := w.LoadReview(ctx, "R1")
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if exists() {
		t.Error("a unit that only read made the repo's row")
	}
	if _, err := store.AllocatePushID(ctx, h); err != nil {
		t.Fatal(err)
	}
	if !exists() {
		t.Fatal("the repo's first write made no row")
	}
	// FOR KEY SHARE conflicts only with FOR UPDATE: refused, it shows the
	// row is held in that strength.
	held := func() bool {
		_, err := db.pool.Exec(ctx, `SELECT 1 FROM review_repos WHERE repo_id = $1 FOR KEY SHARE NOWAIT`, repo)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			return true
		}
		if err != nil {
			t.Fatal(err)
		}
		return false
	}
	err = store.Apply(ctx, h, func(w store.Writer) error {
		if _, _, err := w.LoadReview(ctx, "R1"); !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if held() {
			t.Error("a read before the unit's first write took the repo's row")
		}
		if _, err := w.AllocatePushID(ctx); err != nil {
			return err
		}
		if !held() {
			t.Error("the unit's first write left the repo's row free")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if held() {
		t.Error("the repo's row is still held after the unit")
	}
}

// A write that waited to go out fails the unit where it goes out: the
// next statement reports it, wrapped as that write, and nothing the unit
// wrote is kept.
func TestUnitWaitingWriteFails(t *testing.T) {
	h, _ := tracedRepo(t)
	ctx := context.Background()
	dup := newPush(t)
	if err := store.Apply(ctx, h, func(w store.Writer) error { return w.RecordPush(ctx, dup) }); err != nil {
		t.Fatal(err)
	}
	// With the commit.
	err := store.Apply(ctx, h, func(w store.Writer) error {
		if _, err := w.SaveReview(ctx, openReview("R1"), ""); err != nil {
			return err
		}
		return w.RecordPush(ctx, dup)
	})
	if err == nil || !strings.Contains(err.Error(), "is already recorded") {
		t.Errorf("a unit whose last write fails: %v, want the push refused as already recorded", err)
	}
	if _, _, err := h.LoadReview(ctx, "R1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("R1 after the unit failed: %v, want it never saved", err)
	}
	// With the next statement.
	err = store.Apply(ctx, h, func(w store.Writer) error {
		if err := w.RecordPush(ctx, dup); err != nil {
			t.Errorf("RecordPush queued the write and failed at once: %v", err)
		}
		_, _, err := w.LoadReview(ctx, "R1")
		if err == nil || !strings.Contains(err.Error(), "is already recorded") {
			t.Errorf("the read after a failed write: %v, want the write's failure", err)
		}
		return err
	})
	if err == nil {
		t.Error("the unit committed past a failed write")
	}
	// With a flush, which reports it at once.
	err = store.Apply(ctx, h, func(w store.Writer) error {
		if _, _, err := w.LoadReview(ctx, "R1"); !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := w.RecordPush(ctx, dup); err != nil {
			return err
		}
		err := w.Flush(ctx)
		if err == nil || !strings.Contains(err.Error(), "is already recorded") {
			t.Errorf("Flush after a failing write: %v, want the write's failure", err)
		}
		return err
	})
	if err == nil {
		t.Error("the unit committed past a failed flush")
	}
	// The handle serves on.
	if err := store.Apply(ctx, h, func(w store.Writer) error { return w.RecordPush(ctx, newPush(t)) }); err != nil {
		t.Errorf("a unit after the failures: %v", err)
	}
}
