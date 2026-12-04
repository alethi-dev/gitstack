package objstore

import (
	"context"
	"io"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/tally"
)

// Counted wraps s so each call counts in the request's totals
// (tally.Bucket, the request span's gs.bucket.count and gs.bucket.ms),
// with a span of its own (bucket.put, bucket.get, ...): the bucket calls
// a request waits on under the storage core. A call is
// timed until it answers, so a download's time is to its first bytes,
// not its whole body, and a listing counts once whatever its pages. A
// put's span carries its size. The storage jobs count in each pass's
// root span (jobs.Traced), and the warm-up after a deploy in its own
// (job.review-catchup.warm-up); other work with no request counts
// nowhere. The storage node wraps the core's store in it.
func Counted(s Store) Store {
	if _, ok := s.(counted); ok {
		return s
	}
	return counted{s}
}

type counted struct{ s Store }

// call starts one call's span and returns the context for it and what
// ends the span and counts the call.
func call(ctx context.Context, op string, attrs ...attribute.KeyValue) (context.Context, func()) {
	start := time.Now()
	ctx, end := tracing.Start(ctx, "bucket."+op, attrs...)
	return ctx, func() {
		end()
		tally.Add(ctx, tally.Bucket, time.Since(start))
	}
}

func (c counted) Put(ctx context.Context, key string, body io.Reader, size int64, sum Sum) error {
	ctx, done := call(ctx, "put", attribute.Int64("size", size))
	defer done()
	return c.s.Put(ctx, key, body, size, sum)
}

func (c counted) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	ctx, done := call(ctx, "get")
	defer done()
	return c.s.Get(ctx, key)
}

func (c counted) GetRange(ctx context.Context, key string, offset, n int64) (io.ReadCloser, error) {
	ctx, done := call(ctx, "get_range")
	defer done()
	return c.s.GetRange(ctx, key, offset, n)
}

func (c counted) List(ctx context.Context, prefix string, fn func(Object) error) error {
	ctx, done := call(ctx, "list")
	defer done()
	return c.s.List(ctx, prefix, fn)
}

func (c counted) First(ctx context.Context, prefix string) (Object, bool, error) {
	ctx, done := call(ctx, "first")
	defer done()
	return c.s.First(ctx, prefix)
}

func (c counted) Delete(ctx context.Context, key string) error {
	ctx, done := call(ctx, "delete")
	defer done()
	return c.s.Delete(ctx, key)
}
