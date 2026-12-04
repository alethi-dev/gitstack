package tally

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestTotals(t *testing.T) {
	Add(context.Background(), Postgres, time.Millisecond) // no totals: nothing to count

	ctx, totals := With(context.Background())
	Add(ctx, Postgres, 2*time.Millisecond)
	Add(ctx, Postgres, 3*time.Millisecond)
	Add(ctx, Bucket, 1500*time.Microsecond)
	Add(context.WithoutCancel(ctx), Git, 0)

	for _, c := range []struct {
		kind Kind
		n    int64
		d    time.Duration
	}{{Postgres, 2, 5 * time.Millisecond}, {Bucket, 1, 1500 * time.Microsecond}, {Git, 1, 0}} {
		if got := totals.Count(c.kind); got != c.n {
			t.Errorf("Count(%d) = %d, want %d", c.kind, got, c.n)
		}
		if got := totals.Time(c.kind); got != c.d {
			t.Errorf("Time(%d) = %v, want %v", c.kind, got, c.d)
		}
	}
}

func TestFromInto(t *testing.T) {
	if From(context.Background()) != nil {
		t.Fatal("From found totals in a bare context")
	}
	if ctx := Into(context.Background(), nil); From(ctx) != nil {
		t.Fatal("Into(nil) added totals")
	}
	_, totals := With(context.Background())
	other := Into(context.Background(), totals)
	if From(other) != totals {
		t.Fatal("Into did not carry the totals")
	}
	Add(other, Bucket, 4*time.Millisecond)
	if totals.Count(Bucket) != 1 || totals.Time(Bucket) != 4*time.Millisecond {
		t.Fatalf("a call counted through Into: %d in %v, want 1 in 4ms", totals.Count(Bucket), totals.Time(Bucket))
	}
}

func TestRepeats(t *testing.T) {
	a := Key("SELECT 1 WHERE x = ?", []any{"u1"})
	if a != Key("SELECT 1 WHERE x = ?", []any{"u1"}) {
		t.Fatal("equal queries hash differently")
	}
	s := "u1"
	if a != Key("SELECT 1 WHERE x = ?", []any{&s}) {
		t.Fatal("a pointer to an equal value hashes differently")
	}
	blob, same := []byte("blob"), []byte("blob")
	if Key("q", []any{blob}) != Key("q", []any{same}) {
		t.Fatal("equal blobs hash differently")
	}
	for _, pair := range [][2]uint64{
		{Key("q", []any{"1"}), Key("q", []any{int64(1)})},
		{Key("q", []any{"ab"}), Key("q", []any{[]byte("ab")})},
		{Key("q", []any{"a", "b"}), Key("q", []any{"ab"})},
		{Key("q", []any{true}), Key("q", []any{int64(1)})},
		{Key("q", []any{nil}), Key("q", nil)},
	} {
		if pair[0] == pair[1] {
			t.Fatal("arguments of different types or splits hash alike")
		}
	}
	for _, other := range []uint64{
		Key("SELECT 1 WHERE x = ?", []any{"u2"}),
		Key("SELECT 2 WHERE x = ?", []any{"u1"}),
		Key("SELECT 1 WHERE x = ?", []any{1}),
		Key("SELECT 1 WHERE x = ?", nil),
	} {
		if other == a {
			t.Fatal("different queries hash alike")
		}
	}

	Query(context.Background(), Postgres, "pg.x", a, 0) // no totals: nothing to count
	ctx, totals := With(context.Background())
	Query(ctx, Postgres, "pg.x", a, time.Millisecond)
	Query(ctx, Postgres, "pg.x", a, time.Millisecond)
	Query(ctx, Postgres, "pg.x", Key("other", nil), 0)
	Query(ctx, Bucket, "bucket.x", a, 0) // another kind: not a repeat
	Query(ctx, Bucket, "bucket.list", 0, 0)
	Query(ctx, Bucket, "bucket.list", 0, 0) // unkeyed: never a repeat
	if got := totals.Repeats(Postgres); got != 1 {
		t.Errorf("Postgres repeats = %d, want 1", got)
	}
	if got := totals.Repeats(Bucket); got != 0 {
		t.Errorf("Bucket repeats = %d, want 0", got)
	}
	if got := totals.Count(Postgres); got != 3 {
		t.Errorf("Postgres count = %d, want 3", got)
	}
	if got := totals.RepeatedQueries(); len(got) != 0 {
		t.Errorf("a totals that is not strict kept %v", got)
	}

	// A write forgets the reads of its kind before it.
	Write(ctx, Postgres, 0)
	Query(ctx, Postgres, "pg.x", a, 0)
	if got := totals.Repeats(Postgres); got != 1 {
		t.Errorf("Postgres repeats after a write and a read = %d, want 1", got)
	}
	Query(ctx, Postgres, "pg.x", a, 0)
	if got := totals.Repeats(Postgres); got != 2 {
		t.Errorf("Postgres repeats after the read again = %d, want 2", got)
	}
	if got := totals.Count(Postgres); got != 6 {
		t.Errorf("Postgres count = %d, want 6 (writes count)", got)
	}

	ctx, totals = With(context.Background())
	totals.Strict()
	Query(ctx, Postgres, "pg.x", a, 0)
	Query(ctx, Postgres, "pg.x", a, 0)
	got := totals.RepeatedQueries()
	if len(got) != 1 || got[0].Name != "pg.x" || !strings.Contains(got[0].First, "TestRepeats") || !strings.Contains(got[0].Again, "tally_test.go") {
		t.Fatalf("strict repeats = %+v; want pg.x with both call sites", got)
	}
}
