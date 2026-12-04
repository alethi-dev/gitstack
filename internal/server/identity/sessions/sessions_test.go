package sessions

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/appdb"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

func newTestStore(*testing.T) *Store { return NewStore(nil) }

func TestPutGetRoundTrip(t *testing.T) {
	s := newTestStore(t)
	want := Session{
		UserULID:  "U1",
		CSRFToken: "csrf-token-1",
		ExpiresAt: time.Now().Add(time.Hour),
	}
	s.Put(context.Background(), "sid-1", want)
	got, ok := s.Get(context.Background(), "sid-1")
	if !ok {
		t.Fatal("Get returned !ok for freshly put session")
	}
	if got.UserULID != want.UserULID || got.CSRFToken != want.CSRFToken {
		t.Errorf("Get returned %+v, want %+v", got, want)
	}
}

func TestGetMissingReturnsFalse(t *testing.T) {
	s := newTestStore(t)
	if _, ok := s.Get(context.Background(), "does-not-exist"); ok {
		t.Error("Get returned ok for missing id")
	}
}

func TestDeleteRemovesSession(t *testing.T) {
	s := newTestStore(t)
	s.Put(context.Background(), "sid-1", Session{UserULID: "U1", ExpiresAt: time.Now().Add(time.Hour)})
	if err := s.Delete(context.Background(), "sid-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := s.Get(context.Background(), "sid-1"); ok {
		t.Error("Get returned ok after Delete")
	}
}

func TestByUserListsTheUsersLiveSessions(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	s.Put(ctx, "a1", Session{UserULID: "U1", ExpiresAt: time.Now().Add(time.Hour)})
	s.Put(ctx, "a2", Session{UserULID: "U1", ExpiresAt: time.Now().Add(time.Hour), Restricted: RestrictedRecovery})
	s.Put(ctx, "gone", Session{UserULID: "U1", ExpiresAt: time.Now().Add(-time.Second)})
	s.Put(ctx, "b1", Session{UserULID: "U2", ExpiresAt: time.Now().Add(time.Hour)})
	got := s.ByUser(context.Background(), "U1")
	if len(got) != 2 || got[Key("a1")].UserULID != "U1" || !got[Key("a2")].Recovery() {
		t.Fatalf("ByUser(U1) = %+v; want a1 and a2, the expired one left out", got)
	}
	if got := s.ByUser(context.Background(), "U3"); len(got) != 0 {
		t.Fatalf("ByUser(U3) = %+v; want none", got)
	}
}

func TestLazyExpiryEvictsOnGet(t *testing.T) {
	s := newTestStore(t)
	s.Put(context.Background(), "sid-1", Session{UserULID: "U1", ExpiresAt: time.Now().Add(-time.Second)})
	if _, ok := s.Get(context.Background(), "sid-1"); ok {
		t.Error("Get returned ok for expired session")
	}
	s.mu.RLock()
	_, present := s.sessions[Key("sid-1")]
	s.mu.RUnlock()
	if present {
		t.Error("expired session still present in map after Get")
	}
}

func TestSweepRemovesExpired(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	s.Put(context.Background(), "alive", Session{UserULID: "U1", ExpiresAt: now.Add(time.Hour)})
	s.Put(context.Background(), "dead", Session{UserULID: "U2", ExpiresAt: now.Add(-time.Hour)})
	s.Sweep(context.Background())
	if _, ok := s.sessions[Key("dead")]; ok {
		t.Error("Sweep did not remove expired session")
	}
	if _, ok := s.sessions[Key("alive")]; !ok {
		t.Error("Sweep removed live session")
	}
}

func TestStartSweepPurgesExpiredOnInterval(t *testing.T) {
	s := newTestStore(t)
	prev := sweepInterval
	sweepInterval = 5 * time.Millisecond
	t.Cleanup(func() { sweepInterval = prev })
	s.Put(context.Background(), "dead", Session{UserULID: "U1", ExpiresAt: time.Now().Add(-time.Hour)})
	s.StartSweep(t.Context(), jobs.NewLocal())

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.RLock()
		_, present := s.sessions[Key("dead")]
		s.mu.RUnlock()
		if !present {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Error("StartSweep did not purge the expired session within 2s")
}

func TestWriteThroughPutIsImmediatelyDurable(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s1 := NewStore(sqlDB)
	exp := time.Now().Add(TTL)
	s1.Put(context.Background(), "sid-1", Session{UserULID: "u1", CSRFToken: "c1", ExpiresAt: exp})

	// No Close, no flush: a second store over the same DB must see it.
	s2 := NewStore(sqlDB)
	got, ok := s2.Get(context.Background(), "sid-1")
	if !ok || got.UserULID != "u1" || got.CSRFToken != "c1" {
		t.Errorf("reloaded session = (%+v, %v)", got, ok)
	}
	if !got.ExpiresAt.Equal(exp) {
		t.Errorf("ExpiresAt = %v; want %v", got.ExpiresAt, exp)
	}
}

// TestTableHoldsOnlyKeys: the row the store writes is under Key(id), the
// form device tokens are stored in, never the cookie value itself.
func TestTableHoldsOnlyKeys(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s := NewStore(sqlDB)
	const cookie = "cookie-value-1"
	s.Put(context.Background(), cookie, Session{UserULID: "u1", ExpiresAt: time.Now().Add(TTL)})
	rows, err := db.New(sqlDB).ListSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != auth.HashToken(cookie) {
		t.Fatalf("rows = %+v; want one with id %s", rows, auth.HashToken(cookie))
	}
	if !strings.HasPrefix(rows[0].ID, "sha256:") || strings.Contains(rows[0].ID, cookie) {
		t.Errorf("stored id %q holds the cookie value", rows[0].ID)
	}
	if got := s.ByUser(context.Background(), "u1"); len(got) != 1 || got[Key(cookie)].UserULID != "u1" {
		t.Errorf("ByUser(u1) = %+v; want the session under Key(cookie)", got)
	}
}

func TestWriteThroughDeleteRemovesRow(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s1 := NewStore(sqlDB)
	s1.Put(context.Background(), "sid-1", Session{UserULID: "u1", ExpiresAt: time.Now().Add(TTL)})
	if err := s1.Delete(context.Background(), "sid-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	s2 := NewStore(sqlDB)
	if _, ok := s2.Get(context.Background(), "sid-1"); ok {
		t.Errorf("deleted session survived reload")
	}
}

func TestRenewExtendsOnlyPastHalfway(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	s.Put(context.Background(), "fresh", Session{UserULID: "U1", ExpiresAt: now.Add(TTL - time.Hour)})
	s.Put(context.Background(), "old", Session{UserULID: "U2", ExpiresAt: now.Add(time.Hour)})
	s.Put(context.Background(), "dead", Session{UserULID: "U3", ExpiresAt: now.Add(-time.Hour)})

	if _, ok := s.Renew(context.Background(), "fresh"); ok {
		t.Error("Renew extended a session with more than half its life left")
	}
	if _, ok := s.Renew(context.Background(), "dead"); ok {
		t.Error("Renew extended an expired session")
	}
	if _, ok := s.Renew(context.Background(), "missing"); ok {
		t.Error("Renew extended a missing session")
	}
	exp, ok := s.Renew(context.Background(), "old")
	if !ok || !exp.Equal(now.Add(TTL)) {
		t.Fatalf("Renew(old) = (%v, %v); want (%v, true)", exp, ok, now.Add(TTL))
	}
	if got, _ := s.Get(context.Background(), "old"); !got.ExpiresAt.Equal(now.Add(TTL)) || got.UserULID != "U2" {
		t.Errorf("Get after Renew = %+v", got)
	}
}

// A recovery session lasts RecoveryTTL from its link's use, however much
// it is used.
func TestRenewSkipsRecoverySessions(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	for _, r := range []string{RestrictedRecovery, RestrictedRecoveryAdmin} {
		s.Put(context.Background(), r, Session{UserULID: "U1", ExpiresAt: now.Add(RecoveryTTL), Restricted: r})
		if _, ok := s.Renew(context.Background(), r); ok {
			t.Errorf("Renew extended a %s session", r)
		}
		if got, _ := s.Get(context.Background(), r); !got.Recovery() {
			t.Errorf("%s session reads as not a recovery: %+v", r, got)
		}
	}
	if (Session{}).Recovery() {
		t.Error("an ordinary session reads as a recovery")
	}
}

// The devices choice is read under the name of the request's scheme only:
// over https the __Host- cookie, so a plain-named one a sibling host set
// keeps nothing.
func TestKeepDevicesChosen(t *testing.T) {
	req := func(name, value string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: name, Value: value})
		return r
	}
	for _, c := range []struct {
		name, value  string
		secure, want bool
	}{
		{RecoveryDevicesCookieSecure, RecoveryKeepDevices, true, true},
		{RecoveryDevicesCookie, RecoveryKeepDevices, false, true},
		{RecoveryDevicesCookie, RecoveryKeepDevices, true, false},
		{RecoveryDevicesCookieSecure, RecoveryKeepDevices, false, false},
		{RecoveryDevicesCookieSecure, "yes", true, false},
	} {
		if got := KeepDevicesChosen(req(c.name, c.value), c.secure); got != c.want {
			t.Errorf("%s=%s secure=%v: %v, want %v", c.name, c.value, c.secure, got, c.want)
		}
	}
}

func TestWriteThroughRenewIsDurable(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s1 := NewStore(sqlDB)
	s1.Put(context.Background(), "sid-1", Session{UserULID: "u1", CSRFToken: "c1", ExpiresAt: time.Now().Add(time.Hour)})
	exp, ok := s1.Renew(context.Background(), "sid-1")
	if !ok {
		t.Fatal("Renew did not renew a session an hour from expiry")
	}
	s2 := NewStore(sqlDB)
	got, ok := s2.Get(context.Background(), "sid-1")
	if !ok || !got.ExpiresAt.Equal(exp) || got.CSRFToken != "c1" {
		t.Errorf("reloaded session = (%+v, %v); want expiry %v", got, ok, exp)
	}
}

// A renewal never writes a row back: a logout that removed it from the
// database stays a logout across a restart.
func TestRenewDoesNotResurrectDeletedRow(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s1 := NewStore(sqlDB)
	s1.Put(context.Background(), "sid-1", Session{UserULID: "u1", ExpiresAt: time.Now().Add(time.Hour)})
	// The logout's durable delete lands; its map eviction has not yet.
	if err := db.New(sqlDB).DeleteSession(context.Background(), Key("sid-1")); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	s1.Renew(context.Background(), "sid-1")
	s2 := NewStore(sqlDB)
	if _, ok := s2.Get(context.Background(), "sid-1"); ok {
		t.Error("renewal brought back a deleted session row")
	}
}

func TestGetSkipsExpiredRows(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s1 := NewStore(sqlDB)
	s1.Put(context.Background(), "live", Session{UserULID: "u1", ExpiresAt: time.Now().Add(TTL)})
	s1.Put(context.Background(), "dead", Session{UserULID: "u2", ExpiresAt: time.Now().Add(-time.Hour)})
	s2 := NewStore(sqlDB)
	if _, ok := s2.Get(context.Background(), "live"); !ok {
		t.Errorf("live session lost on reload")
	}
	if _, ok := s2.Get(context.Background(), "dead"); ok {
		t.Errorf("expired session loaded")
	}
}

// flakyDB wraps a db.DBTX, failing the first `failures` ExecContext calls
// with a transient error and delegating afterwards. Used to exercise the
// revocation retry + fail-closed paths.
type flakyDB struct {
	db.DBTX
	failures int
}

func (f *flakyDB) ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error) {
	if f.failures > 0 {
		f.failures--
		return nil, errors.New("transient db failure")
	}
	return f.DBTX.ExecContext(ctx, query, args...)
}

// shrinkRetryDelay makes the revocation retry loop effectively instant for
// the duration of a test.
func shrinkRetryDelay(t *testing.T) {
	t.Helper()
	prev := revokeRetryDelay
	revokeRetryDelay = time.Millisecond
	t.Cleanup(func() { revokeRetryDelay = prev })
}

func TestDeleteFailsClosedWhenDurableDeleteFails(t *testing.T) {
	shrinkRetryDelay(t)
	sqlDB := dbtest.Open(t)
	s := NewStore(sqlDB)
	s.Put(context.Background(), "sid-1", Session{UserULID: "u1", ExpiresAt: time.Now().Add(TTL)})
	s.qw = db.New(&flakyDB{DBTX: sqlDB, failures: revokeAttempts + 1}) // outlasts every retry
	if err := s.Delete(context.Background(), "sid-1"); err == nil {
		t.Fatal("Delete returned nil even though the durable delete failed")
	}
	// The row survived, so the session still works: the error is what
	// keeps the logout from reporting success.
	assertEvicted(t, s, "sid-1")
}

func TestDeleteRetriesTransientFailureSoRestartCannotResurrect(t *testing.T) {
	shrinkRetryDelay(t)
	sqlDB := dbtest.Open(t)
	s := NewStore(sqlDB)
	s.Put(context.Background(), "sid-1", Session{UserULID: "u1", ExpiresAt: time.Now().Add(TTL)})
	s.qw = db.New(&flakyDB{DBTX: sqlDB, failures: revokeAttempts - 1}) // last retry succeeds
	if err := s.Delete(context.Background(), "sid-1"); err != nil {
		t.Fatalf("Delete did not absorb a transient failure: %v", err)
	}
	// Simulate a restart: the successfully reported delete must hold.
	s2 := NewStore(sqlDB)
	if _, ok := s2.Get(context.Background(), "sid-1"); ok {
		t.Error("session resurrected after restart despite Delete reporting success")
	}
}

func TestDeleteByUserFailsClosedWhenDurableDeleteFails(t *testing.T) {
	shrinkRetryDelay(t)
	sqlDB := dbtest.Open(t)
	s := NewStore(sqlDB)
	s.Put(context.Background(), "sid-1", Session{UserULID: "u1", ExpiresAt: time.Now().Add(TTL)})
	s.qw = db.New(&flakyDB{DBTX: sqlDB, failures: revokeAttempts + 1})
	if err := s.DeleteByUser(context.Background(), "u1"); err == nil {
		t.Fatal("DeleteByUser returned nil even though the durable delete failed")
	}
	assertEvicted(t, s, "sid-1")
}

func TestDeleteByUserIsDurableAcrossRestart(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s := NewStore(sqlDB)
	exp := time.Now().Add(TTL)
	s.Put(context.Background(), "sid-1", Session{UserULID: "u1", ExpiresAt: exp})
	s.Put(context.Background(), "sid-2", Session{UserULID: "u1", ExpiresAt: exp})
	s.Put(context.Background(), "sid-3", Session{UserULID: "u2", ExpiresAt: exp})
	if err := s.DeleteByUser(context.Background(), "u1"); err != nil {
		t.Fatalf("DeleteByUser: %v", err)
	}
	s2 := NewStore(sqlDB)
	for _, id := range []string{"sid-1", "sid-2"} {
		if _, ok := s2.Get(context.Background(), id); ok {
			t.Errorf("u1 session %s survived restart after DeleteByUser", id)
		}
	}
	if _, ok := s2.Get(context.Background(), "sid-3"); !ok {
		t.Error("DeleteByUser removed another user's session")
	}
}

func TestSweepDeletesExpiredRows(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s := NewStore(sqlDB)
	s.Put(context.Background(), "dead", Session{UserULID: "u", ExpiresAt: time.Now().Add(-time.Hour)})
	s.Sweep(context.Background())
	s2 := NewStore(sqlDB)
	if _, ok := s2.Get(context.Background(), "dead"); ok {
		t.Errorf("Sweep left expired row in DB")
	}
}

// TestAuthedAtAndRestrictedSurviveRestart: the sign-in time and the
// restriction are written through and loaded back, and a row from before
// the columns (authed_at 0) loads as never authenticated.
func TestAuthedAtAndRestrictedSurviveRestart(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s := NewStore(sqlDB)
	authed := time.Now().Add(-3 * time.Minute).Truncate(time.Second).UTC()
	s.Put(context.Background(), "fresh", Session{UserULID: "u1", ExpiresAt: time.Now().Add(TTL), AuthedAt: authed})
	s.Put(context.Background(), "recovery", Session{UserULID: "u1", ExpiresAt: time.Now().Add(TTL), AuthedAt: authed, Restricted: RestrictedRecovery})
	if err := db.New(sqlDB).UpsertSession(context.Background(), db.UpsertSessionParams{
		ID: Key("old"), UserULID: "u1", CSRFToken: "c", ExpiresAt: time.Now().Add(TTL).UnixNano(),
	}); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}
	s2 := NewStore(sqlDB)
	fresh, _ := s2.Get(context.Background(), "fresh")
	if !fresh.AuthedAt.Equal(authed) || fresh.Restricted != "" {
		t.Errorf("fresh = %+v, want authed at %v, unrestricted", fresh, authed)
	}
	if rec, _ := s2.Get(context.Background(), "recovery"); rec.Restricted != RestrictedRecovery {
		t.Errorf("recovery restricted = %q, want %q", rec.Restricted, RestrictedRecovery)
	}
	old, ok := s2.Get(context.Background(), "old")
	if !ok || !old.AuthedAt.IsZero() {
		t.Errorf("old = %+v (ok %v), want a session with no sign-in time", old, ok)
	}
	if old.AuthedWithin(time.Now(), RecentAuth) {
		t.Error("a session with no sign-in time counts as recent")
	}
}

func TestAuthedWithin(t *testing.T) {
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		authed time.Time
		want   bool
	}{
		{"never", time.Time{}, false},
		{"just now", now, true},
		{"inside the window", now.Add(-RecentAuth + time.Second), true},
		{"at the window", now.Add(-RecentAuth), false},
		{"long ago", now.Add(-time.Hour), false},
		{"in the future", now.Add(time.Minute), false},
	} {
		if got := (Session{AuthedAt: tc.authed}).AuthedWithin(now, RecentAuth); got != tc.want {
			t.Errorf("%s: AuthedWithin = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestDeleteByUserExceptKeepsOneSession: every other session of the user
// goes, durably; the kept one and other users' stay.
func TestDeleteByUserExceptKeepsOneSession(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s := NewStore(sqlDB)
	exp := time.Now().Add(TTL)
	s.Put(context.Background(), "keep", Session{UserULID: "u1", ExpiresAt: exp})
	s.Put(context.Background(), "other-1", Session{UserULID: "u1", ExpiresAt: exp})
	s.Put(context.Background(), "other-2", Session{UserULID: "u1", ExpiresAt: exp})
	s.Put(context.Background(), "u2", Session{UserULID: "u2", ExpiresAt: exp})
	if err := s.DeleteByUserExcept(context.Background(), "u1", "keep"); err != nil {
		t.Fatalf("DeleteByUserExcept: %v", err)
	}
	for _, st := range []*Store{s, NewStore(sqlDB)} {
		for _, id := range []string{"other-1", "other-2"} {
			if _, ok := st.Get(context.Background(), id); ok {
				t.Errorf("session %s survived DeleteByUserExcept", id)
			}
		}
		for _, id := range []string{"keep", "u2"} {
			if _, ok := st.Get(context.Background(), id); !ok {
				t.Errorf("session %s was revoked", id)
			}
		}
	}
}

func TestDeleteByUserExceptFailsClosedWhenDurableDeleteFails(t *testing.T) {
	shrinkRetryDelay(t)
	sqlDB := dbtest.Open(t)
	s := NewStore(sqlDB)
	s.Put(context.Background(), "keep", Session{UserULID: "u1", ExpiresAt: time.Now().Add(TTL)})
	s.Put(context.Background(), "other", Session{UserULID: "u1", ExpiresAt: time.Now().Add(TTL)})
	s.qw = db.New(&flakyDB{DBTX: sqlDB, failures: revokeAttempts + 1})
	if err := s.DeleteByUserExcept(context.Background(), "u1", "keep"); err == nil {
		t.Fatal("DeleteByUserExcept returned nil even though the durable delete failed")
	}
	assertEvicted(t, s, "other")
	s.mu.RLock()
	_, kept := s.sessions[Key("keep")]
	s.mu.RUnlock()
	if !kept && !s.suspended {
		t.Error("the kept session was evicted")
	}
}

// assertEvicted fails t if s's map still holds id's session.
func assertEvicted(t *testing.T, s *Store, id string) {
	t.Helper()
	s.mu.RLock()
	_, ok := s.sessions[Key(id)]
	s.mu.RUnlock()
	if ok {
		t.Errorf("session %s still in memory after a failed revocation", id)
	}
}

// listen runs the entity cache's listener for st over sqlDB, as the db node
// runs it for the server's store, and returns once it listens (and so has
// resumed st). It stops when t ends.
func listen(t *testing.T, sqlDB *sql.DB, st *Store) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	listening := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = appdb.ListenEntityCache(ctx, dbtest.URL(t, sqlDB), st, appdb.ListenOptions{
			Listening: func(uint32) {
				select {
				case listening <- struct{}{}:
				default:
				}
			},
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-listening:
	case <-time.After(30 * time.Second):
		t.Fatal("the listener did not listen within 30s")
	}
}

// inMemory reports whether st's map holds id's session.
func inMemory(st *Store, id string) bool {
	st.mu.RLock()
	defer st.mu.RUnlock()
	_, ok := st.sessions[Key(id)]
	return ok
}

// twoServers is two stores over one database, each with its listener, as
// a deploy runs the old and the new server.
func twoServers(t *testing.T) (a, b *Store, sqlDB *sql.DB) {
	sqlDB = dbtest.Open(t)
	a, b = NewStore(sqlDB), NewStore(sqlDB)
	listen(t, sqlDB, a)
	listen(t, sqlDB, b)
	return a, b, sqlDB
}

// A sign-in on one server is a session on the other: the new server
// booting beside the old one, or the old one draining beside the new.
func TestASessionMintedOnAnotherServerIsFound(t *testing.T) {
	a, b, _ := twoServers(t)
	ctx := context.Background()
	if _, ok := b.Get(ctx, "sid-1"); ok {
		t.Fatal("B found a session nobody minted")
	}
	a.Put(ctx, "sid-1", Session{UserULID: "u1", CSRFToken: "c1", ExpiresAt: time.Now().Add(TTL)})
	got, ok := b.Get(ctx, "sid-1")
	if !ok || got.UserULID != "u1" || got.CSRFToken != "c1" {
		t.Fatalf("B.Get = (%+v, %v); want A's session (a miss before it was minted is not kept)", got, ok)
	}
	// A's own notice may drop B's first read; once it has come, B keeps
	// what it reads.
	waitFor(t, "B to keep the session", func() bool {
		_, ok := b.Get(ctx, "sid-1")
		return ok && inMemory(b, "sid-1")
	})
}

// A sign-out or a revocation on one server holds on the other once its
// notice arrives, though the other served the session from memory.
func TestASignOutOnAnotherServerHoldsThere(t *testing.T) {
	a, b, _ := twoServers(t)
	ctx := context.Background()
	exp := time.Now().Add(TTL)
	a.Put(ctx, "out", Session{UserULID: "u1", ExpiresAt: exp})
	a.Put(ctx, "revoked-1", Session{UserULID: "u2", ExpiresAt: exp})
	a.Put(ctx, "revoked-2", Session{UserULID: "u2", ExpiresAt: exp})
	a.Put(ctx, "bystander", Session{UserULID: "u3", ExpiresAt: exp})
	ids := []string{"out", "revoked-1", "revoked-2", "bystander"}
	waitFor(t, "B to keep every session", func() bool {
		for _, id := range ids {
			if _, ok := b.Get(ctx, id); !ok || !inMemory(b, id) {
				return false
			}
		}
		return true
	})

	if err := a.Delete(ctx, "out"); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteByUser(ctx, "u2"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the sign-outs to reach B", func() bool {
		for _, id := range ids[:3] {
			if _, ok := b.Get(ctx, id); ok {
				return false
			}
		}
		return true
	})
	if _, ok := b.Get(ctx, "bystander"); !ok {
		t.Error("B lost a session nobody revoked")
	}
}

// A renewal on one server stands though another, which has not heard of
// it yet and whose clock is behind, renews the same session too.
func TestARenewalOnAnotherServerStands(t *testing.T) {
	sqlDB := dbtest.Open(t)
	ctx := context.Background()
	now := time.Now()
	a, b := NewStore(sqlDB), NewStore(sqlDB)
	// B serves from memory and hears nothing: the notice is still on its way.
	b.Resume()
	a.now = func() time.Time { return now }
	b.now = func() time.Time { return now.Add(-time.Minute) }
	a.Put(ctx, "sid-1", Session{UserULID: "u1", ExpiresAt: now.Add(time.Hour)})
	if _, ok := b.Get(ctx, "sid-1"); !ok || !inMemory(b, "sid-1") {
		t.Fatal("B did not keep the session")
	}
	want, ok := a.Renew(ctx, "sid-1")
	if !ok || !want.Equal(now.Add(TTL)) {
		t.Fatalf("A.Renew = (%v, %v)", want, ok)
	}
	got, ok := b.Renew(ctx, "sid-1")
	if !ok || !got.Equal(want) {
		t.Errorf("B.Renew = (%v, %v); want A's later expiry %v reported", got, ok, want)
	}
	row, err := db.New(sqlDB).GetSession(ctx, Key("sid-1"))
	if err != nil {
		t.Fatal(err)
	}
	if exp := time.Unix(0, row.ExpiresAt); !exp.Equal(want) {
		t.Errorf("stored expiry %v; want A's %v, never moved back", exp, want)
	}
}

// An entry that expired in memory is read again: another server may have
// renewed it.
func TestAnExpiredCopyIsReadAgain(t *testing.T) {
	sqlDB := dbtest.Open(t)
	ctx := context.Background()
	s := NewStore(sqlDB)
	s.Resume()
	now := time.Now()
	s.Put(ctx, "sid-1", Session{UserULID: "u1", ExpiresAt: now.Add(time.Minute)})
	if err := db.New(sqlDB).UpsertSession(ctx, db.UpsertSessionParams{
		ID: Key("sid-1"), UserULID: "u1", ExpiresAt: now.Add(TTL).UnixNano(),
	}); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return now.Add(2 * time.Minute) }
	if got, ok := s.Get(ctx, "sid-1"); !ok || !got.ExpiresAt.Equal(now.Add(TTL)) {
		t.Errorf("Get = (%+v, %v); want the renewed row", got, ok)
	}
}

// While suspended (no listener listening) the store keeps nothing and
// every lookup reads the database, so a write it cannot hear of still
// counts.
func TestASuspendedStoreReadsTheDatabaseEveryTime(t *testing.T) {
	sqlDB := dbtest.Open(t)
	ctx := context.Background()
	s := NewStore(sqlDB)
	s.Put(ctx, "sid-1", Session{UserULID: "u1", ExpiresAt: time.Now().Add(TTL)})
	if _, ok := s.Get(ctx, "sid-1"); !ok || inMemory(s, "sid-1") {
		t.Fatalf("a new store (suspended) kept a session: ok %v", ok)
	}
	s.Resume()
	if _, ok := s.Get(ctx, "sid-1"); !ok || !inMemory(s, "sid-1") {
		t.Fatal("a resumed store did not keep the session")
	}
	s.Suspend()
	if err := db.New(sqlDB).DeleteSession(ctx, Key("sid-1")); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get(ctx, "sid-1"); ok {
		t.Error("a suspended store served a session deleted behind it")
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A read that fails says so: the session may exist, which no session
// found does not.
func TestLookupReportsAFailedRead(t *testing.T) {
	down := dbtest.Open(t)
	_ = down.Close()
	if _, ok, err := NewStore(down).Lookup(context.Background(), "sid-1"); ok || err == nil {
		t.Fatalf("Lookup over a closed pool = %v, %v; want an error", ok, err)
	}
	if _, ok, err := NewStore(dbtest.Open(t)).Lookup(context.Background(), "sid-1"); ok || err != nil {
		t.Fatalf("Lookup of a missing session = %v, %v; want none and no error", ok, err)
	}
}
