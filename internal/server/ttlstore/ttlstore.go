// Package ttlstore holds short-lived state that one request writes and a
// later request reads: OAuth state tokens, CLI login handshakes, GitHub App
// install bounces and rate-limit buckets (#312,
// docs/design/2026-09-30-scale-out.md).
//
// Callers reach that state through Store, never through a map of their own.
// Memory keeps it in this process; Shared keeps it in the app database's
// ttl_entries table, so every server reads what any other wrote and a
// sign-in that starts on one server finishes on another
// (docs/design/2026-11-15-no-volume.md, "Shared sign-in state, as built").
// State that spans requests across servers uses Shared; a per-process
// cache or a limit on a hot path stays on Memory.
package ttlstore

import (
	"context"
	"errors"
	"time"
)

// ErrFull is returned by Put and Update when the store is at its key cap,
// refuses new keys, and holds no expired entry it could reclaim.
var ErrFull = errors.New("ttlstore: store full")

// Store holds values under string keys, each with its own expiry. An entry
// is live until its expiry: from then on no method returns it, and the
// first method to find it, or Sweep, removes it. All methods are safe for
// concurrent use.
//
// Every method takes a context and can fail: a shared backend reaches its
// database on each call. A caller treats an error as "unknown", never as
// "missing": a sign-in whose state cannot be read fails with a retryable
// error rather than starting over or succeeding.
type Store[V any] interface {
	// Put stores v under key until expires, replacing any entry under key.
	Put(ctx context.Context, key string, v V, expires time.Time) error
	// Get returns the live value under key.
	Get(ctx context.Context, key string) (V, bool, error)
	// Take returns the live value under key and removes it in one step,
	// so only one caller ever gets it.
	Take(ctx context.Context, key string) (V, bool, error)
	// Update reads and replaces the entry under key in one atomic step.
	// fn gets the live value (ok false when there is none) and returns the
	// new value with its expiry, or keep false to remove the entry. fn must
	// not call the store. A shared backend may call fn more than once (it
	// retries when a concurrent write wins) and stores only the last call's
	// result, so fn must have no side effects beyond recording its result,
	// and must record that result on every path.
	Update(ctx context.Context, key string, fn func(v V, ok bool) (next V, expires time.Time, keep bool)) error
	// Len reports how many entries the store holds, counting expired ones
	// not yet removed.
	Len(ctx context.Context) (int, error)
	// Sweep removes every expired entry.
	Sweep(ctx context.Context) error
}
