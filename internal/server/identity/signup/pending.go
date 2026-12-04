package signup

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

// PendingTTL is how long a person has to pick a handle after the provider
// vouched for them.
const PendingTTL = 10 * time.Minute

// MaxPending bounds the pending signups, like the OAuth states:
// a full store refuses new entries rather than evicting, so a flood cannot
// cancel signups already in progress. Each client key holds at most
// MaxPendingPerClient, so filling it takes 2,500 client keys within
// PendingTTL, and each pending signup also needs a new GitHub account.
// Every field is bounded: what the GitHub state carried (Next, UTM, the
// referrer and the typed handle; see githuboauth.MaxPending), the invite
// token, and the GitHub profile, whose sizes GitHub limits. An entry is
// under 1 KB typically and a few KB at most.
const MaxPending = 20_000

// MaxPendingPerClient caps the pending signups from one client key
// (clientip.Key of the client IP). A client's ninth cancels its own
// oldest.
const MaxPendingPerClient = 8

// ErrStoreFull is returned by PendingStore.Put at MaxPending entries.
var ErrStoreFull = errors.New("signup: pending store full")

// Pending is a signup the provider has vouched for, waiting for the person
// to pick a handle. No account exists until they confirm one. It lives in
// the pending store, under a random key the browser holds in a cookie.
type Pending struct {
	Method Method
	// GitHub is the GitHub account that signed in, for a GitHub signup.
	GitHub users.GitHubProfile
	// OIDC is the OIDC provider's account that signed in, for an OIDC
	// signup (Method MethodOIDC); nil otherwise.
	OIDC *OIDCAccount
	// Handle is what the person typed on /signup before leaving for the
	// provider, "" when they did not.
	Handle string
	// InviteToken is the raw invite the browser carried, claimed only
	// when the account is created.
	InviteToken string
	// Next, UTM and LandingReferrer carry the sign-in's redirect target
	// and attribution through to the account's creation.
	Next            string
	UTM             map[string]string
	LandingReferrer string
	// Refused is the admission refusal's code (the login page's ?err=)
	// when the person may not create an account here, "" when they may.
	// Such a signup offers only adding the GitHub account to an account
	// they have (LinkChosen is set from the start).
	Refused string
	// LinkChosen: the person chose to add the GitHub account to an account
	// they have instead of creating one (/signup/link). The account is
	// added only once this browser has signed in to that account.
	LinkChosen bool
	// ClientKey is who the signup is pending for (clientip.Key of the
	// client IP), for MaxPendingPerClient. The HTTP layer always sets it.
	ClientKey string
	ExpiresAt time.Time
}

// MaxOIDCClaim bounds each OIDCAccount field the HTTP layer keeps, so a
// pending signup stays small whatever the provider puts in its ID token.
// The subject is one too: OpenID Connect caps sub at 255 ASCII characters.
const MaxOIDCClaim = 256

// OIDCAccount is who the OIDC provider vouched for. Issuer and Subject are
// the identity; the rest only prefill the picker and the display name.
type OIDCAccount struct {
	Issuer            string
	Subject           string
	PreferredUsername string
	Name              string
	Email             string
	EmailVerified     bool
}

// PendingStore holds pending signups by key, in a ttlstore.
type PendingStore struct {
	items ttlstore.Store[Pending]
	// evicted counts pending signups the per-client cap removed.
	evicted atomic.Uint64
}

// NewPendingStore returns an empty in-memory store on the given clock.
func NewPendingStore(now func() time.Time) *PendingStore {
	s := &PendingStore{}
	s.items = ttlstore.NewMemory(now, s.options())
	return s
}

// SharedStoreName names the shared store of pending signups.
const SharedStoreName = "signup_pending"

// NewSharedPendingStore returns a store shared by every server on pg, so
// the handle picker finds a signup another server started.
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

// Put stores p under key until p.ExpiresAt. ErrStoreFull at MaxPending.
func (s *PendingStore) Put(ctx context.Context, key string, p Pending) error {
	if err := s.items.Put(ctx, key, p, p.ExpiresAt); err != nil {
		if errors.Is(err, ttlstore.ErrFull) {
			return ErrStoreFull
		}
		return err
	}
	return nil
}

// Get returns the live entry under key without removing it. An error
// means the store cannot say (a shared store's database is unreachable),
// never that there is no entry.
func (s *PendingStore) Get(ctx context.Context, key string) (Pending, bool, error) {
	if key == "" {
		return Pending{}, false, nil
	}
	return s.items.Get(ctx, key)
}

// Take returns and removes the live entry under key in one step, so only
// one request can finish a given signup.
func (s *PendingStore) Take(ctx context.Context, key string) (Pending, bool, error) {
	if key == "" {
		return Pending{}, false, nil
	}
	return s.items.Take(ctx, key)
}

// Update changes the live entry under key in one step, keeping its
// expiry: fn edits it in place. It reports whether there was a live entry;
// with none, fn is not called. fn must not call the store.
func (s *PendingStore) Update(ctx context.Context, key string, fn func(p *Pending)) (bool, error) {
	if key == "" {
		return false, nil
	}
	found := false
	err := s.items.Update(ctx, key, func(p Pending, ok bool) (Pending, time.Time, bool) {
		found = ok
		if !ok {
			return p, time.Time{}, false
		}
		fn(&p)
		return p, p.ExpiresAt, true
	})
	return found, err
}

// Evicted reports how many pending signups the per-client cap has
// removed. Exposed in server_health as part of signin_evicted_total.
func (s *PendingStore) Evicted() uint64 { return s.evicted.Load() }

// Len reports the number of entries.
func (s *PendingStore) Len(ctx context.Context) (int, error) { return s.items.Len(ctx) }

// StartSweep starts a per-server job on r that drops expired entries every
// interval until ctx is done.
func (s *PendingStore) StartSweep(ctx context.Context, r jobs.Runner, interval time.Duration) {
	// A shared store is swept by its backend's cluster job.
	if ttlstore.SweptByCluster(s.items) {
		return
	}
	r.Start(ctx, jobs.Job{
		Name:     "signup-pending-sweep",
		Scope:    jobs.PerServer,
		Interval: interval,
		Run: func(ctx context.Context) {
			if err := s.items.Sweep(ctx); err != nil {
				log.WarnContext(ctx, "signup pending sweep", "err", err)
			}
		},
	})
}
