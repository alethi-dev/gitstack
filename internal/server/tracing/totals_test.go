package tracing

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/tally"
)

func TestTotalsAttributes(t *testing.T) {
	ctx, totals := tally.With(context.Background())
	tally.Query(ctx, tally.Postgres, "pg.select repos", 7, time.Millisecond)
	tally.Query(ctx, tally.Postgres, "pg.select repos", 7, time.Millisecond) // the same again
	tally.Query(ctx, tally.Postgres, "pg.select reviews", 8, 1500*time.Microsecond)
	tally.Add(ctx, tally.Git, 0)
	tally.Add(ctx, tally.Bucket, 2500*time.Microsecond)
	tally.AddBytes(ctx, tally.Bucket, 4096)
	tally.Add(ctx, tally.BucketRequest, 0)
	tally.Add(ctx, tally.BucketRequest, 0)

	got := map[string]any{}
	for _, kv := range TotalsAttributes(totals) {
		got[string(kv.Key)] = kv.Value.AsInterface()
	}
	want := map[string]any{
		"gs.pg.count": int64(3), "gs.pg.ms": 3.5, "gs.pg.repeats": int64(1),
		"gs.git.count":    int64(1),
		"gs.bucket.count": int64(1), "gs.bucket.ms": 2.5, "gs.bucket.bytes_in": int64(4096),
		"gs.bucket.requests": int64(2),
	}
	if len(got) != len(want) {
		t.Fatalf("attributes = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}
