// Package githuboauth owns the GitHub OAuth flow: config validation, a
// thin client wrapper over golang.org/x/oauth2/github, a pending-state
// store (10-min TTL), and a pure HandleCallback core that
// the HTTP layer wraps. The package has no http.ResponseWriter awareness;
// it is exercised end-to-end through internal/server/httpapi/github_oauth.go.
package githuboauth

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

// MaxPending bounds the store globally (#135). /auth/github/start
// is unauthenticated, so without a cap a request flood grows the map for
// the life of the process. Full ⇒ Put returns ErrStoreFull rather than
// evicting: eviction on a public endpoint would let a flood cancel
// legitimate in-progress sign-ins.
//
// The cap used to be 512, which about 50 addresses could fill within the
// 10-minute TTL (the start route allows a burst of 10, then one every 6
// seconds), blocking every GitHub sign-in and signup. Now each client key
// holds at most MaxPendingPerClient, so filling 20,000 takes 2,500 client
// keys at once.
//
// Every field is bounded: Next by nextpath.MaxLen (2,048 bytes), UTM by
// analytics (5 tags of at most 200 bytes), LandingReferrer by the DNS
// name limit (253), Handle by 39, ClientKey by an IP's length, ReauthUser
// and LinkUser by a ULID's 26. An entry is
// about 600 bytes typically and at most about 4.3 KB (measured), so a
// full store is about 12 MB typically and at most about 86 MB.
const MaxPending = 20_000

// MaxPendingPerClient caps the sign-ins in flight from one client key (the
// resolved client IP, an IPv6 client by its /64: clientip.Key, the rate
// limiters' key). A client's ninth cancels its own oldest, never anyone
// else's.
const MaxPendingPerClient = 8

// ErrStoreFull — the store already holds MaxPending in-flight entries.
// The HTTP layer maps it to 503 + Retry-After.
var ErrStoreFull = errors.New("githuboauth: pending store full")

// Pending is the state stored while a browser is bouncing through GitHub.
// Stored under a random state key minted in /auth/github/start; consumed
// once at /auth/github/callback.
type Pending struct {
	// Next is the post-success redirect target on this server. Already
	// passed through safeNext at /auth/github/start so we can trust it.
	Next string

	// UTM holds the utm_* campaign tags of the visit that started this
	// sign-in (nil when untagged). It rides the round trip through GitHub
	// so the signup analytics event can name the campaign that brought
	// the new account.
	UTM map[string]string

	// LandingReferrer is the host of the other site the landing visit came
	// from ("www.linkedin.com"), "" when it came from none or the host is
	// unknown. Signups from untagged links are attributed by it.
	LandingReferrer string

	// Handle is the handle typed on /signup before the visitor left for
	// GitHub ("" when none). A new person's handle picker starts from it.
	Handle string

	// ClientKey is who started the sign-in (clientip.Key of the client
	// IP), for MaxPendingPerClient. The HTTP layer always sets it.
	ClientKey string

	// ReauthUser marks a re-authentication rather than a sign-in: the
	// ULID of the signed-in user it must prove. The callback signs no one
	// in for it; it reports the account GitHub vouched for (Reauth).
	ReauthUser string

	// LinkUser marks a link of GitHub sign-in to a signed-in account
	// (Settings, Sign-in methods): the ULID of that account. The callback
	// signs no one in and writes nothing for it; it reports the GitHub
	// account (Link), which the HTTP layer links once the browser is still
	// that account's.
	LinkUser string

	// ExpiresAt is the absolute deadline. The store rejects Take after
	// this time even if the entry is still in the map.
	ExpiresAt time.Time
}

// PendingStore holds Pending entries keyed by random state token, in a
// ttlstore: in memory, or shared by every server (NewSharedPendingStore)
// so a sign-in started on one server finishes on another. It is
// single-use: Take returns and deletes in one step. A janitor job sweeps
// expired entries periodically; see Sweep.
type PendingStore struct {
	items ttlstore.Store[Pending]
	// evicted counts states the per-client cap removed.
	evicted atomic.Uint64
}

// NewPendingStore returns an empty in-memory PendingStore using the
// supplied clock. Pass time.Now in production; tests inject a
// controllable clock.
func NewPendingStore(now func() time.Time) *PendingStore {
	// At the cap a Put reclaims expired entries before refusing, so
	// recovery tracks TTL expiry rather than the janitor's sweep cadence.
	s := &PendingStore{}
	s.items = ttlstore.NewMemory(now, s.options())
	return s
}

// SharedStoreName names the shared store of GitHub sign-in states.
const SharedStoreName = "github_oauth_states"

// NewSharedPendingStore returns a PendingStore shared by every server on
// pg, so the callback finds a state another server stored. The cap counts
// live states only; pg's cluster job deletes the expired ones.
func NewSharedPendingStore(pg *ttlstore.Postgres, now func() time.Time) *PendingStore {
	s := &PendingStore{}
	s.items = ttlstore.NewShared(pg, SharedStoreName, now, s.options())
	return s
}

// options are the store's caps, the same in memory and shared.
func (s *PendingStore) options() ttlstore.Options[Pending] {
	return ttlstore.Options[Pending]{
		MaxKeys:      MaxPending,
		Group:        func(p Pending) string { return p.ClientKey },
		MaxPerGroup:  MaxPendingPerClient,
		OnGroupEvict: func(string, Pending) { s.evicted.Add(1) },
	}
}

// Put stores p under state. Overwrites any existing entry under the same
// key. Returns ErrStoreFull when MaxPending entries are already in flight
// (recovers as entries are taken or expire). When p's client already holds
// MaxPendingPerClient entries, its oldest is dropped.
func (s *PendingStore) Put(ctx context.Context, state string, p Pending) error {
	if err := s.items.Put(ctx, state, p, p.ExpiresAt); err != nil {
		if errors.Is(err, ttlstore.ErrFull) {
			return ErrStoreFull
		}
		return err
	}
	return nil
}

// Take returns and removes the entry under state in a single atomic
// step. Returns ok=false if the entry is missing, already taken, or
// expired against the store's clock, and an error when the store cannot
// say (a shared store's database is unreachable).
func (s *PendingStore) Take(ctx context.Context, state string) (Pending, bool, error) {
	return s.items.Take(ctx, state)
}

// Sweep removes every entry whose ExpiresAt is <= now. Run periodically
// from a janitor job; safe to call from multiple goroutines.
func (s *PendingStore) Sweep(ctx context.Context) error {
	return s.items.Sweep(ctx)
}

// Evicted reports how many states the per-client cap has removed. A
// rising count while sign-ins fail means many requests share one client
// key: a flood, or a proxy whose client IP is not being resolved. Exposed
// in server_health as signin_evicted_total.
func (s *PendingStore) Evicted() uint64 { return s.evicted.Load() }

// Len reports the number of pending entries. Exposed as the
// github_oauth_pending_states admin metric.
func (s *PendingStore) Len(ctx context.Context) (int, error) {
	return s.items.Len(ctx)
}

// StartSweep starts a job on r that calls Sweep every interval until ctx
// is done. It is per-server, like the in-memory store it sweeps; a shared
// store is swept by its backend's cluster job, so it starts none. The
// serve graft node starts it; tests use Sweep directly.
func (s *PendingStore) StartSweep(ctx context.Context, r jobs.Runner, interval time.Duration) {
	if ttlstore.SweptByCluster(s.items) {
		return
	}
	r.Start(ctx, jobs.Job{
		Name:     "github-oauth-state-sweep",
		Scope:    jobs.PerServer,
		Interval: interval,
		Run: func(ctx context.Context) {
			if err := s.Sweep(ctx); err != nil {
				log.WarnContext(ctx, "github oauth state sweep", "err", err)
			}
		},
	})
}
