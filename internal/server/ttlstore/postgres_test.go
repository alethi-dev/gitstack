package ttlstore

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// TestMain gives the shared store's tests an app database of their own
// (dbtest); the Memory tests ignore it.
func TestMain(m *testing.M) { dbtest.Main(m) }

// syncClock is a controllable clock safe for concurrent use.
type syncClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *syncClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *syncClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// testSecret stands in for GITSTACK_SECRET_KEY.
const testSecret = "test-secret-key"

func newPG(t *testing.T, sqlDB *sql.DB, secret string, now func() time.Time) *Postgres {
	t.Helper()
	pg, err := NewPostgres(sqlDB, sqlDB, secret, now)
	if err != nil {
		t.Fatal(err)
	}
	return pg
}

type token struct {
	User string
	N    int
}

func newShared[V any](t *testing.T, opts Options[V]) (*Shared[V], *syncClock, *sql.DB) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	c := &syncClock{now: t0}
	pg := newPG(t, sqlDB, testSecret, c.Now)
	return NewShared(pg, "test", c.Now, opts), c, sqlDB
}

func TestSharedPutGetTake(t *testing.T) {
	s, _, _ := newShared(t, Options[token]{})
	if err := s.Put(ctx, "k", token{User: "u1", N: 1}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if v, ok := get[token](s, "k"); !ok || v.User != "u1" || v.N != 1 {
		t.Fatalf("Get = %+v, %v; want u1/1", v, ok)
	}
	// Put replaces value and expiry.
	if err := s.Put(ctx, "k", token{User: "u1", N: 2}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if v, ok := take[token](s, "k"); !ok || v.N != 2 {
		t.Fatalf("Take = %+v, %v; want N 2", v, ok)
	}
	if _, ok := take[token](s, "k"); ok {
		t.Fatal("second Take found the entry")
	}
	if _, ok := get[token](s, "missing"); ok {
		t.Fatal("Get of a missing key found one")
	}
}

func TestSharedStoresDoNotSeeEachOther(t *testing.T) {
	sqlDB := dbtest.Open(t)
	pg := newPG(t, sqlDB, testSecret, nil)
	a := NewShared(pg, "a", nil, Options[string]{})
	b := NewShared(pg, "b", nil, Options[string]{})
	if err := a.Put(ctx, "k", "from a", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok := get[string](b, "k"); ok {
		t.Fatal("store b read store a's entry")
	}
	defer func() {
		if recover() == nil {
			t.Error("opening a second store named a did not panic")
		}
	}()
	NewShared(pg, "a", nil, Options[int]{})
}

func TestSharedExpiryAndSweep(t *testing.T) {
	var gone []string
	var mu sync.Mutex
	s, c, sqlDB := newShared(t, Options[token]{OnExpire: func(k string, v token) {
		mu.Lock()
		defer mu.Unlock()
		gone = append(gone, k+"="+v.User)
	}})
	s.Put(ctx, "short", token{User: "a"}, t0.Add(time.Minute))
	s.Put(ctx, "long", token{User: "b"}, t0.Add(time.Hour))

	c.set(t0.Add(time.Minute))
	if _, ok := get[token](s, "short"); ok {
		t.Fatal("Get at expiry found the entry")
	}
	if _, ok := take[token](s, "short"); ok {
		t.Fatal("Take at expiry found the entry")
	}
	// Reads leave an expired row for the sweep, which reports it.
	if n := count[token](s); n != 2 {
		t.Fatalf("Len = %d; want 2 (the expired row kept for the sweep)", n)
	}
	if err := s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count[token](s); n != 1 {
		t.Fatalf("Len after Sweep = %d; want 1", n)
	}
	if len(gone) != 1 || gone[0] != "short=a" {
		t.Fatalf("OnExpire saw %v; want [short=a]", gone)
	}

	// The backend's sweep takes other stores' expired rows too, including
	// a store this process never opened.
	other := NewShared(s.pg, "other", c.Now, Options[string]{})
	other.Put(ctx, "x", "y", t0.Add(2*time.Minute))
	if _, err := sqlDB.Exec(`INSERT INTO ttl_entries (store, key, value, expires_at) VALUES ('unknown', 'k', '{}', $1)`, t0); err != nil {
		t.Fatal(err)
	}
	c.set(t0.Add(2 * time.Hour))
	if err := s.pg.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := sqlDB.QueryRow(`SELECT count(*) FROM ttl_entries`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d rows left after the backend's sweep; want 0", left)
	}
	if len(gone) != 2 || gone[1] != "long=b" {
		t.Errorf("OnExpire saw %v; want long reported by the backend's sweep", gone)
	}
}

func TestSharedUpdate(t *testing.T) {
	s, c, _ := newShared(t, Options[int]{})
	incr := func(v int, ok bool) (int, time.Time, bool) { return v + 1, t0.Add(time.Minute), true }
	for range 3 {
		if err := s.Update(ctx, "n", incr); err != nil {
			t.Fatal(err)
		}
	}
	if v, _ := get[int](s, "n"); v != 3 {
		t.Fatalf("after three increments = %d; want 3", v)
	}
	// keep false removes a live entry, and is a no-op on a missing one.
	s.Update(ctx, "n", func(int, bool) (int, time.Time, bool) { return 0, time.Time{}, false })
	if _, ok := get[int](s, "n"); ok {
		t.Fatal("entry survived keep=false")
	}
	s.Update(ctx, "missing", func(int, bool) (int, time.Time, bool) { return 1, t0.Add(time.Minute), false })
	if n := count[int](s); n != 0 {
		t.Fatalf("Len = %d; want 0", n)
	}
	// An expired entry reads as missing, and a write replaces it.
	s.Put(ctx, "e", 41, t0.Add(time.Minute))
	c.set(t0.Add(time.Minute))
	err := s.Update(ctx, "e", func(v int, ok bool) (int, time.Time, bool) {
		if ok || v != 0 {
			t.Errorf("fn got %d, %v for an expired entry; want 0, false", v, ok)
		}
		return 1, t0.Add(time.Hour), true
	})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := get[int](s, "e"); v != 1 {
		t.Fatalf("value = %d; want the fresh 1", v)
	}
}

// TestSharedConcurrentTake: of many Takes of one key at once, exactly one
// gets the value.
func TestSharedConcurrentTake(t *testing.T) {
	s, _, _ := newShared(t, Options[string]{})
	for round := range 5 {
		key := fmt.Sprintf("k%d", round)
		if err := s.Put(ctx, key, "secret", t0.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		var wins atomic.Int32
		var wg sync.WaitGroup
		for range 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, ok, err := s.Take(ctx, key)
				if err != nil {
					t.Error(err)
				}
				if ok {
					wins.Add(1)
				}
			}()
		}
		wg.Wait()
		if n := wins.Load(); n != 1 {
			t.Fatalf("round %d: %d Takes won; want exactly 1", round, n)
		}
	}
}

// TestSharedConcurrentUpdate: concurrent increments of one key, starting
// from no entry, lose none.
func TestSharedConcurrentUpdate(t *testing.T) {
	s, _, _ := newShared(t, Options[int]{})
	const workers, each = 6, 5
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range each {
				if err := s.Update(ctx, "n", func(v int, ok bool) (int, time.Time, bool) {
					return v + 1, t0.Add(time.Hour), true
				}); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if v, _ := get[int](s, "n"); v != workers*each {
		t.Fatalf("after %d increments = %d", workers*each, v)
	}
}

func TestSharedUnchangedUpdateWritesNothing(t *testing.T) {
	s, _, sqlDB := newShared(t, Options[int]{})
	exp := t0.Add(time.Minute)
	s.Put(ctx, "k", 7, exp)
	seq := func() (n int64) {
		if err := sqlDB.QueryRow(`SELECT seq FROM ttl_entries WHERE key = $1`, s.rowKey("k")).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := seq()
	if err := s.Update(ctx, "k", func(v int, ok bool) (int, time.Time, bool) { return v, exp, true }); err != nil {
		t.Fatal(err)
	}
	if after := seq(); after != before {
		t.Errorf("seq moved %d -> %d; an unchanged Update wrote", before, after)
	}
}

func TestSharedMaxKeysRefuses(t *testing.T) {
	s, c, _ := newShared(t, Options[int]{MaxKeys: 2})
	s.Put(ctx, "a", 1, t0.Add(time.Minute))
	s.Put(ctx, "b", 2, t0.Add(time.Hour))
	if err := s.Put(ctx, "c", 3, t0.Add(time.Hour)); !errors.Is(err, ErrFull) {
		t.Fatalf("Put past the cap = %v; want ErrFull", err)
	}
	if err := s.Update(ctx, "c", func(int, bool) (int, time.Time, bool) { return 3, t0.Add(time.Hour), true }); !errors.Is(err, ErrFull) {
		t.Fatalf("Update past the cap = %v; want ErrFull", err)
	}
	if err := s.Put(ctx, "a", 10, t0.Add(time.Minute)); err != nil {
		t.Fatalf("overwrite at the cap = %v; want nil", err)
	}
	// Expired entries do not count.
	c.set(t0.Add(2 * time.Minute))
	if err := s.Put(ctx, "c", 3, t0.Add(time.Hour)); err != nil {
		t.Fatalf("Put with an expired entry to spare = %v; want nil", err)
	}
}

func TestSharedEvictOldest(t *testing.T) {
	s, _, _ := newShared(t, Options[int]{MaxKeys: 3, EvictOldest: true})
	for _, k := range []string{"a", "b", "c", "a", "d"} {
		if err := s.Put(ctx, k, 1, t0.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	for k, want := range map[string]bool{"a": true, "b": false, "c": true, "d": true} {
		if _, ok := get[int](s, k); ok != want {
			t.Errorf("Get(%s) ok = %v; want %v", k, ok, want)
		}
	}
}

func TestSharedMaxPerGroup(t *testing.T) {
	var evicted atomic.Int32
	s, _, _ := newShared(t, Options[token]{
		Group:        func(v token) string { return v.User },
		MaxPerGroup:  2,
		OnGroupEvict: func(string, token) { evicted.Add(1) },
	})
	s.Put(ctx, "other", token{User: "u2"}, t0.Add(time.Minute))
	for i := range 4 {
		s.Put(ctx, fmt.Sprintf("u1-%d", i), token{User: "u1"}, t0.Add(time.Minute))
	}
	for k, want := range map[string]bool{"u1-0": false, "u1-1": false, "u1-2": true, "u1-3": true, "other": true} {
		if _, ok := get[token](s, k); ok != want {
			t.Errorf("Get(%s) ok = %v; want %v", k, ok, want)
		}
	}
	if n := evicted.Load(); n != 2 {
		t.Errorf("OnGroupEvict ran %d times; want 2", n)
	}
	// An overwrite never evicts, and moving a key to another group takes
	// it out of the first.
	s.Put(ctx, "u1-3", token{User: "u3"}, t0.Add(time.Minute))
	s.Put(ctx, "u1-4", token{User: "u1"}, t0.Add(time.Minute))
	if _, ok := get[token](s, "u1-2"); !ok {
		t.Error("u1-2 evicted though u1 held one entry")
	}
}

// TestSharedUnreachableIsAnError: a store whose database is gone fails
// every call with ErrUnavailable, never a silent miss.
func TestSharedUnreachableIsAnError(t *testing.T) {
	s, _, sqlDB := newShared(t, Options[int]{})
	sqlDB.Close()
	if _, _, err := s.Get(ctx, "k"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Get = %v; want ErrUnavailable", err)
	}
	if _, _, err := s.Take(ctx, "k"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Take = %v; want ErrUnavailable", err)
	}
	if err := s.Put(ctx, "k", 1, t0.Add(time.Minute)); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Put = %v; want ErrUnavailable", err)
	}
	if err := s.Update(ctx, "k", func(int, bool) (int, time.Time, bool) { return 1, t0.Add(time.Minute), true }); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Update = %v; want ErrUnavailable", err)
	}
}

// TestSharedSealsWhatItStores: the row holds no part of the caller's key,
// group or value in the clear, and the value round-trips.
func TestSharedSealsWhatItStores(t *testing.T) {
	s, _, sqlDB := newShared(t, Options[token]{Group: func(v token) string { return v.User }, MaxPerGroup: 4})
	const key, user, secret = "session-id-0123456789", "client-203.0.113.9", "plaintext-device-token"
	if err := s.Put(ctx, key, token{User: user + "|" + secret, N: 7}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if v, ok := get[token](s, key); !ok || v.User != user+"|"+secret || v.N != 7 {
		t.Fatalf("Get = %+v, %v; want the value back", v, ok)
	}
	var rowKey, grp string
	var value []byte
	if err := sqlDB.QueryRow(`SELECT key, grp, value FROM ttl_entries`).Scan(&rowKey, &grp, &value); err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{key, user, secret} {
		if bytes.Contains(value, []byte(plain)) || strings.Contains(rowKey, plain) || strings.Contains(grp, plain) {
			t.Errorf("the row holds %q in the clear", plain)
		}
	}
	if rowKey == key || grp == "" {
		t.Errorf("row key %q, group %q; want a hash of each", rowKey, grp)
	}
}

// TestSharedWrongKeyOrTamperedRowIsMissing: a row sealed under another
// secret key, edited, or moved to another key reads as missing.
func TestSharedWrongKeyOrTamperedRowIsMissing(t *testing.T) {
	s, c, sqlDB := newShared(t, Options[string]{})
	if err := s.Put(ctx, "a", "va", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "b", "vb", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	other := NewShared(newPG(t, sqlDB, "another-secret-key", c.Now), "test", c.Now, Options[string]{})
	if _, ok := get[string](other, "a"); ok {
		t.Error("a store on another secret key read the entry")
	}
	// Under another secret key the row is found by its stored key, and
	// still does not open.
	rowA := s.rowKey("a")
	if _, err := sqlDB.Exec(`UPDATE ttl_entries SET key = $1 WHERE key = $2`, other.rowKey("a"), rowA); err != nil {
		t.Fatal(err)
	}
	if _, ok := get[string](other, "a"); ok {
		t.Error("a row sealed under another secret key opened")
	}
	if _, err := sqlDB.Exec(`UPDATE ttl_entries SET key = $1 WHERE key = $2`, rowA, other.rowKey("a")); err != nil {
		t.Fatal(err)
	}

	// Moving b's value to a's row: sealed for b, it does not open as a.
	if _, err := sqlDB.Exec(`UPDATE ttl_entries SET value = (SELECT value FROM ttl_entries WHERE key = $2) WHERE key = $1`, s.rowKey("a"), s.rowKey("b")); err != nil {
		t.Fatal(err)
	}
	if _, ok := get[string](s, "a"); ok {
		t.Error("a value moved from another key opened")
	}
	// Flipping a byte of b's value.
	if _, err := sqlDB.Exec(`UPDATE ttl_entries SET value = set_byte(value, 20, get_byte(value, 20) # 1) WHERE key = $1`, s.rowKey("b")); err != nil {
		t.Fatal(err)
	}
	if _, ok := take[string](s, "b"); ok {
		t.Error("a tampered value opened")
	}
	// An Update sees the tampered row as missing and writes over it.
	if err := s.Update(ctx, "a", func(v string, ok bool) (string, time.Time, bool) {
		if ok {
			t.Errorf("Update saw %q for a tampered row; want missing", v)
		}
		return "fresh", t0.Add(time.Minute), true
	}); err != nil {
		t.Fatal(err)
	}
	if v, ok := get[string](s, "a"); !ok || v != "fresh" {
		t.Errorf("after Update = %q, %v; want fresh", v, ok)
	}
}

func TestNewPostgresNeedsTheSecretKey(t *testing.T) {
	if _, err := NewPostgres(nil, nil, "", nil); err == nil {
		t.Fatal("NewPostgres with no secret key = nil error")
	}
}
