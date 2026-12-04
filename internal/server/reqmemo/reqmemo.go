// Package reqmemo keeps the app lookups a request repeats, for the rest of
// that request. Each layer of a request that needs the signed-in user, the
// repo with its grants, the user's org memberships or the namespace's plan
// reads it again; with a memo in the request's context, the stores'
// decorators (users.Memoized, registry.Memoized,
// registry.MemoizedOrgMembers, billing.Resolver.Memoized) answer the
// repeats from it instead
// (docs/design/2026-10-24-storage-performance.md, the retake's fix 1).
//
// The rules:
//
//   - A memo belongs to one request: With installs it where the request
//     starts (the telemetry middleware, the two hook handlers) and nothing
//     outlives the request's context. Without one, Load just loads, so
//     background jobs and tests that build no request see no memo.
//   - Any write clears it, all of it. The decorators clear after their
//     own writes, and the app database's driver clears after every
//     statement that writes and on every commit (internal/server/db), so a
//     write that goes round the decorators (a db.Tx closure, a raw query)
//     clears it too.
//   - A load that raced a clear is not kept: a read that started before a
//     write and answers after it may carry the old value, so only its
//     caller gets it. Nor is a lookup that failed.
//   - Concurrent misses on one key load once (a request's parallel reads,
//     such as the review queue's per-repo errgroup, ask for the same org's
//     members); the others wait and take a copy.
//   - Every caller gets its own copy. Callers change what a store hands
//     them (the auth middleware sets User.OrgMemberships), so Load stores
//     a clone and hands out a clone.
package reqmemo

import (
	"context"
	"sync"
	"time"
)

// Key names one memoized value. Kind says whose it is: each decorator
// uses values of its own unexported type, so two decorators' IDs never
// meet. ID is the lookup's argument, as the decorator normalizes it.
type Key struct {
	Kind any
	ID   string
}

// memo is one request's values. gen counts clears, so a load can tell
// whether one happened while it ran.
type memo struct {
	// started is when the request began (With), for Started.
	started time.Time

	mu   sync.Mutex
	gen  uint64
	vals map[Key]any
	// loading is the keys a load is out for, each closed when it ends.
	loading map[Key]chan struct{}
	// once is the request's Once calls, which a Clear keeps.
	once map[any]*onceCall
}

// onceCall is one Once: done closes when f has returned ok.
type onceCall struct {
	done chan struct{}
	ok   bool
}

type ctxKey struct{}

// With returns ctx carrying a new, empty memo, in place of any it carried.
func With(ctx context.Context) context.Context {
	return context.WithValue(ctx, ctxKey{}, &memo{started: time.Now(), vals: map[Key]any{}, loading: map[Key]chan struct{}{}, once: map[any]*onceCall{}})
}

// Started is when ctx's request began (when With ran), and false without
// a memo. The storage core's reads use it: a request's reads of one repo
// share one check of the truth made after the request began.
func Started(ctx context.Context) (time.Time, bool) {
	m := from(ctx)
	if m == nil {
		return time.Time{}, false
	}
	return m.started, true
}

func from(ctx context.Context) *memo {
	m, _ := ctx.Value(ctxKey{}).(*memo)
	return m
}

// Active reports whether ctx carries a memo.
func Active(ctx context.Context) bool { return from(ctx) != nil }

// Clear drops every value ctx's memo holds. It is a no-op without a memo.
func Clear(ctx context.Context) {
	m := from(ctx)
	if m == nil {
		return
	}
	m.mu.Lock()
	m.gen++
	clear(m.vals)
	m.mu.Unlock()
}

// Load returns the value memoized under k, or loads it. On a miss it calls
// load, which reports whether its value may be kept (a lookup that failed
// should not be). Unless it may not, or a Clear ran meanwhile, Load keeps
// a clone of the value under k and under every key also names for it (nil
// for none): a user read by ULID is the same user read by handle. clone
// must copy everything a caller could change; a value with no pointers,
// slices or maps can pass itself through. Without a memo in ctx, Load is
// load.
//
// Concurrent misses on one key load once: the first caller loads and the
// others wait for it, then take a copy of what it kept. When it kept
// nothing (a Clear overtook it, or load said not to), they load again
// rather than share what it read. load must not Load its own key.
func Load[T any](ctx context.Context, k Key, clone func(T) T, load func() (T, bool), also func(T) []Key) T {
	m := from(ctx)
	if m == nil {
		v, _ := load()
		return v
	}
	m.mu.Lock()
	for {
		if v, ok := m.vals[k]; ok {
			m.mu.Unlock()
			return clone(v.(T))
		}
		wait, loading := m.loading[k]
		if !loading {
			break
		}
		m.mu.Unlock()
		<-wait
		m.mu.Lock()
	}
	done := make(chan struct{})
	m.loading[k] = done
	gen := m.gen
	m.mu.Unlock()

	var v T
	keep := false
	defer func() {
		m.mu.Lock()
		if keep && m.gen == gen {
			kept := clone(v)
			m.vals[k] = kept
			if also != nil {
				for _, ak := range also(v) {
					m.vals[ak] = kept
				}
			}
		}
		delete(m.loading, k)
		close(done)
		m.mu.Unlock()
	}()
	v, keep = load()
	return v
}

// Once runs f the first time a caller asks for k in ctx's request, and
// gives every caller in the request f's answer; concurrent callers wait for
// the first. A Clear does not forget it: it is a fact about the request,
// not a memoized value (the entity cache reads its table versions once a
// request this way). Without a memo in ctx, Once runs f each time.
func Once(ctx context.Context, k any, f func() bool) bool {
	m := from(ctx)
	if m == nil {
		return f()
	}
	m.mu.Lock()
	if c, ok := m.once[k]; ok {
		m.mu.Unlock()
		<-c.done
		return c.ok
	}
	c := &onceCall{done: make(chan struct{})}
	m.once[k] = c
	m.mu.Unlock()
	defer close(c.done)
	c.ok = f()
	return c.ok
}
