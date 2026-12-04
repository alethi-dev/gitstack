// Package syncmeter counts SYNC OPERATIONS per namespace per calendar month
// and answers whether a namespace has spent its monthly ceiling
// (plans.Entitlements.MonthlySyncOps, published on /docs/limits).
//
// A sync operation is one unit of inbound history movement. The two the
// docs enumerate both land here, and each is recorded under its own Kind:
//
//   - one push         — one push the pre-receive hook accepted, whatever
//     number of reviews or patchsets it carried
//   - one mirror event — one inbound GitHub webhook resolving to a repo in
//     the namespace
//
// It lives in its own package, next to account/members, because two
// different nodes increment it — the pre-receive hook socket meters pushes,
// the JSON/UI server's webhook wiring meters mirror events — and neither
// should have to depend on the other.
package syncmeter

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Kind is the population a sync operation belongs to. It is a named type, not
// a bare string, so no call site can invent a third value by typo -- an
// unrecognised Kind is dropped by Add rather than silently creating a row
// nothing ever sums.
type Kind string

const (
	// KindPush is one push the pre-receive hook accepted. User-initiated and
	// throttleable: this is the traffic the published ceiling is about.
	KindPush Kind = "push"
	// KindMirror is one inbound GitHub webhook event resolving to a repo in
	// the namespace. COUNTED BUT NEVER THROTTLED -- a webhook is not the
	// namespace's request to refuse -- yet it draws on the same ceiling, and
	// on a busy mirrored repo it is the larger share.
	KindMirror Kind = "mirror"
)

// valid reports whether k is a Kind the meter knows how to record.
func (k Kind) valid() bool { return k == KindPush || k == KindMirror }

// MonthKey is the bucket key for t: UTC "YYYY-MM".
//
// UTC, not server-local: the bucket must not shift when a deploy moves
// timezone or a host's TZ changes, and a namespace's month must be the same
// month on every node that writes to it. The rollover is therefore a pure
// function of the key -- crossing into a new month means writing to a
// different row, so usage resets with no sweeper, no job, and nothing to
// fail silently.
func MonthKey(t time.Time) string { return t.UTC().Format("2006-01") }

// Meter reads and writes sync_usage. A nil *Meter is valid and inert: it
// records nothing and reports zero usage, which is what a partially-wired
// server and the tests that do not care about metering want. Safe for
// concurrent use.
type Meter struct {
	q   *db.Queries
	now func() time.Time

	// recorded and throttled are process-lifetime counters feeding the
	// server_health snapshot. They are in-memory on purpose: collectHealth
	// runs every 60s and deliberately issues no entity-count queries, so the
	// metric that shows operators the real usage distribution must not put a
	// table scan on the single write connection every tick.
	//
	// recorded is split by Kind as well as totalled, for the same reason the
	// table is: an undifferentiated number cannot answer how much of a
	// namespace's month went to its own pushes and how much to mirror
	// traffic it did not initiate. Each node populates only the half it
	// meters, so on any one process one of the two stays zero.
	recorded       atomic.Uint64
	recordedPush   atomic.Uint64
	recordedMirror atomic.Uint64
	throttled      atomic.Uint64
}

// New wraps the app database (Postgres) handle with the wall clock. Pass the same *sql.DB the
// rest of the server uses.
func New(sqlDB *sql.DB) *Meter { return NewWithClock(sqlDB, time.Now) }

// NewWithClock is New with an injected clock, so month-rollover behaviour is
// testable without waiting a month or sleeping on the wall clock.
func NewWithClock(sqlDB *sql.DB, now func() time.Time) *Meter {
	if now == nil {
		now = time.Now
	}
	return &Meter{q: db.New(sqlDB), now: now}
}

// Add records n sync operations of kind against ns's current month bucket.
// n <= 0 is a defensive no-op (every call site in the server passes 1), and
// so is a kind outside the two the meter knows, which keeps a typo from
// creating a row no read ever sums.
//
// The caller decides what to do with the error; every call site in the server
// LOGS AND CONTINUES. A metering write must never be the reason a push fails:
// the ceiling exists to bound abuse, and losing a count to a transient DB
// error is strictly less harmful than refusing legitimate work. The error is
// still returned rather than swallowed here so tests can assert on it.
func (m *Meter) Add(ctx context.Context, ns string, kind Kind, n int) error {
	if m == nil || ns == "" || n <= 0 || !kind.valid() {
		return nil
	}
	err := m.q.AddSyncUsage(ctx, db.AddSyncUsageParams{
		Namespace: ns,
		Month:     MonthKey(m.now()),
		Kind:      string(kind),
		Ops:       int64(n),
	})
	if err != nil {
		return err
	}
	m.recorded.Add(uint64(n))
	switch kind {
	case KindPush:
		m.recordedPush.Add(uint64(n))
	case KindMirror:
		m.recordedMirror.Add(uint64(n))
	}
	return nil
}

// Used returns ns's sync-operation count for the current month, summed across
// every kind -- which is what the ceiling charges against. A namespace with no
// row this month has used zero, which is not an error.
func (m *Meter) Used(ctx context.Context, ns string) (int, error) {
	if m == nil || ns == "" {
		return 0, nil
	}
	ops, err := m.q.GetSyncUsage(ctx, db.GetSyncUsageParams{
		Namespace: ns,
		Month:     MonthKey(m.now()),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return int(ops), nil
}

// UsedByKind returns one kind's share of ns's current month. Nothing in the
// request path calls it -- policy sums both kinds -- but the split is the
// whole reason the discriminator exists, so the read that exposes it ships
// with it rather than waiting for a later migration that could not
// reconstruct the history.
func (m *Meter) UsedByKind(ctx context.Context, ns string, kind Kind) (int, error) {
	if m == nil || ns == "" || !kind.valid() {
		return 0, nil
	}
	ops, err := m.q.GetSyncUsageByKind(ctx, db.GetSyncUsageByKindParams{
		Namespace: ns,
		Month:     MonthKey(m.now()),
		Kind:      string(kind),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return int(ops), nil
}

// Forget drops every bucket for ns, including past months. Called on account
// deletion: sync_usage is namespace-keyed with no FK to users, so without it
// the next claimant of a freed handle would inherit the deleted account's
// spent quota.
func (m *Meter) Forget(ctx context.Context, ns string) error {
	if m == nil || ns == "" {
		return nil
	}
	return m.q.DeleteSyncUsageForNamespace(ctx, ns)
}

// CountThrottled records that one sync operation was refused for being over
// quota. Kept separate from Add because a throttled operation consumes no
// quota -- it is refused, not metered -- but operators still need its rate.
func (m *Meter) CountThrottled() {
	if m == nil {
		return
	}
	m.throttled.Add(1)
}

// RecordedTotal is how many sync operations this process has metered since
// start, across every kind. Cumulative, like every other *Total in
// health.Snapshot.
func (m *Meter) RecordedTotal() uint64 {
	if m == nil {
		return 0
	}
	return m.recorded.Load()
}

// RecordedPushTotal is the push share of RecordedTotal. Zero on any process
// that does not run the pre-receive hook socket, which is where pushes are
// metered.
func (m *Meter) RecordedPushTotal() uint64 {
	if m == nil {
		return 0
	}
	return m.recordedPush.Load()
}

// RecordedMirrorTotal is the inbound-GitHub-event share of RecordedTotal.
// Zero on any process that does not run the webhook receiver.
func (m *Meter) RecordedMirrorTotal() uint64 {
	if m == nil {
		return 0
	}
	return m.recordedMirror.Load()
}

// ThrottledTotal is how many sync operations this process has refused for
// being over quota since start. A rising delta before the enforce flip is
// impossible (the gate is off); after it, it is the signal that a real
// namespace is hitting the published ceiling.
func (m *Meter) ThrottledTotal() uint64 {
	if m == nil {
		return 0
	}
	return m.throttled.Load()
}
