// Package sessions owns the browser-cookie session store used by the
// HTTP server for the /login + cookie-auth flow. The sessions table in the
// app database is the truth; the store keeps the sessions it has read in
// an in-memory map, which the table's notices keep current with every
// other server's writes (Store). Mutations (Put, Renew, Delete, Sweep)
// write through to the database synchronously so a crash never loses a
// session. Revocation (Delete, DeleteByUser) fails closed: the database
// delete happens first, transient errors are retried, and a persistent
// failure is returned so callers never report a logout as successful
// while the row could bring the session back. Passing nil for the
// database disables persistence entirely (in-memory only, used in tests).
//
// A session is opaque to callers; lookups by session ID return the bound
// user ULID + CSRF token + expiry. Callers pass the raw cookie value; the
// store keys its map and the sessions table by Key(id), its hash, so a
// read of the table (a backup, a SQL session) holds nothing a browser can
// present. The store has lazy expiry (an expired session is never
// returned) and a 5-minute background sweep so abandoned sessions cannot
// accumulate indefinitely.
package sessions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

// TTL is how long a session lasts without use. A session in use is renewed
// to a full TTL (see Renew), so only a week away from the site means signing
// in again.
const TTL = 7 * 24 * time.Hour

// renewWithin is how close to expiry a session must be before Renew extends
// it. Renewing only past the halfway mark keeps it to one database write per
// active user every few days instead of one per request.
const renewWithin = TTL / 2

// CookieName is the browser session cookie name. Both the
// httpserver/server auth middleware (which reads it) and ui/server
// login handlers (which set + clear it) reference this constant, so
// the name cannot drift.
const CookieName = "gs_session"

// sweepInterval controls the cadence of the background sweep job
// that purges expired entries. Exported as a package var so tests can
// shrink it.
var sweepInterval = 5 * time.Minute

// revokeAttempts bounds the inline retry loop for durable revocation
// deletes: a revocation must not fail on a transient database error.
// revokeRetryDelay is a package var so tests can shrink it.
const revokeAttempts = 3

var revokeRetryDelay = 50 * time.Millisecond

// RecentAuth is how long a sign-in or re-authentication counts as recent:
// adding or removing a sign-in method, changing the commit email and
// approving a gs login need one this recent (docs/design/2026-11-01-sign-in.md,
// "Sessions, re-authentication, and what revokes what").
const RecentAuth = 10 * time.Minute

// RestrictedRecovery marks a recovery link's session, which reaches only
// the recovery page until the user adds a sign-in method.
// RestrictedRecoveryAdmin is one whose link was minted with --admin: the
// user becomes a site admin when that recovery completes.
const (
	RestrictedRecovery      = "recovery"
	RestrictedRecoveryAdmin = "recovery_admin"
)

// RecoveryTTL is how long a recovery link's session lasts. It is never
// renewed: it exists to add a sign-in method, and adding one replaces it
// with an ordinary session.
const RecoveryTTL = 30 * time.Minute

// The recovery devices cookie carries the recovery page's "Sign out every
// device" choice to the request that completes the recovery, which may
// come back from GitHub or the OIDC provider. Its value
// RecoveryKeepDevices keeps the user's gs login devices; without it they
// are revoked. Over https it is RecoveryDevicesCookieSecure, whose
// __Host- prefix makes the browser refuse one that is not Secure, has a
// Domain, or another Path, so a sibling host cannot plant it; plain http
// (local dev) cannot carry that prefix and uses RecoveryDevicesCookie.
const (
	RecoveryDevicesCookie       = "gs_recover_devices"
	RecoveryDevicesCookieSecure = "__Host-gs_recover_devices"
	RecoveryKeepDevices         = "keep"
)

// RecoveryDevicesCookieName is the cookie's name for a request over https
// (secure) or plain http.
func RecoveryDevicesCookieName(secure bool) string {
	if secure {
		return RecoveryDevicesCookieSecure
	}
	return RecoveryDevicesCookie
}

// KeepDevicesChosen reports whether r carries the recovery page's choice
// to keep the devices: the cookie of r's scheme (secure) with the value
// RecoveryKeepDevices. An https request reads only the __Host- name, so a
// plain-named cookie a sibling host set is ignored.
func KeepDevicesChosen(r *http.Request, secure bool) bool {
	c, err := r.Cookie(RecoveryDevicesCookieName(secure))
	return err == nil && c.Value == RecoveryKeepDevices
}

// Session is the record stored under each session ID. UserULID, CSRFToken,
// AuthedAt and Restricted are populated at mint time and never mutated (a
// re-authentication mints a new session); ExpiresAt starts at TTL from the
// mint time and moves out when Renew extends it.
type Session struct {
	UserULID  string
	CSRFToken string
	ExpiresAt time.Time
	// AuthedAt is when the user last proved who they are in this session:
	// the sign-in that minted it, or the re-authentication that rotated
	// it. Zero for a session from before it was recorded.
	AuthedAt time.Time
	// Restricted is "", RestrictedRecovery or RestrictedRecoveryAdmin.
	Restricted string
}

// Recovery reports whether the session is a recovery link's, restricted
// to the recovery page.
func (s Session) Recovery() bool {
	return s.Restricted == RestrictedRecovery || s.Restricted == RestrictedRecoveryAdmin
}

// AuthedWithin reports whether the session's user proved who they are
// within d of now. A session with no recorded sign-in never has, and
// neither has one whose sign-in is in the future (a clock that moved back
// must not stretch the window).
func (s Session) AuthedWithin(now time.Time, d time.Duration) bool {
	if s.AuthedAt.IsZero() {
		return false
	}
	age := now.Sub(s.AuthedAt)
	return age >= 0 && age < d
}

// authedAtUnix is AuthedAt as the column stores it: unix seconds, 0 for
// none.
func (s Session) authedAtUnix() int64 {
	if s.AuthedAt.IsZero() {
		return 0
	}
	return s.AuthedAt.Unix()
}

// authedAtFromUnix is the column's unix seconds as a time, zero for 0.
func authedAtFromUnix(sec int64) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

// Key is the hash a session is stored under: the sessions table's id and
// the in-memory map's key for the cookie value id. It is auth.HashToken,
// the form device tokens and login links are stored in, and the migration
// that hashed the rows written before it (00009_session_id_hash.sql)
// computes the same string in SQL.
func Key(id string) string { return auth.HashToken(id) }

// Store is the public surface. It keeps the sessions it has read in an
// in-memory map and reads the database on a miss; mutations write through
// to the database synchronously so a crash never loses a session. q == nil
// disables persistence (in-memory only: the map is then the whole store).
//
// With a database, the map is a cache, and more than one server may run
// over the table (a deploy runs the old and the new server together;
// docs/design/2026-11-15-no-volume.md). A session another server minted is
// read on the miss. A write another server made reaches this one as the
// entity_cache notice the sessions table's trigger sends (migration
// 00010_session_notices.sql), which the listener that keeps the entity
// cache current delivers here too (appdb.ListenEntityCache, through
// Wrote): every notice of a sessions write drops the whole map, so a
// sign-out or a revocation on any server holds here once its notice
// arrives. The map serves only while that listener listens: a store with
// a database starts suspended, and while suspended (Suspend, Resume) every
// lookup reads the database and nothing is kept.
type Store struct {
	mu  sync.RWMutex
	now func() time.Time
	// sessions is keyed by Key(cookie value), as the table is.
	sessions map[string]Session
	// gen counts the map's drops (a notice, Suspend, Resume). A read of the
	// database is kept only if no drop came while it read: one that raced a
	// revocation must not put the revoked session back.
	gen uint64
	// suspended keeps the map empty and every lookup on the database while
	// the store cannot hear other servers' writes.
	suspended bool

	q  *db.Queries // reads (read pool)
	qw *db.Queries // writes (write pool)
}

// NewStore returns a store over sqlDB, or an in-memory one for nil. With a
// database it starts suspended: it reads the database for every lookup
// until a listener resumes it (Resume).
func NewStore(sqlDB *sql.DB) *Store {
	return NewStoreRW(sqlDB, sqlDB)
}

// NewStoreRW splits reads onto readDB and writes onto writeDB. Pass nil readDB
// for in-memory-only operation (tests).
func NewStoreRW(readDB, writeDB *sql.DB) *Store {
	s := &Store{now: time.Now, sessions: map[string]Session{}}
	if readDB != nil {
		s.q = db.New(readDB)
		s.qw = db.New(writeDB)
		s.suspended = true
	}
	return s
}

// fromRow is a sessions row as a Session.
func fromRow(r db.Session) Session {
	return Session{
		UserULID: r.UserULID, CSRFToken: r.CSRFToken, ExpiresAt: time.Unix(0, r.ExpiresAt).UTC(),
		AuthedAt: authedAtFromUnix(r.AuthedAt), Restricted: r.Restricted,
	}
}

// Get is Lookup for a caller that treats a failed read as no session.
func (s *Store) Get(ctx context.Context, id string) (Session, bool) {
	sess, ok, _ := s.Lookup(ctx, id)
	return sess, ok
}

// Lookup returns the session bound to id if it exists and has not
// expired: from the map, else from the database, keeping what it read. An
// expired entry in the map is dropped and the row read again (another
// server may have renewed it); an expired row is not returned and its
// durable cleanup is the sweep's. A database read that fails is logged
// and returned: the session may exist, so a caller must not treat the
// cookie as dead (the auth middleware keeps it and serves the request as
// anonymous).
func (s *Store) Lookup(ctx context.Context, id string) (Session, bool, error) {
	key := Key(id)
	now := s.now()
	s.mu.RLock()
	sess, ok := s.sessions[key]
	gen := s.gen
	s.mu.RUnlock()
	if ok && now.Before(sess.ExpiresAt) {
		return sess, true, nil
	}
	if ok {
		s.drop(key, gen)
	}
	if s.q == nil {
		return Session{}, false, nil
	}
	row, err := s.q.GetSession(ctx, key)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, false, nil
	}
	if err != nil {
		log.ErrorContext(ctx, "sessions store: read", "err", err)
		return Session{}, false, fmt.Errorf("sessions: read: %w", err)
	}
	sess = fromRow(row)
	if !now.Before(sess.ExpiresAt) {
		return Session{}, false, nil
	}
	s.keep(key, sess, gen)
	return sess, true, nil
}

// keep puts sess in the map under key, unless the map was dropped since
// gen (the read may predate a revocation) or the store is suspended.
func (s *Store) keep(key string, sess Session, gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.suspended || s.gen != gen {
		return
	}
	s.sessions[key] = sess
}

// drop evicts key's entry, read at gen, from the map: lazy expiry. An
// entry put after gen is someone else's newer read and stays.
func (s *Store) drop(key string, gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen == gen {
		delete(s.sessions, key)
	}
}

// ByUser is every unexpired session of userULID, by Key: the admin
// console's list of a user's browsers. With a database it reads the table,
// which holds every server's sessions; a read that fails is logged and
// lists none. A caller that looks for a cookie's session among them
// compares Key(cookie value).
func (s *Store) ByUser(ctx context.Context, userULID string) map[string]Session {
	now := s.now()
	out := map[string]Session{}
	if s.q != nil {
		rows, err := s.q.ListSessionsByUser(ctx, userULID)
		if err != nil {
			log.ErrorContext(ctx, "sessions store: list a user's sessions", "err", err)
			return out
		}
		for _, r := range rows {
			if sess := fromRow(r); now.Before(sess.ExpiresAt) {
				out[r.ID] = sess
			}
		}
		return out
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for key, sess := range s.sessions {
		if sess.UserULID == userULID && now.Before(sess.ExpiresAt) {
			out[key] = sess
		}
	}
	return out
}

// Put stores sess under id and writes through to the database. Its id is
// new (a fresh random cookie value), so no other server has a copy to
// drop; the map keeps it unless the store is suspended.
func (s *Store) Put(ctx context.Context, id string, sess Session) {
	key := Key(id)
	s.mu.Lock()
	if !s.suspended {
		s.sessions[key] = sess
	}
	s.mu.Unlock()
	if s.qw != nil {
		// Best-effort: a failed write means this session won't survive a
		// restart, nor reach another server.
		if err := s.qw.UpsertSession(ctx, db.UpsertSessionParams{
			ID: key, UserULID: sess.UserULID, CSRFToken: sess.CSRFToken,
			ExpiresAt: sess.ExpiresAt.UnixNano(),
			AuthedAt:  sess.authedAtUnix(), Restricted: sess.Restricted,
		}); err != nil {
			log.ErrorContext(ctx, "sessions store: write-through put", "err", err)
		}
	}
}

// Renew extends id's session to a full TTL from now once less than
// renewWithin of it is left, writing the new expiry through. It reports the
// new expiry and whether it renewed; a missing or expired session is never
// renewed, and neither is a recovery session (RecoveryTTL). The write
// never moves the row's expiry back, so a renewal another server made
// stands, and the expiry reported is the row's.
func (s *Store) Renew(ctx context.Context, id string) (time.Time, bool) {
	now := s.now()
	key := Key(id)
	s.mu.RLock()
	gen := s.gen
	s.mu.RUnlock()
	sess, ok := s.Get(ctx, id)
	if !ok || sess.ExpiresAt.Sub(now) >= renewWithin || sess.Recovery() {
		return time.Time{}, false
	}
	sess.ExpiresAt = now.Add(TTL)
	if s.qw != nil {
		// RenewSession updates and never inserts, so racing a Delete
		// cannot bring the row back: no row is no renewal.
		exp, err := s.qw.RenewSession(ctx, db.RenewSessionParams{ExpiresAt: sess.ExpiresAt.UnixNano(), ID: key})
		if errors.Is(err, sql.ErrNoRows) {
			s.drop(key, gen)
			return time.Time{}, false
		}
		if err != nil {
			// Best-effort like Put: the session keeps its old expiry.
			log.ErrorContext(ctx, "sessions store: write-through renew", "err", err)
			return time.Time{}, false
		}
		sess.ExpiresAt = time.Unix(0, exp).UTC()
	}
	s.keep(key, sess, gen)
	return sess.ExpiresAt, true
}

// Wrote is the listener's notice that table was written, by any server or
// process (appdb.EntityCache): a write to sessions, or to a table it
// cannot name (""), drops the map, so the next lookup of each session
// reads the database.
func (s *Store) Wrote(table string) {
	if table != "sessions" && table != "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropAll()
}

// Suspend drops the map and makes every lookup read the database, keeping
// nothing, until Resume: for while the store cannot hear other servers'
// writes (the listener lost its connection).
func (s *Store) Suspend() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropAll()
	s.suspended = true
}

// Resume drops the map (writes made while nobody listened were not heard)
// and keeps what lookups read again.
func (s *Store) Resume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropAll()
	s.suspended = false
}

// dropAll empties the map. The caller holds s.mu.
func (s *Store) dropAll() {
	s.gen++
	clear(s.sessions)
}

// Delete revokes id. The database row is deleted first (retrying
// transient failures), then the entry is evicted from the in-memory map,
// so an entry never disappears from the map without the durable delete
// having been attempted. Missing id is a no-op. A non-nil error means the
// revocation did NOT happen — the row survives in the database, and
// every server (this one too, on its next read of it) still honors the
// session — so callers must not report the logout as successful, and
// surface the error for a retry. The in-memory entry is evicted either
// way.
//
// A revocation must not stop halfway because its caller went away, so the
// write keeps ctx's span but not its cancel.
func (s *Store) Delete(ctx context.Context, id string) error {
	ctx = context.WithoutCancel(ctx)
	key := Key(id)
	err := s.durableDelete("delete", func() error {
		return s.qw.DeleteSession(ctx, key)
	})
	s.mu.Lock()
	s.gen++ // a read that raced the delete must not put it back
	delete(s.sessions, key)
	s.mu.Unlock()
	return err
}

// DeleteByUser revokes every session belonging to userULID with the same
// ordering and fail-closed semantics as Delete. Used by admin force-logout
// and user disablement.
func (s *Store) DeleteByUser(ctx context.Context, userULID string) error {
	ctx = context.WithoutCancel(ctx)
	err := s.durableDelete("delete-by-user", func() error {
		_, err := s.qw.DeleteSessionsByUser(ctx, userULID)
		return err
	})
	s.mu.Lock()
	s.gen++
	for id, sess := range s.sessions {
		if sess.UserULID == userULID {
			delete(s.sessions, id)
		}
	}
	s.mu.Unlock()
	return err
}

// DeleteByUserExcept revokes every session of userULID but keepID, with
// Delete's ordering and fail-closed semantics: the revocation when a
// sign-in method is removed or a recovery completes, which keeps the
// session that did it.
func (s *Store) DeleteByUserExcept(ctx context.Context, userULID, keepID string) error {
	ctx = context.WithoutCancel(ctx)
	keep := Key(keepID)
	err := s.durableDelete("delete-by-user-except", func() error {
		_, err := s.qw.DeleteSessionsByUserExcept(ctx, db.DeleteSessionsByUserExceptParams{
			UserULID: userULID, ID: keep,
		})
		return err
	})
	s.mu.Lock()
	s.gen++
	for key, sess := range s.sessions {
		if sess.UserULID == userULID && key != keep {
			delete(s.sessions, key)
		}
	}
	s.mu.Unlock()
	return err
}

// durableDelete runs write with bounded retries so a transient database
// error cannot fail a revocation. A store without persistence (nil qw)
// trivially succeeds. The final error is logged as well as returned, so a
// persistent failure stays observable even if a caller drops the error.
func (s *Store) durableDelete(op string, write func() error) error {
	if s.qw == nil {
		return nil
	}
	var err error
	for attempt := 1; attempt <= revokeAttempts; attempt++ {
		if err = write(); err == nil {
			return nil
		}
		if attempt < revokeAttempts {
			time.Sleep(revokeRetryDelay)
		}
	}
	log.Error("sessions store: durable "+op+" failed", "err", err)
	return fmt.Errorf("sessions: durable %s: %w", op, err)
}

// Sweep deletes all expired sessions from the map and the database.
func (s *Store) Sweep(ctx context.Context) {
	now := s.now()
	s.mu.Lock()
	for id, sess := range s.sessions {
		if !now.Before(sess.ExpiresAt) {
			delete(s.sessions, id)
		}
	}
	s.mu.Unlock()
	if s.qw != nil {
		if err := s.qw.DeleteExpiredSessions(ctx, now.UnixNano()); err != nil {
			log.ErrorContext(ctx, "sessions store: sweep expired", "err", err)
		}
	}
}

// StartSweep starts the background sweep job on r. Returns immediately. The
// job stops when ctx is canceled. It is per-server: every process holds its
// own in-memory copy of the sessions to purge (the durable delete it also
// issues is idempotent).
func (s *Store) StartSweep(ctx context.Context, r jobs.Runner) {
	r.Start(ctx, jobs.Job{
		Name:     "sessions-sweep",
		Scope:    jobs.PerServer,
		Interval: sweepInterval,
		Run:      s.Sweep,
	})
}
