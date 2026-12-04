// Package tally counts one request's round trips to each store it reads,
// the time they took, and for the bucket the bytes they brought in. The server's request span carries the counts
// (tracing.TotalsAttributes), so a latency query can group by them without
// joining child spans. It has no dependencies, so the packages that count
// (gitcmd, which the gs client also builds in, and the database drivers)
// stay free of the telemetry libraries.
package tally

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Kind is a store a request makes round trips to.
type Kind int

const (
	// Postgres is a query on Postgres: the app tables and the review data.
	Postgres Kind = iota
	// Git is a git process. Only counted: the caller runs the process, so
	// its time is not seen where it is counted.
	Git
	// Bucket is a call to the object store (internal/storage/objstore):
	// the storage core's packs. Timed to the call's answer; reading a
	// download's body is not in it.
	Bucket
	// BucketRequest is one HTTP request to the bucket, counted only. A
	// Bucket call can make several: a listing's pages, a put's resends,
	// the HEAD that settles a put's 412. These are what the provider
	// bills.
	BucketRequest
	// NumKinds is the number of kinds.
	NumKinds
)

// Totals is one request's counts. Safe for concurrent use: a request's
// reads run in parallel.
type Totals struct {
	n  [NumKinds]atomic.Int64
	ns [NumKinds]atomic.Int64
	// in is the bytes each kind's round trips brought in (AddBytes).
	in [NumKinds]atomic.Int64

	// The repeats (repeats.go): every query key seen, with where it ran
	// when strict.
	strict  atomic.Bool
	mu      sync.Mutex
	seen    map[seenKey]string
	repeats [NumKinds]int64
	found   []Repeat
}

type key struct{}

// With returns ctx carrying a new Totals, and that Totals.
func With(ctx context.Context) (context.Context, *Totals) {
	t := &Totals{}
	return context.WithValue(ctx, key{}, t), t
}

// From is ctx's Totals, nil without one.
func From(ctx context.Context) *Totals {
	t, _ := ctx.Value(key{}).(*Totals)
	return t
}

// Into returns ctx counting into t, for work another goroutine or
// process does on a request's behalf (the storage core's commit step,
// which a git hook asks for on a connection of its own). A nil t returns
// ctx unchanged.
func Into(ctx context.Context, t *Totals) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, key{}, t)
}

// Add counts one round trip of kind taking d against ctx's Totals; nothing
// without one.
func Add(ctx context.Context, kind Kind, d time.Duration) {
	t, _ := ctx.Value(key{}).(*Totals)
	if t == nil {
		return
	}
	t.n[kind].Add(1)
	t.ns[kind].Add(int64(d))
}

// AddBytes counts n bytes that kind's round trips brought in against
// ctx's Totals (a download's body as it is read); nothing without one.
func AddBytes(ctx context.Context, kind Kind, n int64) {
	t, _ := ctx.Value(key{}).(*Totals)
	if t == nil {
		return
	}
	t.in[kind].Add(n)
}

// Bytes is the bytes kind's round trips brought in.
func (t *Totals) Bytes(kind Kind) int64 { return t.in[kind].Load() }

// Count is how many round trips of kind were counted.
func (t *Totals) Count(kind Kind) int64 { return t.n[kind].Load() }

// Time is how long the round trips of kind took, together.
func (t *Totals) Time(kind Kind) time.Duration { return time.Duration(t.ns[kind].Load()) }
