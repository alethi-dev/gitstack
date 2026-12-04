package ttlstore

import (
	"context"
	"sync"
	"time"
)

// Options bound a Memory or a Shared store. The zero value is an
// unbounded store. Shared honors them with the differences its doc lists.
type Options[V any] struct {
	// MaxKeys caps how many entries the store holds; 0 means no cap. A
	// write of a new key at the cap first removes every expired entry, and
	// if the store is still full it refuses the write with ErrFull, or with
	// EvictOldest removes the least recently written entry instead.
	MaxKeys     int
	EvictOldest bool

	// Group and MaxPerGroup cap entries per group (for example per user).
	// A write of a new key whose group already holds MaxPerGroup entries
	// first removes that group's least recently written entry. The store
	// indexes entries by group, so the cap costs O(MaxPerGroup) per write,
	// not a scan of the store.
	Group       func(V) string
	MaxPerGroup int

	// OnGroupEvict, when set, is called for each entry the per-group cap
	// removes, after the store's lock is released. Callers count it, so a
	// storm of evictions (many requests sharing one group key) shows up.
	// Shared does not read the evicted entries back, so it passes an
	// empty key and a zero value: only the count is reliable.
	OnGroupEvict func(key string, v V)

	// OnExpire, when set, is called for each expired entry the store
	// removes, after the store's lock is released. Memory calls it from
	// whichever method finds the entry expired; Shared only from Sweep,
	// at least once per entry.
	OnExpire func(key string, v V)
}

// Memory is the in-process Store: a map guarded by one mutex.
type Memory[V any] struct {
	now  func() time.Time
	opts Options[V]

	mu    sync.Mutex
	items map[string]entry[V]
	seq   uint64
	// groups indexes keys by Group(v), when the per-group cap is on.
	groups map[string]map[string]struct{}
	// fullSweptAt is when a write at MaxKeys last swept for expired
	// entries; see writeLocked.
	fullSweptAt time.Time
}

type entry[V any] struct {
	v       V
	expires time.Time
	// seq orders entries by their last write, for eviction.
	seq uint64
	// group is Group(v) when the per-group cap is on.
	group string
}

// fullSweepEvery bounds how often a write at MaxKeys sweeps the whole
// store for expired entries: a store held full by a flood would otherwise
// scan every entry on every refused write.
const fullSweepEvery = time.Second

// expired is an entry the store removed, for the callbacks: expired, or
// evicted by the per-group cap.
type expired[V any] struct {
	key     string
	v       V
	evicted bool
}

var _ Store[int] = (*Memory[int])(nil)

// NewMemory returns an empty Memory store reading time from now. Pass
// time.Now in production; tests pass a controllable clock.
func NewMemory[V any](now func() time.Time, opts Options[V]) *Memory[V] {
	m := &Memory[V]{now: now, opts: opts, items: map[string]entry[V]{}}
	if m.grouped() {
		m.groups = map[string]map[string]struct{}{}
	}
	return m
}

// Put implements Store.
func (m *Memory[V]) Put(_ context.Context, key string, v V, expires time.Time) error {
	var gone []expired[V]
	m.mu.Lock()
	err := m.writeLocked(key, v, expires, &gone)
	m.mu.Unlock()
	m.notify(gone)
	return err
}

// Get implements Store.
func (m *Memory[V]) Get(_ context.Context, key string) (V, bool, error) {
	var gone []expired[V]
	m.mu.Lock()
	v, ok := m.liveLocked(key, m.now(), &gone)
	m.mu.Unlock()
	m.notify(gone)
	return v, ok, nil
}

// Take implements Store.
func (m *Memory[V]) Take(_ context.Context, key string) (V, bool, error) {
	var gone []expired[V]
	m.mu.Lock()
	v, ok := m.liveLocked(key, m.now(), &gone)
	if ok {
		m.deleteLocked(key)
	}
	m.mu.Unlock()
	m.notify(gone)
	return v, ok, nil
}

// Update implements Store.
func (m *Memory[V]) Update(_ context.Context, key string, fn func(v V, ok bool) (V, time.Time, bool)) error {
	var gone []expired[V]
	m.mu.Lock()
	cur, ok := m.liveLocked(key, m.now(), &gone)
	next, expires, keep := fn(cur, ok)
	var err error
	switch {
	case keep:
		err = m.writeLocked(key, next, expires, &gone)
	case ok:
		m.deleteLocked(key)
	}
	m.mu.Unlock()
	m.notify(gone)
	return err
}

// Len implements Store.
func (m *Memory[V]) Len(context.Context) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items), nil
}

// Sweep implements Store.
func (m *Memory[V]) Sweep(context.Context) error {
	var gone []expired[V]
	m.mu.Lock()
	m.sweepLocked(m.now(), &gone)
	m.mu.Unlock()
	m.notify(gone)
	return nil
}

// liveLocked returns the live value under key, removing the entry onto gone
// when it has expired. Caller holds mu.
func (m *Memory[V]) liveLocked(key string, now time.Time, gone *[]expired[V]) (V, bool) {
	e, ok := m.items[key]
	if !ok {
		var zero V
		return zero, false
	}
	if !now.Before(e.expires) {
		m.deleteLocked(key)
		*gone = append(*gone, expired[V]{key: key, v: e.v})
		var zero V
		return zero, false
	}
	return e.v, true
}

// writeLocked stores v under key, enforcing the caps when key is new.
// Caller holds mu.
func (m *Memory[V]) writeLocked(key string, v V, expires time.Time, gone *[]expired[V]) error {
	var g string
	if m.grouped() {
		g = m.opts.Group(v)
	}
	if _, exists := m.items[key]; !exists {
		// The count includes the group's expired entries that no read or
		// sweep has removed yet, so a group can reach its cap early; the
		// eviction then removes its oldest entry, usually an expired one.
		if m.grouped() && len(m.groups[g]) >= m.opts.MaxPerGroup {
			m.evictOldestInGroupLocked(g, gone)
		}
		if m.opts.MaxKeys > 0 && len(m.items) >= m.opts.MaxKeys {
			// Reclaim expired entries before refusing or evicting, so a
			// full store recovers as entries expire rather than at the
			// sweep's cadence. Only at the cap, and at most once every
			// fullSweepEvery, so the scan is off the normal path and a
			// store held full does not scan on every write.
			if now := m.now(); m.fullSweptAt.IsZero() || now.Sub(m.fullSweptAt) >= fullSweepEvery {
				m.fullSweptAt = now
				m.sweepLocked(now, gone)
			}
			if len(m.items) >= m.opts.MaxKeys {
				if !m.opts.EvictOldest {
					return ErrFull
				}
				m.evictOldestLocked()
			}
		}
	}
	// An overwrite may move the key to another group. The cap is checked
	// only for new keys, so an overwrite into a full group leaves that
	// group at MaxPerGroup+1 until one of its entries goes.
	m.deleteLocked(key)
	m.seq++
	m.items[key] = entry[V]{v: v, expires: expires, seq: m.seq, group: g}
	if m.grouped() {
		if m.groups[g] == nil {
			m.groups[g] = map[string]struct{}{}
		}
		m.groups[g][key] = struct{}{}
	}
	return nil
}

// grouped reports whether the per-group cap is on.
func (m *Memory[V]) grouped() bool {
	return m.opts.Group != nil && m.opts.MaxPerGroup > 0
}

// deleteLocked removes key and its group index entry. Caller holds mu.
func (m *Memory[V]) deleteLocked(key string) {
	e, ok := m.items[key]
	if !ok {
		return
	}
	delete(m.items, key)
	if m.grouped() {
		if keys := m.groups[e.group]; keys != nil {
			delete(keys, key)
			if len(keys) == 0 {
				delete(m.groups, e.group)
			}
		}
	}
}

// evictOldestInGroupLocked removes group g's least recently written entry,
// reporting it onto gone for OnGroupEvict. Caller holds mu.
func (m *Memory[V]) evictOldestInGroupLocked(g string, gone *[]expired[V]) {
	oldestKey, found := "", false
	var oldestSeq uint64
	for k := range m.groups[g] {
		if e := m.items[k]; !found || e.seq < oldestSeq {
			oldestKey, oldestSeq, found = k, e.seq, true
		}
	}
	if found {
		*gone = append(*gone, expired[V]{key: oldestKey, v: m.items[oldestKey].v, evicted: true})
		m.deleteLocked(oldestKey)
	}
}

// evictOldestLocked removes the least recently written entry. Caller holds
// mu.
func (m *Memory[V]) evictOldestLocked() {
	oldestKey, found := "", false
	var oldestSeq uint64
	for k, e := range m.items {
		if !found || e.seq < oldestSeq {
			oldestKey, oldestSeq, found = k, e.seq, true
		}
	}
	if found {
		m.deleteLocked(oldestKey)
	}
}

// sweepLocked removes every expired entry onto gone. Caller holds mu.
func (m *Memory[V]) sweepLocked(now time.Time, gone *[]expired[V]) {
	for k, e := range m.items {
		if !now.Before(e.expires) {
			m.deleteLocked(k)
			*gone = append(*gone, expired[V]{key: k, v: e.v})
		}
	}
}

// notify reports removed entries to OnExpire and OnGroupEvict. Called
// without mu.
func (m *Memory[V]) notify(gone []expired[V]) {
	for _, g := range gone {
		switch {
		case g.evicted && m.opts.OnGroupEvict != nil:
			m.opts.OnGroupEvict(g.key, g.v)
		case !g.evicted && m.opts.OnExpire != nil:
			m.opts.OnExpire(g.key, g.v)
		}
	}
}
