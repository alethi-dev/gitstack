// Package clihandshake owns the state machine behind the
// `gs login` browser handshake. Mirrors the shape of
// internal/server/identity/githuboauth's PendingStore:
//
//  1. CLI calls POST /api/v1/auth/cli/begin with (code_challenge,
//     device_name). The HTTP handler calls Begin with the caller's IP,
//     which mints a ULID handshake_id and a user code and stores a
//     Pending{Status: StatusPending} recording when and from where the
//     login started. Response: {handshake_id, browser_url, user_code}; gs
//     prints the code.
//
//  2. The browser opens browser_url, the confirm page. Once signed in,
//     the person sees what is asking (device name, start time, start IP)
//     types the code gs printed, and approves or denies. Approve first
//     checks the code (CheckCode), skipped for a CodeOptional row begun by
//     an older gs before a gs that prints codes was published, which
//     counts a wrong one and, at MaxWrongCodes, moves the login to
//     StatusLocked (Claim then returns ErrLocked once and removes the
//     row). Then it mints a device token, creates a devices.Device row,
//     and calls MarkReady(handshake_id, user_ulid, device_ulid,
//     plaintext_token): StatusPending -> StatusReady. Deny calls Cancel:
//     StatusPending -> StatusCancelled. Both refuse a handshake that is
//     no longer pending, so one handshake mints at most one device.
//     Signing in never approves by itself.
//
//  3. CLI polls POST /api/v1/auth/cli/claim with (handshake_id,
//     code_verifier). The HTTP handler calls Claim, which verifies
//     sha256_hex(verifier) == storedChallenge, transitions to
//     StatusClaimed, deletes the row, and returns (user_ulid,
//     plaintext_token). Subsequent claims return ErrNotFound (the
//     delete is single-use). A cancelled handshake answers ErrCancelled
//     once, then is gone.
//
// The store ships with a janitor job (StartSweep) that, every
// `interval`, expires entries past ExpiresAt. On expiry of a
// StatusReady entry it ALSO deletes the orphan devices.Device row so
// an abandoned login doesn't leak a long-lived token. See Sweep.
package clihandshake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Status is the lifecycle position of a Pending row.
type Status int

const (
	// StatusPending — Begin called, not yet approved or denied in the
	// browser. Claim returns ErrPending (HTTP 425).
	StatusPending Status = iota
	// StatusReady — approved in the browser (MarkReady). Claim accepts a
	// correct verifier and returns the token.
	StatusReady
	// StatusClaimed — terminal state. The row is removed from the
	// store as soon as Claim transitions into it, so this value is
	// only ever briefly observable inside Claim itself.
	StatusClaimed
	// StatusCancelled — denied in the browser (Cancel). The next Claim
	// returns ErrCancelled and removes the row.
	StatusCancelled
	// StatusLocked — MaxWrongCodes wrong codes were typed on the confirm
	// page (CheckCode). Nothing can approve it; the next Claim returns
	// ErrLocked and removes the row.
	StatusLocked
)

// Pending is the per-handshake state the store holds. PlaintextToken is
// populated on MarkReady and cleared on Claim. DeviceULID is stashed by
// MarkReady so the janitor can clean up the orphan devices.Device row
// if the handshake times out before the CLI claims (see Sweep).
// StartedAt and StartIP record the begin request, for the confirm page.
type Pending struct {
	HandshakeID    string
	CodeChallenge  string
	DeviceName     string
	StartedAt      time.Time
	StartIP        string
	UserULID       string
	DeviceULID     string
	PlaintextToken string
	Status         Status
	ExpiresAt      time.Time
	// UserCode is the code gs prints in the terminal (UserCodeLen
	// characters of userCodeAlphabet, shown as XXXX-XXXX). The person
	// approving types it on the confirm page (CheckCode). A row without
	// one, begun before codes existed, can never be approved.
	UserCode string
	// WrongCodes counts the wrong codes typed for this login; at
	// MaxWrongCodes it locks.
	WrongCodes int
	// CodeOptional is set on a login begun by a gs too old to print the
	// code, before a gs that prints it was published; Approve skips
	// CheckCode.
	CodeOptional bool
	// Agent is set on a login that asks for an agent's token
	// (gs login --agent): the device Approve creates is an agent's
	// (devices.Device.Agent).
	Agent bool
}

// BeginOptions are the choices a login is begun with, beside its
// challenge, device name and address.
type BeginOptions struct {
	// CodeOptional marks a login whose approval needs no code
	// (Pending.CodeOptional).
	CodeOptional bool
	// Agent asks for an agent's token (Pending.Agent).
	Agent bool
}

// Errors returned by Begin and Claim. The HTTP layer maps them to the
// spec's 425 / 401 / 404 status codes (and 503 for ErrStoreFull).
var (
	// ErrPending — Begin succeeded but MarkReady has not been called
	// yet. HTTP: 425 Too Early.
	ErrPending = errors.New("clihandshake: pending")
	// ErrProofMismatch — sha256_hex(verifier) != stored challenge. The
	// row is deleted to block brute force. HTTP: 401.
	ErrProofMismatch = errors.New("clihandshake: proof mismatch")
	// ErrNotFound — handshake_id never existed, was expired by the
	// janitor, or has already been claimed. HTTP: 404.
	ErrNotFound = errors.New("clihandshake: not found")
	// ErrStoreFull — the store already holds MaxPending in-flight
	// handshakes. Begin refuses new rows rather than evicting old ones:
	// /auth/cli/begin is unauthenticated, so eviction would let a flood
	// cancel legitimate in-progress logins. HTTP: 503 + Retry-After.
	ErrStoreFull = errors.New("clihandshake: store full")
	// ErrNotPending — MarkReady or Cancel on a handshake that was already
	// approved or denied. One handshake mints at most one device.
	ErrNotPending = errors.New("clihandshake: already approved or denied")
	// ErrCancelled — the login was denied in the browser. Claim returns it
	// once and removes the row. HTTP: 410.
	ErrCancelled = errors.New("clihandshake: cancelled")
	// ErrStoreUnavailable — the store could not answer (a shared store's
	// database did not). Nothing changed for certain, so the caller
	// retries: Begin answers 503, Claim 425 so gs keeps polling.
	ErrStoreUnavailable = errors.New("clihandshake: store unavailable")
	// ErrWrongCode — the code typed on the confirm page is not the
	// login's. It counts toward MaxWrongCodes.
	ErrWrongCode = errors.New("clihandshake: wrong code")
	// ErrLocked — MaxWrongCodes wrong codes locked the login. CheckCode
	// returns it for the wrong code that locks it; Claim returns it once
	// and removes the row. HTTP: 410.
	ErrLocked = errors.New("clihandshake: too many wrong codes")
)

// storeErr wraps a store failure as ErrStoreUnavailable.
func storeErr(err error) error {
	return fmt.Errorf("%w: %w", ErrStoreUnavailable, err)
}

// TTL is the lifetime of a Pending row. The spec pins 10 minutes; this
// is also the upper bound on how long `gs login` will poll. Exported as
// a package-level constant so handler tests can reference it.
const TTL = 10 * time.Minute

// MaxPending bounds the store globally (#135). Begin is public,
// so without a cap a request flood grows the map for the life of the
// process. Rows are one-shot and expire after TTL (10 minutes). At 512
// about a hundred addresses could fill it and lock everyone out of gs
// login; at 50,000, with MaxPendingPerIP, it takes 10,000. Begin bounds
// the code challenge (128) and the device name (MaxDeviceNameLen), so a
// row is at most about 1 KB and a full store at most about 50 MB.
const MaxPending = 50_000

// MaxPendingPerIP caps the pending handshakes one address may hold, so a
// single client cannot fill MaxPending and lock everyone else out of gs
// login. Begin's rate limit alone (a burst of 10, then one every 6
// seconds) lets one address hold about 110 rows over a 10-minute TTL, so
// a few addresses could fill the store; with this cap it takes 10,000.
// Five covers what one address really does: a person
// retrying a login or signing in two profiles, or a few people behind one
// office NAT. Past the cap the address's oldest pending handshake gives
// way (only pending ones count; an approved one holds a device), so the
// newest login from that address always works and no other address is
// affected.
const MaxPendingPerIP = 5

// The code challenge's bounds: RFC 7636's code verifier alphabet and
// length (43 to 128 characters). gs sends sha256_hex(verifier), 64 hex
// characters, which fits.
const (
	minChallengeLen = 43
	maxChallengeLen = 128
)

// MaxDeviceNameLen bounds the self-reported device name. gs sends the
// hostname (or --device-name), and gsadmin the hostname plus "-gsadmin";
// both are far shorter. With the challenge's bound, every field of a row
// is bounded, so a full store is bounded too.
const MaxDeviceNameLen = 128

// validChallenge reports whether c fits RFC 7636's code verifier rules.
func validChallenge(c string) bool {
	if len(c) < minChallengeLen || len(c) > maxChallengeLen {
		return false
	}
	for i := 0; i < len(c); i++ {
		switch b := c[i]; {
		case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z', b >= '0' && b <= '9',
			b == '-', b == '.', b == '_', b == '~':
		default:
			return false
		}
	}
	return true
}

// Store is the handshake state machine. Rows live in a ttlstore, in memory
// or shared by every server (NewSharedStore); every transition is one
// atomic store operation.
type Store struct {
	now   func() time.Time
	items ttlstore.Store[Pending]
	// evicted counts pending handshakes MaxPendingPerIP removed.
	evicted atomic.Uint64
}

// NewStore returns an empty in-memory Store. The devices.Store is
// consulted ONLY when an expired row is reclaimed (to delete the orphan
// device of a StatusReady row); HTTP-handler-driven Begin/MarkReady/Claim
// never touch it.
func NewStore(now func() time.Time, devs devices.Store) *Store {
	s := &Store{now: now}
	s.items = ttlstore.NewMemory(now, s.options(devs))
	return s
}

// SharedStoreName names the shared store of handshakes.
const SharedStoreName = "cli_handshakes"

// NewSharedStore returns a Store shared by every server on pg: gs login
// may begin on one server, be approved on another and claimed on a
// third. pg's cluster job sweeps it, deleting an expired approved
// handshake's device as Sweep does.
func NewSharedStore(pg *ttlstore.Postgres, now func() time.Time, devs devices.Store) *Store {
	s := &Store{now: now}
	s.items = ttlstore.NewShared(pg, SharedStoreName, now, s.options(devs))
	return s
}

// options are the store's caps and its expiry cleanup, the same in memory
// and shared.
func (s *Store) options(devs devices.Store) ttlstore.Options[Pending] {
	return ttlstore.Options[Pending]{
		// At the cap Begin reclaims expired rows before refusing, so
		// recovery tracks TTL expiry rather than the janitor's sweep
		// cadence.
		MaxKeys: MaxPending,
		// Per-address cap on pending handshakes (MaxPendingPerIP).
		Group:       pendingGroup,
		MaxPerGroup: MaxPendingPerIP,
		// Deleting an expired Ready row's device is a security
		// property (an unclaimed device is a live credential). Memory
		// calls OnExpire from whichever call finds the row expired; a
		// shared store only from its sweep, which reports every expired
		// row at least once before deleting it. The cleanup is no
		// request's work, so it runs on its own context.
		OnExpire: func(id string, p Pending) { deleteOrphanDevice(context.Background(), devs, id, p) },
		// Only pending rows are grouped, so no device is evicted.
		OnGroupEvict: func(string, Pending) { s.evicted.Add(1) },
	}
}

// Evicted reports how many pending handshakes MaxPendingPerIP has removed.
// Exposed in server_health as part of signin_evicted_total.
func (s *Store) Evicted() uint64 { return s.evicted.Load() }

// pendingGroup groups pending handshakes by the address that began them,
// an IPv6 address by its /64 (clientip.Key), for MaxPendingPerIP. Any
// other row (approved, cancelled, or begun from an unknown address) is a
// group of its own, so it neither counts toward an address's cap nor gets
// evicted by it.
func pendingGroup(p Pending) string {
	if p.Status != StatusPending || p.StartIP == "" {
		return "row:" + p.HandshakeID
	}
	return "ip:" + clientip.Key(p.StartIP)
}

// Begin mints a fresh handshake_id (ULID) and user code, stores
// Pending{Status: StatusPending, ExpiresAt: now+TTL}, and returns the
// handshake_id and the user code (XXXX-XXXX) for gs to print. startIP is
// the begin request's client IP ("" when unknown), shown on the confirm
// page. opts carries whether the approval needs no code and whether the
// token is an agent's (BeginOptions). When startIP already holds MaxPendingPerIP
// pending handshakes, the oldest of them is dropped. Returns an error on
// empty inputs, and ErrStoreFull when MaxPending rows are already in
// flight (recovers as rows are claimed or expire).
func (s *Store) Begin(ctx context.Context, codeChallenge, deviceName, startIP string, opts BeginOptions) (string, string, error) {
	if strings.TrimSpace(codeChallenge) == "" {
		return "", "", fmt.Errorf("code_challenge is required")
	}
	if !validChallenge(codeChallenge) {
		return "", "", fmt.Errorf("code_challenge must be %d to %d characters of A-Z, a-z, 0-9, '-', '.', '_' and '~'",
			minChallengeLen, maxChallengeLen)
	}
	if strings.TrimSpace(deviceName) == "" {
		return "", "", fmt.Errorf("device_name is required")
	}
	if len(deviceName) > MaxDeviceNameLen {
		return "", "", fmt.Errorf("device_name is over %d bytes", MaxDeviceNameLen)
	}
	id, err := ulid.New()
	if err != nil {
		return "", "", fmt.Errorf("mint handshake ulid: %w", err)
	}
	code, err := newUserCode()
	if err != nil {
		return "", "", fmt.Errorf("mint user code: %w", err)
	}
	now := s.now()
	p := Pending{
		UserCode:      code,
		HandshakeID:   id,
		CodeChallenge: codeChallenge,
		DeviceName:    deviceName,
		StartedAt:     now,
		StartIP:       startIP,
		Status:        StatusPending,
		ExpiresAt:     now.Add(TTL),
		CodeOptional:  opts.CodeOptional,
		Agent:         opts.Agent,
	}
	if err := s.items.Put(ctx, id, p, p.ExpiresAt); err != nil {
		if errors.Is(err, ttlstore.ErrFull) {
			return "", "", ErrStoreFull
		}
		return "", "", storeErr(err)
	}
	return id, p.UserCode, nil
}

// peek is a test-only accessor that returns a copy of the live Pending
// row without removing it. Not exported; tests in the same package use it
// to assert post-Begin / pre-Claim state.
func (s *Store) peek(id string) (Pending, bool) {
	p, ok, err := s.items.Get(context.Background(), id)
	if err != nil {
		panic(err)
	}
	return p, ok
}

// Lookup returns the live handshake under handshakeID, for the confirm
// page and the approve step: its status, device name, and when and from
// where it started. PlaintextToken is always cleared; only Claim hands
// the token out. ok is false when the row is unknown, expired, or
// claimed, and err set when the store cannot say.
func (s *Store) Lookup(ctx context.Context, handshakeID string) (Pending, bool, error) {
	p, ok, err := s.items.Get(ctx, handshakeID)
	if err != nil {
		return Pending{}, false, storeErr(err)
	}
	if !ok {
		return Pending{}, false, nil
	}
	// The page asks for the code; it must never be able to show it.
	p.PlaintextToken = ""
	p.UserCode = ""
	return p, true, nil
}

// hashVerifier returns sha256_hex(verifier). Exported as a private
// helper so Claim and tests use the same canonical form.
func hashVerifier(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return hex.EncodeToString(sum[:])
}

// MarkReady transitions a Pending row to StatusReady and records the
// minted device + token. Called when the signed-in person approves the
// login on the confirm page. Returns ErrNotFound if the handshake_id is
// unknown or expired, and ErrNotPending if it was already approved or
// denied (the row is left as it was).
func (s *Store) MarkReady(ctx context.Context, handshakeID, userULID, deviceULID, plaintextToken string) error {
	var err error
	uerr := s.items.Update(ctx, handshakeID, func(p Pending, ok bool) (Pending, time.Time, bool) {
		if !ok {
			err = ErrNotFound
			return p, time.Time{}, false
		}
		if p.Status != StatusPending {
			err = ErrNotPending
			return p, p.ExpiresAt, true
		}
		err = nil
		p.Status = StatusReady
		p.UserULID = userULID
		p.DeviceULID = deviceULID
		p.PlaintextToken = plaintextToken
		return p, p.ExpiresAt, true
	})
	if uerr != nil {
		return storeErr(uerr)
	}
	return err
}

// Cancel transitions a Pending row to StatusCancelled: the person denied
// the login on the confirm page. The row stays until the CLI's next Claim
// (which returns ErrCancelled) or expiry. Returns ErrNotFound if the
// handshake_id is unknown or expired, and ErrNotPending if it was already
// approved or denied.
func (s *Store) Cancel(ctx context.Context, handshakeID string) error {
	var err error
	uerr := s.items.Update(ctx, handshakeID, func(p Pending, ok bool) (Pending, time.Time, bool) {
		if !ok {
			err = ErrNotFound
			return p, time.Time{}, false
		}
		if p.Status != StatusPending {
			err = ErrNotPending
			return p, p.ExpiresAt, true
		}
		err = nil
		p.Status = StatusCancelled
		return p, p.ExpiresAt, true
	})
	if uerr != nil {
		return storeErr(uerr)
	}
	return err
}

// Claim verifies code_verifier against the stored challenge and returns
// (userULID, plaintextToken) on success. Single-use: a successful Claim
// removes the row from the store. A wrong verifier ALSO removes the row
// (block brute force per the spec's failure table). A Claim before
// MarkReady returns ErrPending and leaves the row in place so the CLI
// can keep polling. A Claim after Cancel returns ErrCancelled and removes
// the row, so the CLI stops polling.
func (s *Store) Claim(ctx context.Context, handshakeID, codeVerifier string) (string, string, error) {
	var user, tok string
	var err error
	uerr := s.items.Update(ctx, handshakeID, func(p Pending, ok bool) (Pending, time.Time, bool) {
		user, tok = "", ""
		switch {
		case !ok:
			err = ErrNotFound
			return p, time.Time{}, false
		case p.Status == StatusPending:
			err = ErrPending
			return p, p.ExpiresAt, true
		case p.Status == StatusCancelled:
			err = ErrCancelled
			return p, time.Time{}, false
		case p.Status == StatusLocked:
			err = ErrLocked
			return p, time.Time{}, false
		case hashVerifier(codeVerifier) != p.CodeChallenge:
			// StatusReady with a wrong verifier: delete the row
			// (brute-force guard).
			err = ErrProofMismatch
			return p, time.Time{}, false
		}
		// Success: capture, then delete (single-use).
		user, tok, err = p.UserULID, p.PlaintextToken, nil
		return p, time.Time{}, false
	})
	if uerr != nil {
		return "", "", storeErr(uerr)
	}
	if err != nil {
		return "", "", err
	}
	return user, tok, nil
}

// CheckCode checks the code the person typed on the confirm page against
// the login's user code, before an approval mints anything. Case, spaces
// and hyphens do not matter. A wrong code counts against the login, and
// the MaxWrongCodes-th locks it (ErrLocked): nothing can approve it after
// that, and gs's next claim learns it. Returns ErrWrongCode for a wrong
// code, ErrNotFound for an unknown or expired login, and ErrNotPending
// for one already approved, denied or locked.
func (s *Store) CheckCode(ctx context.Context, handshakeID, typed string) error {
	var err error
	uerr := s.items.Update(ctx, handshakeID, func(p Pending, ok bool) (Pending, time.Time, bool) {
		switch {
		case !ok:
			err = ErrNotFound
			return p, time.Time{}, false
		case p.Status != StatusPending:
			err = ErrNotPending
			return p, p.ExpiresAt, true
		case codeMatches(p.UserCode, typed):
			err = nil
			return p, p.ExpiresAt, true
		}
		p.WrongCodes++
		err = ErrWrongCode
		if p.WrongCodes >= MaxWrongCodes {
			p.Status = StatusLocked
			err = ErrLocked
		}
		return p, p.ExpiresAt, true
	})
	if uerr != nil {
		return storeErr(uerr)
	}
	return err
}

// Sweep removes every Pending row whose ExpiresAt is <= now. For
// expired StatusReady rows the orphan devices.Device is also deleted
// (the user never claimed the token; leaving it would be an
// unauthorized long-lived credential). Safe to call from multiple
// goroutines.
func (s *Store) Sweep(ctx context.Context) error {
	return s.items.Sweep(ctx)
}

// deleteOrphanDevice runs for every expired row the store reclaims, from
// Sweep, from Begin's at-capacity reclaim, or from a Claim or MarkReady
// that finds the row expired. A StatusReady row's device was minted for a
// token nobody claimed, so it is deleted.
func deleteOrphanDevice(ctx context.Context, devs devices.Store, id string, p Pending) {
	if p.Status != StatusReady || p.DeviceULID == "" || devs == nil {
		return
	}
	if err := devs.Delete(ctx, p.DeviceULID); err != nil {
		log.WarnContext(ctx,
			"clihandshake sweep: orphan device delete failed",
			"handshake_id", id, "device_ulid", p.DeviceULID, "err", err)
	}
}

// Len reports the number of pending handshakes. Exposed as the
// cli_handshake_pending admin metric.
func (s *Store) Len(ctx context.Context) (int, error) {
	return s.items.Len(ctx)
}

// StartSweep starts a job on r that calls Sweep every interval until ctx
// is done. Mirrors githuboauth.PendingStore.StartSweep: it is per-server,
// like the in-memory store it sweeps; a shared store is swept by its
// backend's cluster job, so it starts none. The serve graft node starts it;
// tests use Sweep directly.
func (s *Store) StartSweep(ctx context.Context, r jobs.Runner, interval time.Duration) {
	// A shared store is swept by its backend's cluster job.
	if ttlstore.SweptByCluster(s.items) {
		return
	}
	r.Start(ctx, jobs.Job{
		Name:     "cli-handshake-sweep",
		Scope:    jobs.PerServer,
		Interval: interval,
		Run: func(ctx context.Context) {
			if err := s.Sweep(ctx); err != nil {
				log.WarnContext(ctx, "cli handshake sweep", "err", err)
			}
		},
	})
}
