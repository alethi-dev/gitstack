// Package passkeys is GitStack's WebAuthn relying party: the passkey
// ceremonies (register, sign in, re-authenticate) over
// github.com/go-webauthn/webauthn, with GitStack's choices fixed in one
// place (docs/design/2026-11-01-sign-in.md, "Passkeys").
//
// The relying party comes only from the server's public URL: the RP ID is
// its host without the port, and the one allowed origin is exactly its
// origin. A request's Host header is never read, so a request cannot pick
// the relying party it is checked against. Passkeys need a secure context on
// a domain, so a public URL on an IP address, or on plain http anywhere but
// localhost, has no relying party (Check says why).
//
// Ceremony state lives in memory, in capped ttlstores, under a random key
// the caller hands the browser (a cookie); a key finishes at most one
// ceremony. Anonymous sign-ins and account ceremonies (adding a passkey,
// re-authenticating) are kept apart, so a flood of anonymous sign-ins can
// never fill the store a signed-in user needs; each side is also capped per
// client or per account. The package stores no credential: the caller
// keeps the credential Encode returns and passes the user's credentials
// back in an Account.
package passkeys

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

// CeremonyTTL is how long a begun ceremony may take to finish. The browser
// is given the same timeout as a hint; the ceremony store's clock alone
// decides expiry.
const CeremonyTTL = 5 * time.Minute

// The ceremony stores' caps. A full store refuses new ceremonies rather
// than evicting, so a flood cannot cancel ceremonies already begun; a
// client or account over its own cap loses its oldest ceremony instead.
//
// An entry is about 460 bytes, so a full anonymous store is about 23 MB.
// With 8 live sign-ins per client key (an IP, or an IPv6 /64), filling it
// takes 6,250 client keys within CeremonyTTL; anything less leaves room
// for everyone else. The account store is for signed-in users: a passkey
// signup has no account yet, so it begins its registration under the
// client's sign-in budget (BeginSignup) rather than here, or a flood of
// pending signups could fill it. A signup's entry also keeps the account
// it is for: its 16-byte id and the handle, at most 39 bytes, so the
// bound above stays about 23 MB.
const (
	MaxSignInCeremonies     = 50_000
	MaxSignInsPerClient     = 8
	MaxAccountCeremonies    = 10_000
	MaxCeremoniesPerAccount = 4
)

// maxResponseBytes bounds a browser's ceremony response. Real ones are a
// few KiB; the bound keeps a hostile body from being parsed at all.
const maxResponseBytes = 64 << 10

// Why a server has no relying party (Check, New).
var (
	// ErrNoPublicURL: GITSTACK_PUBLIC_URL is unset, so there is no origin to
	// bind passkeys to.
	ErrNoPublicURL = errors.New("passkeys: no public URL")
	// ErrIPHost: the public URL's host is an IP address, and an RP ID must
	// be a domain.
	ErrIPHost = errors.New("passkeys: public URL host is an IP address")
	// ErrInsecureOrigin: the public URL is not https, and its host is not
	// localhost, so browsers give it no WebAuthn.
	ErrInsecureOrigin = errors.New("passkeys: public URL is not https")
	// ErrNonASCIIHost: the public URL's host is not ASCII. Browsers use
	// the punycode form as the origin, so configure that form.
	ErrNonASCIIHost = errors.New("passkeys: public URL host is not ASCII (use its punycode form)")
)

// Ceremony refusals.
var (
	// ErrCeremonyUnknown: the key names no live ceremony of the kind asked
	// for (never begun, already finished, or expired). Maps to
	// passkey_failed.
	ErrCeremonyUnknown = errors.New("passkeys: ceremony unknown or expired")
	// ErrWrongUser: the ceremony was begun for another account than the
	// one finishing it.
	ErrWrongUser = errors.New("passkeys: ceremony belongs to another account")
	// ErrVerify: the browser's response did not verify (origin, RP ID,
	// challenge, user verification, signature, or a malformed body).
	// Maps to passkey_failed.
	ErrVerify = errors.New("passkeys: response did not verify")
	// ErrUnknownCredential: a sign-in used a credential no account holds.
	ErrUnknownCredential = errors.New("passkeys: credential not recognized")
	// ErrCloneWarning: the credential's signature counter went backwards,
	// so two copies of its key may be in use. The sign-in is refused, and
	// this locks that passkey out for good: the stored counter is not
	// advanced on a refusal, so every later sign-in with it refuses the
	// same way. FinishSignIn and FinishReauth return the account and the
	// credential with it (Authenticator.CloneWarning set), so the caller
	// can store the lock (Locked), name the passkey, and let the user
	// remove it after signing in another way. Its code is passkey_locked.
	ErrCloneWarning = errors.New("passkeys: signature counter went backwards")
	// ErrBusy: the store this ceremony belongs to is full.
	ErrBusy = errors.New("passkeys: too many ceremonies in progress")
	// ErrStoreUnavailable: the ceremony store could not answer (a shared
	// store's database did not). The person retries.
	ErrStoreUnavailable = errors.New("passkeys: ceremony store unavailable")
)

// RelyingParty runs the ceremonies for one public URL.
type RelyingParty struct {
	id     string
	origin string
	wa     *webauthn.WebAuthn
	// signIns holds anonymous sign-ins, grouped by client key; accounts
	// holds registrations and re-authentications, grouped by account.
	signIns  ttlstore.Store[ceremony]
	accounts ttlstore.Store[ceremony]
	now      func() time.Time
	// evicted counts the ceremonies a client's or an account's cap
	// cancelled (Evicted).
	evicted atomic.Uint64
}

// ceremonyKind keeps a key begun for one ceremony from finishing another.
type ceremonyKind int

const (
	kindRegister ceremonyKind = iota + 1
	kindSignIn
	kindReauth
	// kindSignup registers the first passkey of an account that does not
	// exist yet. It lives in the sign-in store, under the client's key.
	kindSignup
)

type ceremony struct {
	kind ceremonyKind
	// group is the client key (sign-in, signup) or the account (the
	// others) the per-group cap counts against.
	group   string
	session webauthn.SessionData
	// account is a signup's new account (no credentials), which
	// FinishSignup hands back.
	account Account
}

// ceremonyJSON is a ceremony as a shared store keeps it.
type ceremonyJSON struct {
	Kind    ceremonyKind         `json:"kind"`
	Group   string               `json:"group"`
	Session webauthn.SessionData `json:"session"`
	Account Account              `json:"account"`
}

// MarshalJSON encodes the ceremony for a shared store.
func (c ceremony) MarshalJSON() ([]byte, error) {
	return json.Marshal(ceremonyJSON{Kind: c.kind, Group: c.group, Session: c.session, Account: c.account})
}

// UnmarshalJSON decodes what MarshalJSON wrote.
func (c *ceremony) UnmarshalJSON(b []byte) error {
	var w ceremonyJSON
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*c = ceremony{kind: w.Kind, group: w.Group, session: w.Session, account: w.Account}
	return nil
}

// Check reports whether a server at publicURL can offer passkeys: nil, or
// ErrNoPublicURL, ErrIPHost, ErrInsecureOrigin or ErrNonASCIIHost (or a
// parse error).
func Check(publicURL string) error {
	_, _, err := relyingParty(publicURL)
	return err
}

// relyingParty derives the RP ID and the origin from publicURL.
func relyingParty(publicURL string) (id, origin string, err error) {
	if strings.TrimSpace(publicURL) == "" {
		return "", "", ErrNoPublicURL
	}
	u, err := url.Parse(publicURL)
	if err != nil {
		return "", "", fmt.Errorf("passkeys: public URL: %w", err)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || u.User != nil {
		return "", "", fmt.Errorf("passkeys: public URL %q has no plain host", publicURL)
	}
	if net.ParseIP(host) != nil {
		return "", "", ErrIPHost
	}
	for i := 0; i < len(host); i++ {
		if host[i] >= utf8.RuneSelf {
			return "", "", ErrNonASCIIHost
		}
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && host == "localhost":
	default:
		return "", "", ErrInsecureOrigin
	}
	// The origin as a browser serializes it: a scheme's default port is
	// left out.
	origin = u.Scheme + "://" + host
	if p := u.Port(); p != "" && !(u.Scheme == "https" && p == "443") && !(u.Scheme == "http" && p == "80") {
		origin += ":" + p
	}
	return host, origin, nil
}

// New returns the relying party for publicURL, named displayName in the
// browser's passkey prompts, with its ceremonies in this process's memory.
// now is the ceremony stores' clock; nil is time.Now.
func New(publicURL, displayName string, now func() time.Time) (*RelyingParty, error) {
	return newRelyingParty(publicURL, displayName, now, nil)
}

// The shared ceremony stores' names.
const (
	SharedSignInsName  = "passkey_sign_ins"
	SharedAccountsName = "passkey_accounts"
)

// NewShared is New with the ceremonies shared by every server on pg, so a
// ceremony begun on one server finishes on another.
func NewShared(pg *ttlstore.Postgres, publicURL, displayName string, now func() time.Time) (*RelyingParty, error) {
	return newRelyingParty(publicURL, displayName, now, pg)
}

func newRelyingParty(publicURL, displayName string, now func() time.Time, pg *ttlstore.Postgres) (*RelyingParty, error) {
	id, origin, err := relyingParty(publicURL)
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          id,
		RPDisplayName: displayName,
		RPOrigins:     []string{origin},
		// No attestation: GitStack does not restrict authenticator
		// models, and asking would only prompt the user to share one.
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			// Discoverable credentials: sign-in needs no handle, and
			// the browser's autofill can offer the passkey.
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(),
			// A passkey is the only factor, so the authenticator must
			// verify the person (PIN or biometric), not just presence.
			UserVerification: protocol.VerificationRequired,
		},
		// The timeout is the browser's hint only. Expiry is the ceremony
		// store's, on its clock; the library's own check (Enforce) would
		// read the wall clock beside it.
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Timeout: CeremonyTTL, TimeoutUVD: CeremonyTTL},
			Registration: webauthn.TimeoutConfig{Timeout: CeremonyTTL, TimeoutUVD: CeremonyTTL},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("passkeys: relying party: %w", err)
	}
	group := func(c ceremony) string { return c.group }
	rp := &RelyingParty{id: id, origin: origin, wa: wa, now: now}
	evict := func(string, ceremony) { rp.evicted.Add(1) }
	signIns := ttlstore.Options[ceremony]{
		MaxKeys: MaxSignInCeremonies, Group: group, MaxPerGroup: MaxSignInsPerClient, OnGroupEvict: evict,
	}
	accounts := ttlstore.Options[ceremony]{
		MaxKeys: MaxAccountCeremonies, Group: group, MaxPerGroup: MaxCeremoniesPerAccount, OnGroupEvict: evict,
	}
	if pg != nil {
		rp.signIns = ttlstore.NewShared(pg, SharedSignInsName, now, signIns)
		rp.accounts = ttlstore.NewShared(pg, SharedAccountsName, now, accounts)
	} else {
		rp.signIns = ttlstore.NewMemory(now, signIns)
		rp.accounts = ttlstore.NewMemory(now, accounts)
	}
	return rp, nil
}

// SweptByCluster reports whether the ceremony stores are shared, so their
// backend's cluster job sweeps them and no per-server job is needed.
func (rp *RelyingParty) SweptByCluster() bool { return ttlstore.SweptByCluster(rp.signIns) }

// Evicted is how many ceremonies a client's or an account's cap has
// cancelled since start: server_health's signin_evicted_total counts them
// with the other sign-in stores'.
func (rp *RelyingParty) Evicted() uint64 { return rp.evicted.Load() }

// ID is the RP ID: the public URL's host. Identities store it as their
// provider, so a passkey made for another host (the public URL changed) is
// recognizably stale (Usable).
func (rp *RelyingParty) ID() string { return rp.id }

// Origin is the one origin a ceremony may come from.
func (rp *RelyingParty) Origin() string { return rp.origin }

// Usable reports whether a passkey stored with provider (the RP ID it was
// made for) can sign in here.
func (rp *RelyingParty) Usable(provider string) bool { return provider == rp.id }

// Locked reports whether a stored credential is locked out: a sign-in
// with it once saw its signature counter go backwards (ErrCloneWarning).
func Locked(c webauthn.Credential) bool { return c.Authenticator.CloneWarning }

// Account is a GitStack user as the ceremonies see them. It implements
// webauthn.User.
type Account struct {
	// ID is the WebAuthn user handle: the user's ULID as its 16 bytes
	// (UserID). The authenticator stores it and returns it at sign-in.
	ID []byte
	// Name is the handle, DisplayName the display name; both only label
	// the passkey in the browser's and the authenticator's lists.
	Name        string
	DisplayName string
	// Credentials are the user's passkeys for this relying party.
	Credentials []webauthn.Credential
}

// WebAuthnID implements webauthn.User.
func (a Account) WebAuthnID() []byte { return a.ID }

// WebAuthnName implements webauthn.User.
func (a Account) WebAuthnName() string { return a.Name }

// WebAuthnDisplayName implements webauthn.User.
func (a Account) WebAuthnDisplayName() string {
	if a.DisplayName == "" {
		return a.Name
	}
	return a.DisplayName
}

// WebAuthnCredentials implements webauthn.User.
func (a Account) WebAuthnCredentials() []webauthn.Credential { return a.Credentials }

// UserID is the WebAuthn user handle for a user ULID: its 16 bytes.
func UserID(userULID string) ([]byte, error) {
	id, err := ulid.ParseStrict(userULID)
	if err != nil {
		return nil, fmt.Errorf("passkeys: user ulid: %w", err)
	}
	return id.Bytes(), nil
}

// UserULID is the user ULID a WebAuthn user handle carries.
func UserULID(userID []byte) (string, error) {
	var id ulid.ULID
	if err := id.UnmarshalBinary(userID); err != nil {
		return "", fmt.Errorf("passkeys: user handle: %w", err)
	}
	return id.String(), nil
}

// Subject is how an identity row names a credential: its id, base64url.
func Subject(credentialID []byte) string {
	return base64.RawURLEncoding.EncodeToString(credentialID)
}

// Encode serializes a credential for storage (identities.credential).
func Encode(c webauthn.Credential) (string, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("passkeys: encode credential: %w", err)
	}
	return string(b), nil
}

// Decode reads a credential Encode wrote.
func Decode(s string) (webauthn.Credential, error) {
	var c webauthn.Credential
	if err := json.Unmarshal([]byte(s), &c); err != nil {
		return webauthn.Credential{}, fmt.Errorf("passkeys: decode credential: %w", err)
	}
	if len(c.ID) == 0 || len(c.PublicKey) == 0 {
		return webauthn.Credential{}, errors.New("passkeys: decode credential: no id or public key")
	}
	return c, nil
}

// BeginRegistration starts adding a passkey to acct: the options for the
// browser's navigator.credentials.create, and the ceremony's key. The
// options exclude acct's existing credentials, so an authenticator that
// already holds one for this account says so instead of making another.
func (rp *RelyingParty) BeginRegistration(ctx context.Context, acct Account) (*protocol.CredentialCreation, string, error) {
	exclude := make([]protocol.CredentialDescriptor, 0, len(acct.Credentials))
	for _, c := range acct.Credentials {
		exclude = append(exclude, c.Descriptor())
	}
	opts, session, err := rp.wa.BeginRegistration(acct, webauthn.WithExclusions(exclude))
	if err != nil {
		return nil, "", fmt.Errorf("passkeys: begin registration: %w", err)
	}
	key, err := rp.put(ctx, kindRegister, string(acct.ID), *session)
	if err != nil {
		return nil, "", err
	}
	return opts, key, nil
}

// FinishRegistration verifies the browser's response to the ceremony under
// key and returns the new credential. acct must be the account the
// ceremony was begun for (ErrWrongUser otherwise). The caller stores the
// credential, refusing a credential id another identity already holds.
func (rp *RelyingParty) FinishRegistration(ctx context.Context, key string, acct Account, response io.Reader) (*webauthn.Credential, error) {
	c, ok, err := rp.take(ctx, key, kindRegister)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrCeremonyUnknown
	}
	if !bytes.Equal(c.session.UserID, acct.ID) {
		return nil, ErrWrongUser
	}
	parsed, err := protocol.ParseCredentialCreationResponseBody(io.LimitReader(response, maxResponseBytes))
	if err != nil {
		return nil, verifyErr(err)
	}
	cred, err := rp.wa.CreateCredential(acct, c.session, parsed)
	if err != nil {
		return nil, verifyErr(err)
	}
	return cred, nil
}

// BeginSignup starts registering the first passkey of acct, an account
// that does not exist yet (a signup): acct carries the new user's id and
// handle, and no credentials. Like a sign-in, it counts against clientKey's
// budget in the anonymous store, so pending signups can never fill the
// store signed-in users add passkeys from.
func (rp *RelyingParty) BeginSignup(ctx context.Context, acct Account, clientKey string) (*protocol.CredentialCreation, string, error) {
	if clientKey == "" {
		return nil, "", errors.New("passkeys: signup needs a client key")
	}
	if len(acct.Credentials) != 0 {
		return nil, "", errors.New("passkeys: a signup's account has no passkeys yet")
	}
	opts, session, err := rp.wa.BeginRegistration(acct)
	if err != nil {
		return nil, "", fmt.Errorf("passkeys: begin signup: %w", err)
	}
	key, err := rp.putCeremony(ctx, ceremony{kind: kindSignup, group: clientKey, session: *session, account: acct})
	if err != nil {
		return nil, "", err
	}
	return opts, key, nil
}

// FinishSignup verifies the browser's response to the signup under key and
// returns the account it was begun for and the new credential. The caller
// creates the account with that id and stores the credential.
func (rp *RelyingParty) FinishSignup(ctx context.Context, key string, response io.Reader) (Account, *webauthn.Credential, error) {
	c, ok, err := rp.take(ctx, key, kindSignup)
	if err != nil {
		return Account{}, nil, err
	}
	if !ok {
		return Account{}, nil, ErrCeremonyUnknown
	}
	parsed, err := protocol.ParseCredentialCreationResponseBody(io.LimitReader(response, maxResponseBytes))
	if err != nil {
		return Account{}, nil, verifyErr(err)
	}
	cred, err := rp.wa.CreateCredential(c.account, c.session, parsed)
	if err != nil {
		return Account{}, nil, verifyErr(err)
	}
	return c.account, cred, nil
}

// BeginSignIn starts a sign-in with a discoverable credential: no account
// is named, the authenticator offers whichever passkeys it holds for this
// relying party. clientKey is who is asking (the client IP's key,
// clientip.Key): one client holds at most MaxSignInsPerClient sign-ins,
// and a new one past that cancels its oldest.
func (rp *RelyingParty) BeginSignIn(ctx context.Context, clientKey string) (*protocol.CredentialAssertion, string, error) {
	if clientKey == "" {
		return nil, "", errors.New("passkeys: sign-in needs a client key")
	}
	opts, session, err := rp.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, "", fmt.Errorf("passkeys: begin sign-in: %w", err)
	}
	key, err := rp.put(ctx, kindSignIn, clientKey, *session)
	if err != nil {
		return nil, "", err
	}
	return opts, key, nil
}

// Lookup finds the account holding a credential, from the credential id
// and the user handle the authenticator returned. It returns
// ErrUnknownCredential when no account holds it, and the account with all
// its credentials for this relying party when one does.
type Lookup func(credentialID, userID []byte) (Account, error)

// FinishSignIn verifies the browser's response to the sign-in ceremony
// under key. It returns the account that signed in and the credential as
// it now stands (its signature counter advanced), which the caller stores.
// On ErrCloneWarning it returns them too, the credential marked Locked.
func (rp *RelyingParty) FinishSignIn(ctx context.Context, key string, response io.Reader, lookup Lookup) (Account, *webauthn.Credential, error) {
	c, ok, err := rp.take(ctx, key, kindSignIn)
	if err != nil {
		return Account{}, nil, err
	}
	if !ok {
		return Account{}, nil, ErrCeremonyUnknown
	}
	parsed, err := protocol.ParseCredentialRequestResponseBody(io.LimitReader(response, maxResponseBytes))
	if err != nil {
		return Account{}, nil, verifyErr(err)
	}
	var found Account
	var lookupErr error
	handler := func(rawID, userHandle []byte) (webauthn.User, error) {
		found, lookupErr = lookup(rawID, userHandle)
		if lookupErr != nil {
			return nil, lookupErr
		}
		if !bytes.Equal(found.ID, userHandle) {
			// The lookup found the credential under another account
			// than the one the authenticator names.
			lookupErr = ErrUnknownCredential
			return nil, lookupErr
		}
		return found, nil
	}
	_, cred, err := rp.wa.ValidatePasskeyLogin(handler, c.session, parsed)
	if lookupErr != nil {
		return Account{}, nil, lookupErr
	}
	if err != nil {
		return Account{}, nil, verifyErr(err)
	}
	if cred.Authenticator.CloneWarning {
		return found, cred, ErrCloneWarning
	}
	return found, cred, nil
}

// BeginReauth starts a re-authentication of acct, a signed-in user: only
// acct's own credentials are allowed.
func (rp *RelyingParty) BeginReauth(ctx context.Context, acct Account) (*protocol.CredentialAssertion, string, error) {
	if len(acct.Credentials) == 0 {
		return nil, "", ErrUnknownCredential
	}
	opts, session, err := rp.wa.BeginLogin(acct, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, "", fmt.Errorf("passkeys: begin re-authentication: %w", err)
	}
	key, err := rp.put(ctx, kindReauth, string(acct.ID), *session)
	if err != nil {
		return nil, "", err
	}
	return opts, key, nil
}

// FinishReauth verifies the response to the re-authentication under key.
// acct must be the account it was begun for (ErrWrongUser otherwise), and
// the passkey used must be one of acct's. It returns the credential as it
// now stands, which the caller stores; on ErrCloneWarning too, marked
// Locked.
func (rp *RelyingParty) FinishReauth(ctx context.Context, key string, acct Account, response io.Reader) (*webauthn.Credential, error) {
	c, ok, err := rp.take(ctx, key, kindReauth)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrCeremonyUnknown
	}
	if !bytes.Equal(c.session.UserID, acct.ID) {
		return nil, ErrWrongUser
	}
	parsed, err := protocol.ParseCredentialRequestResponseBody(io.LimitReader(response, maxResponseBytes))
	if err != nil {
		return nil, verifyErr(err)
	}
	cred, err := rp.wa.ValidateLogin(acct, c.session, parsed)
	if err != nil {
		return nil, verifyErr(err)
	}
	if cred.Authenticator.CloneWarning {
		return cred, ErrCloneWarning
	}
	return cred, nil
}

// Cancel drops the ceremony under key, if any.
func (rp *RelyingParty) Cancel(ctx context.Context, key string) error {
	if key == "" {
		return nil
	}
	_, _, err := rp.signIns.Take(ctx, key)
	if err == nil {
		_, _, err = rp.accounts.Take(ctx, key)
	}
	return storeErr(err)
}

// Sweep drops expired ceremonies.
func (rp *RelyingParty) Sweep(ctx context.Context) error {
	return errors.Join(rp.signIns.Sweep(ctx), rp.accounts.Sweep(ctx))
}

// storeErr wraps a ceremony store's failure as ErrStoreUnavailable.
func storeErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrStoreUnavailable, err)
}

// store is the ceremony store a kind lives in.
func (rp *RelyingParty) store(kind ceremonyKind) ttlstore.Store[ceremony] {
	if kind == kindSignIn || kind == kindSignup {
		return rp.signIns
	}
	return rp.accounts
}

func (rp *RelyingParty) put(ctx context.Context, kind ceremonyKind, group string, session webauthn.SessionData) (string, error) {
	return rp.putCeremony(ctx, ceremony{kind: kind, group: group, session: session})
}

func (rp *RelyingParty) putCeremony(ctx context.Context, c ceremony) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("passkeys: ceremony key: %w", err)
	}
	key := base64.RawURLEncoding.EncodeToString(b)
	if err := rp.store(c.kind).Put(ctx, key, c, rp.now().Add(CeremonyTTL)); err != nil {
		if errors.Is(err, ttlstore.ErrFull) {
			return "", ErrBusy
		}
		return "", storeErr(err)
	}
	return key, nil
}

// take removes and returns the live ceremony under key. A ceremony of
// another kind, in either store, is removed too: the key was misused, and
// it finishes nothing. An error (ErrStoreUnavailable) means the store
// could not say.
func (rp *RelyingParty) take(ctx context.Context, key string, kind ceremonyKind) (ceremony, bool, error) {
	if key == "" {
		return ceremony{}, false, nil
	}
	st := rp.store(kind)
	c, ok, err := st.Take(ctx, key)
	if err != nil {
		return ceremony{}, false, storeErr(err)
	}
	if !ok {
		// The key may name a ceremony in the other store; it finishes
		// nothing, so drop it. Only the other store: this one just
		// answered that it holds none.
		other := rp.signIns
		if st == rp.signIns {
			other = rp.accounts
		}
		if _, _, err := other.Take(ctx, key); err != nil {
			return ceremony{}, false, storeErr(err)
		}
		return ceremony{}, false, nil
	}
	if c.kind != kind {
		return ceremony{}, false, nil
	}
	return c, true, nil
}

// verifyErr wraps a library refusal as ErrVerify, keeping the library's
// detail in the message for logs.
func verifyErr(err error) error {
	var perr *protocol.Error
	if errors.As(err, &perr) && perr.DevInfo != "" {
		return fmt.Errorf("%w: %s: %s", ErrVerify, perr.Details, perr.DevInfo)
	}
	return fmt.Errorf("%w: %v", ErrVerify, err)
}
