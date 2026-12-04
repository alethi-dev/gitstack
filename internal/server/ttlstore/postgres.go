package ttlstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/sealed"
)

// ErrUnavailable wraps every failure of a shared store's database: the
// entry may or may not be there, so the caller answers "try again", never
// "missing".
var ErrUnavailable = errors.New("ttlstore: shared store unavailable")

// updateAttempts bounds how often Shared.Update runs fn. The first attempt
// reads and writes without a transaction; one that lost to another write
// runs again holding the row (FOR UPDATE), which only a new key's
// concurrent create can still beat. Past the bound the caller gets
// ErrUnavailable.
const updateAttempts = 8

// sweepBatch is how many expired entries a store that reports them
// (OnExpire) reads at a time.
const sweepBatch = 500

// Postgres holds every shared store's entries in the app database's
// ttl_entries table (migration 00012_ttl_entries.sql), so each server
// reads what any other wrote. NewShared opens a named store on it, and
// StartSweep runs the one cluster job that deletes expired entries.
//
// Nothing a caller stores is kept in the clear: several values are secrets
// (a gs login's device token, held recovery codes) and several keys are
// too (a session id, a state token). A row's key and group are an HMAC of
// the caller's, and its value is sealed (AES-256-GCM, package sealed)
// with the caller's key inside, bound to the row's store and key, both
// under keys derived from GITSTACK_SECRET_KEY for this use alone. A value
// that does not open (another secret key, a row edited or moved) reads as
// missing.
type Postgres struct {
	writeDB *sql.DB
	write   *db.Queries
	read    *db.Queries
	now     func() time.Time
	// macKey hashes keys and groups; sealKey seals values.
	macKey, sealKey [32]byte

	mu sync.Mutex
	// reporting are the open stores whose expired entries are reported
	// (OnExpire), by name: the cluster sweep sweeps each itself and
	// leaves them out of its bulk delete.
	reporting map[string]func(context.Context) error
	names     map[string]bool
}

// NewPostgres is the shared backend over the app database's pools: write
// for every statement that writes, read for Get and Len. secretKey is
// GITSTACK_SECRET_KEY, which keys, groups and values are hashed and sealed
// under; it must be set. now is the cluster sweep's clock; nil is
// time.Now.
func NewPostgres(write, read *sql.DB, secretKey string, now func() time.Time) (*Postgres, error) {
	if secretKey == "" {
		return nil, errors.New("ttlstore: the shared store needs the server's secret key")
	}
	if read == nil {
		read = write
	}
	if now == nil {
		now = time.Now
	}
	return &Postgres{
		writeDB: write, write: db.New(write), read: db.New(read), now: now,
		macKey:    sealed.Key("gitstack ttlstore keys", secretKey),
		sealKey:   sealed.Key("gitstack ttlstore values", secretKey),
		reporting: map[string]func(context.Context) error{}, names: map[string]bool{},
	}, nil
}

// Shared is a Store whose entries live in Postgres, shared by every server
// on the database, sealed (see Postgres). Values are encoded as JSON
// before sealing, so V must encode with encoding/json (exported fields, or
// its own MarshalJSON); a value that does not is a Put error.
//
// It honors Options as Memory does, with these differences:
//
//   - The caps count what one statement sees, so concurrent writes can
//     overshoot them by the writes in flight. They bound a flood, not an
//     exact count.
//   - OnExpire is called only by Sweep (the cluster job's or a direct
//     call), at least once per expired entry: reads skip expired entries
//     and leave them for it, and a sweep that stops between reporting and
//     deleting reports them again next time. A Put or Update that
//     overwrites an expired entry does not report it.
//   - Update reads, runs fn and writes only if no other write came in
//     between (the entry's seq): two round trips. One that lost runs fn
//     again in a transaction holding the row, up to updateAttempts times
//     in all. An Update whose fn returns the live value and expiry
//     unchanged writes nothing.
type Shared[V any] struct {
	pg   *Postgres
	name string
	now  func() time.Time
	opts Options[V]
}

var _ Store[int] = (*Shared[int])(nil)

// NewShared opens the store named name on pg. Names are unique per
// backend; a second store of the same name panics, since the two would
// read each other's entries as their own type. now is the store's clock
// (time.Now in production; tests pass a controllable one), compared with
// each entry's expiry.
func NewShared[V any](pg *Postgres, name string, now func() time.Time, opts Options[V]) *Shared[V] {
	if now == nil {
		now = time.Now
	}
	s := &Shared[V]{pg: pg, name: name, now: now, opts: opts}
	pg.mu.Lock()
	defer pg.mu.Unlock()
	if pg.names[name] {
		panic("ttlstore: store " + name + " opened twice")
	}
	pg.names[name] = true
	if opts.OnExpire != nil {
		pg.reporting[name] = s.Sweep
	}
	return s
}

// unavailable wraps a database error as ErrUnavailable. It names the
// store and the step, never the key or the value: several are secrets.
func (s *Shared[V]) unavailable(step string, err error) error {
	return fmt.Errorf("%w: %s %s: %w", ErrUnavailable, s.name, step, err)
}

// envelope is what a row's value seals: the caller's key, which the row
// itself keeps only as a hash, and the value.
type envelope struct {
	Key   string          `json:"k"`
	Value json.RawMessage `json:"v"`
}

// rowKey is the row's key for the caller's key: a keyed hash, so the key
// never reaches the database and still finds its row.
func (s *Shared[V]) rowKey(key string) string {
	return base64.RawURLEncoding.EncodeToString(sealed.MAC(s.pg.macKey, []byte("key\x00"+s.name+"\x00"+key)))
}

// pack encodes key and v as the plaintext a row seals.
func (s *Shared[V]) pack(key string, v V) ([]byte, error) {
	b, err := json.Marshal(v)
	if err == nil {
		b, err = json.Marshal(envelope{Key: key, Value: b})
	}
	if err != nil {
		return nil, fmt.Errorf("ttlstore: %s: encode value: %w", s.name, err)
	}
	return b, nil
}

// seal seals plain for the row under rowKey: it opens only there.
func (s *Shared[V]) seal(rowKey string, plain []byte) ([]byte, error) {
	b, err := sealed.Seal(s.pg.sealKey, plain, s.ad(rowKey))
	if err != nil {
		return nil, fmt.Errorf("ttlstore: %s: seal value: %w", s.name, err)
	}
	return b, nil
}

func (s *Shared[V]) ad(rowKey string) []byte { return []byte(s.name + "\x00" + rowKey) }

// open is the plaintext of the row under rowKey, ok false when it does
// not open: sealed under another secret key, or edited or moved. Such a
// row reads as missing.
func (s *Shared[V]) open(ctx context.Context, rowKey string, b []byte) ([]byte, bool) {
	plain, err := sealed.Open(s.pg.sealKey, b, s.ad(rowKey))
	if err != nil {
		log.WarnContext(ctx, "ttlstore: a row does not open; reading it as missing", "store", s.name)
		return nil, false
	}
	return plain, true
}

// unpack decodes what pack wrote.
func (s *Shared[V]) unpack(plain []byte) (string, V, error) {
	var e envelope
	var v V
	err := json.Unmarshal(plain, &e)
	if err == nil {
		err = json.Unmarshal(e.Value, &v)
	}
	if err != nil {
		return "", v, fmt.Errorf("%w: %s: decode value: %w", ErrUnavailable, s.name, err)
	}
	return e.Key, v, nil
}

// group is the row's group for v: like the key, a keyed hash ("" for
// none).
func (s *Shared[V]) group(v V) string {
	if s.opts.Group == nil || s.opts.MaxPerGroup <= 0 {
		return ""
	}
	g := s.opts.Group(v)
	if g == "" {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(sealed.MAC(s.pg.macKey, []byte("group\x00"+s.name+"\x00"+g)))
}

// Put implements Store, in one statement with the caps.
func (s *Shared[V]) Put(ctx context.Context, key string, v V, expires time.Time) error {
	rk := s.rowKey(key)
	plain, err := s.pack(key, v)
	if err != nil {
		return err
	}
	b, err := s.seal(rk, plain)
	if err != nil {
		return err
	}
	res, err := s.put(ctx, s.pg.write, rk, v, b, expires, false)
	if err != nil {
		return err
	}
	if res.Written == 0 {
		return ErrFull
	}
	return nil
}

// put runs PutTTLEntry for the row under rowKey and reports the
// per-group evictions.
func (s *Shared[V]) put(ctx context.Context, q *db.Queries, rowKey string, v V, b []byte, expires time.Time, createOnly bool) (db.PutTTLEntryRow, error) {
	res, err := q.PutTTLEntry(ctx, db.PutTTLEntryParams{
		Store: s.name, Key: rowKey, Now: s.now(),
		MaxKeys: int64(s.opts.MaxKeys), EvictOldest: s.opts.EvictOldest,
		MaxPerGroup: int64(s.opts.MaxPerGroup), Grp: s.group(v),
		Value: b, ExpiresAt: expires, CreateOnly: createOnly,
	})
	if err != nil {
		return res, s.unavailable("put", err)
	}
	if s.opts.OnGroupEvict != nil {
		// The evicted values are not read back: the callers only count.
		var zero V
		for range res.Evicted {
			s.opts.OnGroupEvict("", zero)
		}
	}
	return res, nil
}

// Get implements Store.
func (s *Shared[V]) Get(ctx context.Context, key string) (V, bool, error) {
	rk := s.rowKey(key)
	b, err := s.pg.read.GetTTLEntry(ctx, db.GetTTLEntryParams{Store: s.name, Key: rk, Now: s.now()})
	return s.row(ctx, rk, b, err, "get")
}

// Take implements Store: one DELETE ... RETURNING, so of two Takes at
// once exactly one gets the value.
func (s *Shared[V]) Take(ctx context.Context, key string) (V, bool, error) {
	rk := s.rowKey(key)
	b, err := s.pg.write.TakeTTLEntry(ctx, db.TakeTTLEntryParams{Store: s.name, Key: rk, Now: s.now()})
	return s.row(ctx, rk, b, err, "take")
}

func (s *Shared[V]) row(ctx context.Context, rowKey string, b []byte, err error, step string) (V, bool, error) {
	var zero V
	if errors.Is(err, sql.ErrNoRows) {
		return zero, false, nil
	}
	if err != nil {
		return zero, false, s.unavailable(step, err)
	}
	plain, ok := s.open(ctx, rowKey, b)
	if !ok {
		return zero, false, nil
	}
	_, v, err := s.unpack(plain)
	if err != nil {
		return zero, false, err
	}
	return v, true, nil
}

// Update implements Store as a checked read-modify-write: each attempt
// reads the entry and its seq, runs fn, and writes only where the seq is
// unchanged (or, for a new key, only where none was made meanwhile).
func (s *Shared[V]) Update(ctx context.Context, key string, fn func(v V, ok bool) (V, time.Time, bool)) error {
	done, err := s.updateOnce(ctx, s.pg.write, false, key, fn)
	for attempt := 1; err == nil && !done && attempt < updateAttempts; attempt++ {
		done, err = s.updateLocked(ctx, key, fn)
	}
	if err != nil || done {
		return err
	}
	return fmt.Errorf("%w: %s update: lost %d races for one key", ErrUnavailable, s.name, updateAttempts)
}

// updateLocked is an attempt of Update in a transaction that holds the
// entry's row from the read to the write.
func (s *Shared[V]) updateLocked(ctx context.Context, key string, fn func(v V, ok bool) (V, time.Time, bool)) (bool, error) {
	tx, err := s.pg.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return false, s.unavailable("update begin", err)
	}
	defer func() { _ = tx.Rollback() }()
	done, err := s.updateOnce(ctx, db.New(tx), true, key, fn)
	if err != nil || !done {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, s.unavailable("update commit", err)
	}
	return true, nil
}

// updateOnce is one attempt of Update on q, locking the row when lock is
// set (q is then a transaction's). done false means another write won and
// the attempt changed nothing.
func (s *Shared[V]) updateOnce(ctx context.Context, q *db.Queries, lock bool, key string, fn func(v V, ok bool) (V, time.Time, bool)) (bool, error) {
	rk := s.rowKey(key)
	var row db.ReadTTLEntryRow
	var err error
	if lock {
		var locked db.LockTTLEntryRow
		locked, err = q.LockTTLEntry(ctx, db.LockTTLEntryParams{Store: s.name, Key: rk})
		row = db.ReadTTLEntryRow(locked)
	} else {
		row, err = q.ReadTTLEntry(ctx, db.ReadTTLEntryParams{Store: s.name, Key: rk})
	}
	// The clock is read after the row, which a lock may have waited for.
	now := s.now()
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, s.unavailable("update read", err)
	}
	live := found && row.ExpiresAt.After(now)
	var cur V
	var curPlain []byte
	if live {
		// A row that does not open is missing, and a write replaces it.
		if curPlain, live = s.open(ctx, rk, row.Value); live {
			if _, cur, err = s.unpack(curPlain); err != nil {
				return false, err
			}
		}
	}
	next, expires, keep := fn(cur, live)
	if !keep {
		if !live {
			// Nothing live to remove; an expired entry is left for the
			// sweep, which reports it.
			return true, nil
		}
		n, err := q.DeleteTTLEntryAt(ctx, db.DeleteTTLEntryAtParams{Store: s.name, Key: rk, Seq: row.Seq})
		if err != nil {
			return false, s.unavailable("update delete", err)
		}
		return n == 1, nil
	}
	plain, err := s.pack(key, next)
	if err != nil {
		return false, err
	}
	if live && bytes.Equal(plain, curPlain) && expires.Truncate(time.Microsecond).Equal(row.ExpiresAt) {
		// Unchanged: a read that needs no write.
		return true, nil
	}
	b, err := s.seal(rk, plain)
	if err != nil {
		return false, err
	}
	if !found {
		res, err := s.put(ctx, q, rk, next, b, expires, true)
		if err != nil {
			return false, err
		}
		if res.Written == 1 {
			return true, nil
		}
		if !res.Room && !s.opts.EvictOldest {
			return false, ErrFull
		}
		// Another write created the key first: run fn again on it.
		return false, nil
	}
	n, err := q.ReplaceTTLEntry(ctx, db.ReplaceTTLEntryParams{
		Grp: s.group(next), Value: b, ExpiresAt: expires, Store: s.name, Key: rk, Seq: row.Seq,
	})
	if err != nil {
		return false, s.unavailable("update write", err)
	}
	return n == 1, nil
}

// Len implements Store: the store's rows, expired ones included.
func (s *Shared[V]) Len(ctx context.Context) (int, error) {
	n, err := s.pg.read.CountTTLEntries(ctx, s.name)
	if err != nil {
		return 0, s.unavailable("count", err)
	}
	return int(n), nil
}

// Sweep implements Store. With OnExpire it reads the expired entries a
// batch at a time, reports each, then deletes the batch's entries that
// are still expired; without, one statement deletes them.
func (s *Shared[V]) Sweep(ctx context.Context) error {
	now := s.now()
	if s.opts.OnExpire == nil {
		if _, err := s.pg.write.SweepTTLEntries(ctx, db.SweepTTLEntriesParams{Store: s.name, Now: now}); err != nil {
			return s.unavailable("sweep", err)
		}
		return nil
	}
	for {
		rows, err := s.pg.write.ListExpiredTTLEntries(ctx, db.ListExpiredTTLEntriesParams{Store: s.name, Now: now, MaxRows: sweepBatch})
		if err != nil {
			return s.unavailable("sweep list", err)
		}
		if len(rows) == 0 {
			return nil
		}
		keys := make([]string, 0, len(rows))
		for _, r := range rows {
			keys = append(keys, r.Key)
			// An entry this build cannot open or read is dropped
			// unreported rather than kept forever.
			plain, ok := s.open(ctx, r.Key, r.Value)
			if !ok {
				continue
			}
			key, v, err := s.unpack(plain)
			if err != nil {
				log.WarnContext(ctx, "ttlstore sweep: undecodable entry", "store", s.name, "err", err)
				continue
			}
			s.opts.OnExpire(key, v)
		}
		if _, err := s.pg.write.DeleteExpiredTTLEntries(ctx, db.DeleteExpiredTTLEntriesParams{Store: s.name, Now: now, Keys: keys}); err != nil {
			return s.unavailable("sweep delete", err)
		}
		if len(rows) < sweepBatch {
			return nil
		}
	}
}

// Sweep deletes every expired entry: each store that reports its expired
// entries sweeps itself, then one statement deletes the rest, including
// those of stores this build does not open.
func (pg *Postgres) Sweep(ctx context.Context) error {
	pg.mu.Lock()
	names := make([]string, 0, len(pg.reporting))
	for n := range pg.reporting {
		names = append(names, n)
	}
	sweeps := make([]func(context.Context) error, 0, len(names))
	sort.Strings(names)
	for _, n := range names {
		sweeps = append(sweeps, pg.reporting[n])
	}
	pg.mu.Unlock()
	var errs []error
	for _, sweep := range sweeps {
		errs = append(errs, sweep(ctx))
	}
	if _, err := pg.write.SweepAllTTLEntries(ctx, db.SweepAllTTLEntriesParams{Now: pg.now(), Keep: names}); err != nil {
		errs = append(errs, fmt.Errorf("%w: sweep: %w", ErrUnavailable, err))
	}
	return errors.Join(errs...)
}

// StartSweep starts the cluster job that runs Sweep every interval: one
// server of the deployment sweeps the shared table (jobs.Cluster).
func (pg *Postgres) StartSweep(ctx context.Context, r jobs.Runner, interval time.Duration) {
	r.Start(ctx, jobs.Job{
		Name:     "ttlstore-sweep",
		Scope:    jobs.Cluster,
		Interval: interval,
		Run: func(ctx context.Context) {
			if err := pg.Sweep(ctx); err != nil {
				log.WarnContext(ctx, "ttlstore sweep", "err", err)
			}
		},
	})
}

// SweptByCluster reports whether st is a shared store, which the backend's
// cluster job sweeps: a per-server sweep job of its own would only repeat
// the work on every server.
func SweptByCluster[V any](st Store[V]) bool {
	_, ok := st.(*Shared[V])
	return ok
}
