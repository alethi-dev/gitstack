// Package oidc is GitStack's OpenID Connect relying party: one configured
// provider, the authorization code flow with PKCE, and the ID token checks
// docs/design/2026-11-01-sign-in.md lists under "Generic OIDC client".
//
// github.com/coreos/go-oidc/v3 checks the ID token's signature, its iss and
// its aud. This package adds what go-oidc leaves to the caller: exp, iat
// and nbf with one minute of skew, azp, nonce, auth_time for a
// re-authentication, and the RFC 9207 iss parameter on the authorization
// response. Discovery and the JWKS are fetched here too, so the configured
// issuer and the document's can be compared with a trailing slash ignored,
// every endpoint can be held to HTTPS, and a provider's error body never
// reaches an error message.
//
// Trust: iss and sub are the identity and nothing else is. Names and email
// only prefill a form; nothing here links or matches an account by email.
package oidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"golang.org/x/oauth2"

	"github.com/alethi-dev/gitstack/internal/server/nextpath"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

// CallbackPath is the fixed redirect path: the redirect URI is the public
// URL plus this.
const CallbackPath = "/auth/oidc/callback"

// PendingTTL is how long a begun sign-in may take to come back.
const PendingTTL = 10 * time.Minute

// The pending stores' caps. Anonymous sign-ins and a signed-in user's link
// or re-authentication are kept in separate stores, so a flood of
// anonymous sign-ins can never fill the one a signed-in user needs. A full
// store refuses rather than evicts, so a flood cannot cancel sign-ins
// already begun; a client or user over its own cap loses its oldest
// instead.
//
// An entry is about 500 bytes with a short Next, and at most about 3 KB:
// Begin keeps Start.Next only as nextpath.Safe passes it, at most 2,048
// bytes, and Start.Handle only up to MaxHandle bytes; every other field is
// fixed-size or ours. So a full sign-in store is
// about 10 MB typically and at most about 60 MB. With 8 live sign-ins per
// client key (an IP, or an IPv6 /64), filling it takes 2,500 client keys
// within PendingTTL.
const (
	MaxPendingSignIns   = 20_000
	MaxSignInsPerClient = 8
	MaxPendingForUsers  = 10_000
	MaxPendingPerUser   = 4
)

// MaxHandle is the longest Start.Handle kept: a handle is at most 39
// characters, so anything longer is not one and is dropped.
const MaxHandle = 39

// maxErrorParam bounds how much of a provider's error parameter is kept in
// an error message.
const maxErrorParam = 64

// ClockSkew is the leeway on exp, iat, nbf and auth_time.
const ClockSkew = time.Minute

// ReauthMaxAge is how recent auth_time must be for a re-authentication.
const ReauthMaxAge = 5 * time.Minute

// GoogleIssuer is Google's issuer. Google takes none of the standard ways
// to ask for a fresh sign-in: its prompt values are none, consent and
// select_account (no login), it documents no max_age, and it puts
// auth_time in the ID token only for verified apps that turn on "Session
// age claims" and ask for it. Its docs say it "does not support Google
// Account reauth requests". So a re-authentication through Google is held
// to the bar GitHub's is: a round trip through the account picker that
// comes back as the same account, with no freshness check.
const GoogleIssuer = "https://accounts.google.com"

// freshReauth reports whether a re-authentication through p must carry a
// recent auth_time (every provider but Google; see GoogleIssuer).
func (p *Provider) freshReauth() bool { return p.issuer != GoogleIssuer }

// maxDiscoveryBytes bounds the discovery document and the JWKS.
const maxDiscoveryBytes = 1 << 20

// jwksRefreshEvery bounds how often the package fetches the JWKS: again
// for a key it lacks (a key rotation), and again after a failed fetch. A
// stream of forged key ids, or a provider that is down, cannot make it
// hammer the provider.
const jwksRefreshEvery = 30 * time.Second

// discoveryTimeout bounds each request to the provider when the caller's
// client has no timeout of its own.
const discoveryTimeout = 10 * time.Second

// DefaultScopes is GITSTACK_OIDC_SCOPES unset.
var DefaultScopes = []string{"openid", "email", "profile"}

// asymmetric is the set of ID token algorithms accepted: never none, never
// an HMAC keyed by the client secret.
var asymmetric = []string{
	gooidc.RS256, gooidc.RS384, gooidc.RS512,
	gooidc.ES256, gooidc.ES384, gooidc.ES512,
	gooidc.PS256, gooidc.PS384, gooidc.PS512,
	gooidc.EdDSA,
}

// Configuration and discovery refusals. The settings page reports them;
// none of them carries the provider's response body.
var (
	// ErrConfig: the configuration is incomplete or malformed.
	ErrConfig = errors.New("oidc: invalid configuration")
	// ErrInsecureEndpoint: the issuer or a discovered endpoint is not
	// HTTPS, and its host is not this machine.
	ErrInsecureEndpoint = errors.New("oidc: endpoint is not https")
	// ErrIssuerMismatch: the discovery document names another issuer
	// than the configured one.
	ErrIssuerMismatch = errors.New("oidc: discovery document names another issuer")
	// ErrDiscovery: the discovery document could not be fetched or used.
	// Maps to oidc_unavailable.
	ErrDiscovery = errors.New("oidc: discovery failed")
)

// Sign-in refusals.
var (
	// ErrStateInvalid: the callback's state is missing, unknown, expired,
	// already used, not this browser's, or begun with another provider.
	// Maps to oidc_state_invalid.
	ErrStateInvalid = errors.New("oidc: state invalid")
	// ErrCancelled: the person declined at the provider (access_denied).
	ErrCancelled = errors.New("oidc: sign-in cancelled at the provider")
	// ErrProviderError: the provider answered the authorization request
	// with an error other than access_denied.
	ErrProviderError = errors.New("oidc: provider returned an error")
	// ErrTokenInvalid: the code exchange was refused, or the ID token
	// failed a check. Maps to oidc_token_invalid.
	ErrTokenInvalid = errors.New("oidc: token invalid")
	// ErrReauthStale: a re-authentication's ID token has no auth_time, or
	// one older than ReauthMaxAge, so the provider may have signed the
	// person in silently. The caller offers another method.
	ErrReauthStale = errors.New("oidc: no recent authentication")
	// ErrUnavailable: the token endpoint or the JWKS could not be reached,
	// or answered with a server error. Maps to oidc_unavailable.
	ErrUnavailable = errors.New("oidc: provider unavailable")
	// ErrBusy: MaxPending sign-ins are in progress.
	ErrBusy = errors.New("oidc: too many sign-ins in progress")
	// ErrStoreUnavailable: the begun sign-ins could not be read (a shared
	// store's database did not answer). Nothing was consumed for certain,
	// so the person retries. Maps to oidc_unavailable.
	ErrStoreUnavailable = errors.New("oidc: sign-in state unavailable")
)

// Config is the one provider's settings (GITSTACK_OIDC_*).
type Config struct {
	// Issuer is the provider's issuer URL. A trailing slash is ignored.
	Issuer       string
	ClientID     string
	ClientSecret string
	// Name labels the sign-in button; "" uses the issuer's host.
	Name string
	// Scopes defaults to DefaultScopes; "openid" is added when missing.
	Scopes []string
	// PublicURL is the server's public URL; the redirect URI is it plus
	// CallbackPath.
	PublicURL string
}

// Options are the provider's dependencies.
type Options struct {
	// HTTPClient makes every request to the provider. Redirects are never
	// followed whatever it says. nil uses a client with a 10 second
	// timeout.
	HTTPClient *http.Client
	// Now is the clock for the token checks; nil is time.Now.
	Now func() time.Time
}

// NormalizeIssuer is the issuer as GitStack stores it (identities.provider)
// and compares it: trimmed, without a trailing slash. It refuses a URL that
// is not absolute https (http only on this machine: localhost or a
// loopback address), or that has userinfo, a query or a fragment.
func NormalizeIssuer(raw string) (string, error) {
	s := strings.TrimSuffix(strings.TrimSpace(raw), "/")
	if s == "" {
		return "", fmt.Errorf("%w: no issuer", ErrConfig)
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("%w: issuer: %v", ErrConfig, err)
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || !PlainHost(u.Host) {
		return "", fmt.Errorf("%w: issuer %q must be a plain URL", ErrConfig, s)
	}
	if err := requireSecure(u); err != nil {
		return "", err
	}
	return s, nil
}

// PlainHost reports whether host (a URL's, port included) is a DNS name
// or an IP address and nothing else. url.Parse keeps characters such as
// "*", "," and ";" in a host; such a host names no provider, and the
// authorization endpoint's goes into the pages' CSP form-action, where they
// would mean something.
func PlainHost(host string) bool {
	name := host
	if h, port, err := net.SplitHostPort(host); err == nil {
		// A colon promises a port: "example.com:" names none.
		if port == "" {
			return false
		}
		for _, r := range port {
			if r < '0' || r > '9' {
				return false
			}
		}
		name = h
	}
	// Brackets hold an IPv6 address and nothing else.
	bracketed := strings.HasPrefix(host, "[")
	if bracketed && strings.HasPrefix(name, "[") {
		if !strings.HasSuffix(name, "]") {
			return false
		}
		name = name[1 : len(name)-1]
	}
	if ip := net.ParseIP(name); ip != nil {
		return true
	}
	if bracketed {
		return false
	}
	if name == "" || len(name) > 253 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-') {
			return false
		}
	}
	return true
}

// requireSecure is the HTTPS rule for the issuer and every discovered
// endpoint, which must also have a plain host (PlainHost).
func requireSecure(u *url.URL) error {
	if !PlainHost(u.Host) {
		return fmt.Errorf("%w: host %q is not a DNS name or an IP address", ErrConfig, u.Host)
	}
	switch {
	case u.Scheme == "https" && u.Host != "":
		return nil
	case u.Scheme == "http" && isLocal(u.Hostname()):
		return nil
	}
	return fmt.Errorf("%w: %s://%s", ErrInsecureEndpoint, u.Scheme, u.Host)
}

// isLocal reports whether host is this machine: localhost or a loopback
// address.
func isLocal(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Provider is the discovered provider, ready to sign people in.
type Provider struct {
	issuer          string // normalized
	docIssuer       string // exactly as the discovery document has it
	name            string
	requireIssParam bool
	oauth           oauth2.Config
	algs            []string
	keys            *keySet
	client          *http.Client
	now             func() time.Time
}

// discoveryDoc is the part of the discovery document used here.
type discoveryDoc struct {
	Issuer           string   `json:"issuer"`
	AuthURL          string   `json:"authorization_endpoint"`
	TokenURL         string   `json:"token_endpoint"`
	JWKSURL          string   `json:"jwks_uri"`
	UserInfoURL      string   `json:"userinfo_endpoint"`
	Algorithms       []string `json:"id_token_signing_alg_values_supported"`
	ChallengeMethods []string `json:"code_challenge_methods_supported"`
	// RFC 9207: the provider sends iss on every authorization response.
	IssParam bool `json:"authorization_response_iss_parameter_supported"`
}

// CheckConfig is Discover's checks that need no network: the issuer, the
// client id and the redirect URI. It returns the normalized issuer.
func CheckConfig(cfg Config) (issuer string, err error) {
	issuer, err = NormalizeIssuer(cfg.Issuer)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(cfg.ClientID) == "" {
		return "", fmt.Errorf("%w: no client id", ErrConfig)
	}
	if _, err := redirectURL(cfg.PublicURL); err != nil {
		return "", err
	}
	return issuer, nil
}

// Label is the sign-in button's label for cfg: its Name, else "Google"
// for Google's issuer, else the issuer's host.
func Label(cfg Config) string {
	if name := strings.TrimSpace(cfg.Name); name != "" {
		return name
	}
	if iss, err := NormalizeIssuer(cfg.Issuer); err == nil && iss == GoogleIssuer {
		return "Google"
	}
	u, err := url.Parse(strings.TrimSpace(cfg.Issuer))
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// Discover fetches cfg's discovery document and returns the provider. Call
// it at boot and whenever the settings change.
func Discover(ctx context.Context, cfg Config, opts Options) (*Provider, error) {
	issuer, err := CheckConfig(cfg)
	if err != nil {
		return nil, err
	}
	redirect, err := redirectURL(cfg.PublicURL)
	if err != nil {
		return nil, err
	}
	client := noRedirects(opts.HTTPClient)
	now := opts.Now
	if now == nil {
		now = time.Now
	}

	doc, err := fetchDiscovery(ctx, client, issuer)
	if err != nil {
		return nil, err
	}
	if norm, err := NormalizeIssuer(doc.Issuer); err != nil || norm != issuer {
		return nil, fmt.Errorf("%w: configured %q, document %q", ErrIssuerMismatch, issuer, doc.Issuer)
	}
	for _, e := range []struct{ name, url string }{
		{"authorization_endpoint", doc.AuthURL},
		{"token_endpoint", doc.TokenURL},
		{"jwks_uri", doc.JWKSURL},
		{"userinfo_endpoint", doc.UserInfoURL},
	} {
		if e.url == "" {
			if e.name == "userinfo_endpoint" {
				continue
			}
			return nil, fmt.Errorf("%w: document has no %s", ErrDiscovery, e.name)
		}
		u, err := url.Parse(e.url)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("%w: %s is not a URL", ErrDiscovery, e.name)
		}
		if err := requireSecure(u); err != nil {
			return nil, fmt.Errorf("%s: %w", e.name, err)
		}
	}
	if len(doc.ChallengeMethods) > 0 && !slices.Contains(doc.ChallengeMethods, "S256") {
		return nil, fmt.Errorf("%w: the provider does not support PKCE S256", ErrDiscovery)
	}
	algs := signingAlgs(doc.Algorithms)
	if len(algs) == 0 {
		return nil, fmt.Errorf("%w: the provider signs ID tokens with no asymmetric algorithm", ErrDiscovery)
	}

	scopes := cfg.Scopes
	if len(scopes) == 0 {
		scopes = DefaultScopes
	}
	if !slices.Contains(scopes, "openid") {
		scopes = append([]string{"openid"}, scopes...)
	}
	name := Label(cfg)
	return &Provider{
		issuer:          issuer,
		docIssuer:       doc.Issuer,
		name:            name,
		requireIssParam: doc.IssParam,
		oauth: oauth2.Config{
			ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret,
			Endpoint:    oauth2.Endpoint{AuthURL: doc.AuthURL, TokenURL: doc.TokenURL},
			RedirectURL: redirect,
			Scopes:      scopes,
		},
		algs:   algs,
		keys:   &keySet{url: doc.JWKSURL, client: client, now: now},
		client: client,
		now:    now,
	}, nil
}

// redirectURL is the fixed redirect URI for publicURL, held to the HTTPS
// rule: the code and state travel to it.
func redirectURL(publicURL string) (string, error) {
	base := strings.TrimSuffix(strings.TrimSpace(publicURL), "/")
	u, err := url.Parse(base)
	if base == "" || err != nil || u.Host == "" {
		return "", fmt.Errorf("%w: the redirect URI needs the server's public URL", ErrConfig)
	}
	if err := requireSecure(u); err != nil {
		return "", fmt.Errorf("redirect URI: %w", err)
	}
	return base + CallbackPath, nil
}

// noRedirects returns a copy of c (or a default client) that never follows
// a redirect: the issuer is configured, and a document or endpoint that
// redirects elsewhere is refused rather than chased.
func noRedirects(c *http.Client) *http.Client {
	out := &http.Client{Timeout: discoveryTimeout}
	if c != nil {
		cp := *c
		out = &cp
		if out.Timeout == 0 {
			out.Timeout = discoveryTimeout
		}
	}
	out.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return out
}

// fetchDiscovery GETs issuer's discovery document. Errors name the status
// or the decode failure, never the body.
func fetchDiscovery(ctx context.Context, client *http.Client, issuer string) (discoveryDoc, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return discoveryDoc{}, fmt.Errorf("%w: %v", ErrDiscovery, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return discoveryDoc{}, fmt.Errorf("%w: %v", ErrDiscovery, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return discoveryDoc{}, fmt.Errorf("%w: discovery answered %s", ErrDiscovery, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDiscoveryBytes+1))
	if err != nil {
		return discoveryDoc{}, fmt.Errorf("%w: read discovery: %v", ErrDiscovery, err)
	}
	if len(body) > maxDiscoveryBytes {
		return discoveryDoc{}, fmt.Errorf("%w: discovery document over %d bytes", ErrDiscovery, maxDiscoveryBytes)
	}
	var doc discoveryDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return discoveryDoc{}, fmt.Errorf("%w: discovery document is not JSON", ErrDiscovery)
	}
	return doc, nil
}

// signingAlgs is the asymmetric algorithms the document lists, or RS256
// (which every provider must support) when it lists none.
func signingAlgs(advertised []string) []string {
	if len(advertised) == 0 {
		return []string{gooidc.RS256}
	}
	var out []string
	for _, a := range advertised {
		if slices.Contains(asymmetric, a) && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// Issuer is the normalized issuer: an identity's provider.
func (p *Provider) Issuer() string { return p.issuer }

// Name labels the sign-in button.
func (p *Provider) Name() string { return p.name }

// RedirectURL is the redirect URI to register with the provider.
func (p *Provider) RedirectURL() string { return p.oauth.RedirectURL }

// AuthorizationEndpoint is where Begin sends the browser: a page whose
// forms start a sign-in must allow it in its CSP form-action.
func (p *Provider) AuthorizationEndpoint() string { return p.oauth.Endpoint.AuthURL }

// Purpose is what a sign-in is for.
type Purpose string

const (
	// PurposeSignIn signs in, or starts a signup.
	PurposeSignIn Purpose = "sign_in"
	// PurposeLink adds the provider to a signed-in user's methods.
	PurposeLink Purpose = "link"
	// PurposeReauth re-authenticates a signed-in user: the provider is
	// asked to sign the person in again, and auth_time must be recent
	// (except Google's; see GoogleIssuer).
	PurposeReauth Purpose = "reauth"
)

// Pending is a begun sign-in, kept under its state until the callback.
type Pending struct {
	// Issuer binds the state to the provider that began it.
	Issuer   string
	Nonce    string
	Verifier string
	Purpose  Purpose
	// UserULID is the signed-in user a link or re-authentication is for.
	UserULID string
	// ClientKey is who began an anonymous sign-in.
	ClientKey string
	Next      string
	// Handle is the handle the person typed before leaving (a signup's).
	Handle string
}

// PendingStore holds begun sign-ins by state: anonymous sign-ins grouped
// by client key, links and re-authentications by user, in separate
// stores. The HTTP layer keeps one for the server's lifetime, across
// rediscoveries.
type PendingStore struct {
	signIns ttlstore.Store[Pending]
	users   ttlstore.Store[Pending]
	now     func() time.Time
	// evicted counts entries a per-client or per-user cap cancelled.
	evicted atomic.Uint64
}

// NewPendingStore returns an empty in-memory store on the given clock; nil
// is time.Now.
func NewPendingStore(now func() time.Time) *PendingStore {
	if now == nil {
		now = time.Now
	}
	s := &PendingStore{now: now}
	signIns, users := s.options()
	s.signIns = ttlstore.NewMemory(now, signIns)
	s.users = ttlstore.NewMemory(now, users)
	return s
}

// The shared stores' names: anonymous sign-ins, and links and
// re-authentications.
const (
	SharedSignInsName = "oidc_sign_ins"
	SharedUsersName   = "oidc_users"
)

// NewSharedPendingStore returns a store shared by every server on pg, so
// the callback finds a sign-in another server began; nil now is time.Now.
func NewSharedPendingStore(pg *ttlstore.Postgres, now func() time.Time) *PendingStore {
	if now == nil {
		now = time.Now
	}
	s := &PendingStore{now: now}
	signIns, users := s.options()
	s.signIns = ttlstore.NewShared(pg, SharedSignInsName, now, signIns)
	s.users = ttlstore.NewShared(pg, SharedUsersName, now, users)
	return s
}

// options are the two stores' caps, the same in memory and shared.
func (s *PendingStore) options() (signIns, users ttlstore.Options[Pending]) {
	count := func(string, Pending) { s.evicted.Add(1) }
	signIns = ttlstore.Options[Pending]{
		MaxKeys: MaxPendingSignIns, MaxPerGroup: MaxSignInsPerClient,
		Group:        func(p Pending) string { return p.ClientKey },
		OnGroupEvict: count,
	}
	users = ttlstore.Options[Pending]{
		MaxKeys: MaxPendingForUsers, MaxPerGroup: MaxPendingPerUser,
		Group:        func(p Pending) string { return p.UserULID },
		OnGroupEvict: count,
	}
	return signIns, users
}

// SweptByCluster reports whether the stores are shared, so their backend's
// cluster job sweeps them and no per-server job is needed.
func (s *PendingStore) SweptByCluster() bool { return ttlstore.SweptByCluster(s.signIns) }

// Evicted is how many begun sign-ins a per-client or per-user cap has
// cancelled since start: server_health's signin_evicted_total counts them.
func (s *PendingStore) Evicted() uint64 { return s.evicted.Load() }

// Sweep drops expired entries.
func (s *PendingStore) Sweep(ctx context.Context) error {
	return errors.Join(s.signIns.Sweep(ctx), s.users.Sweep(ctx))
}

// Len reports the number of entries.
func (s *PendingStore) Len(ctx context.Context) (int, error) {
	a, err := s.signIns.Len(ctx)
	if err != nil {
		return 0, err
	}
	b, err := s.users.Len(ctx)
	return a + b, err
}

// put stores p under state in the store its purpose belongs to.
func (s *PendingStore) put(ctx context.Context, state string, p Pending) error {
	return s.storeFor(state).Put(ctx, state, p, s.now().Add(PendingTTL))
}

// userStatePrefix starts the state of a link or a re-authentication, so
// the callback knows which store holds it without trying both: a shared
// store costs a database round trip a try.
const userStatePrefix = "u."

// storeFor is the store the begun sign-in under state lives in.
func (s *PendingStore) storeFor(state string) ttlstore.Store[Pending] {
	if strings.HasPrefix(state, userStatePrefix) {
		return s.users
	}
	return s.signIns
}

// Peek is the begun sign-in under state, left in place: what a callback
// that is refused before Finish consumes its state was begun for, so the
// refusal can land where it started (a link's settings section, a
// re-authentication's page). Pass only the state the browser's own cookie
// holds.
func (s *PendingStore) Peek(ctx context.Context, state string) (Pending, bool, error) {
	if state == "" {
		return Pending{}, false, nil
	}
	return s.storeFor(state).Get(ctx, state)
}

// Drop removes the begun sign-in under state, if any, and returns it: a
// callback refused before Finish could consume it leaves nothing behind,
// and its refusal lands where the round trip began. Pass only the state
// the browser's own cookie holds.
func (s *PendingStore) Drop(ctx context.Context, state string) (Pending, bool, error) {
	if state == "" {
		return Pending{}, false, nil
	}
	return s.take(ctx, state)
}

// take removes and returns the entry under state, from the store its
// prefix names.
func (s *PendingStore) take(ctx context.Context, state string) (Pending, bool, error) {
	return s.storeFor(state).Take(ctx, state)
}

// Start is what a sign-in is begun for.
type Start struct {
	Purpose Purpose
	// UserULID is required for PurposeLink and PurposeReauth.
	UserULID string
	// ClientKey is required for PurposeSignIn: who is asking (the client
	// IP's key, clientip.Key). One client holds at most
	// MaxSignInsPerClient sign-ins, and a new one past that cancels its
	// oldest.
	ClientKey string
	// Next is the redirect target after the sign-in. Begin keeps it only
	// as nextpath.Safe passes it, whatever the caller checked.
	Next string
	// Handle is the handle typed on the signup page before the person
	// left for the provider, for the picker to start from; one longer
	// than MaxHandle is dropped.
	Handle string
}

// Begin starts a sign-in: it keeps the pending state in store and returns
// the provider's authorization URL and the state, which the caller also
// sets in a cookie scoped to the callback (gs_oidc_state), binding the
// sign-in to this browser.
func (p *Provider) Begin(ctx context.Context, store *PendingStore, s Start) (authURL, state string, err error) {
	switch s.Purpose {
	case PurposeSignIn:
		if s.ClientKey == "" {
			return "", "", errors.New("oidc: a sign-in needs a client key")
		}
	case PurposeLink, PurposeReauth:
		if s.UserULID == "" {
			return "", "", fmt.Errorf("oidc: %s needs the signed-in user", s.Purpose)
		}
	default:
		return "", "", fmt.Errorf("oidc: unknown purpose %q", s.Purpose)
	}
	state, err = randomToken()
	if err != nil {
		return "", "", err
	}
	if s.Purpose != PurposeSignIn {
		state = userStatePrefix + state
	}
	nonce, err := randomToken()
	if err != nil {
		return "", "", err
	}
	verifier := oauth2.GenerateVerifier()
	pend := Pending{
		Issuer: p.issuer, Nonce: nonce, Verifier: verifier,
		Purpose: s.Purpose, UserULID: s.UserULID,
		// The open redirect the callback would otherwise follow, and the
		// bound on the entry's size: never the caller's word for it.
		Next: nextpath.Safe(s.Next),
	}
	if len(s.Handle) <= MaxHandle {
		pend.Handle = s.Handle
	}
	if s.Purpose == PurposeSignIn {
		pend.ClientKey = s.ClientKey
	}
	if err := store.put(ctx, state, pend); err != nil {
		if errors.Is(err, ttlstore.ErrFull) {
			return "", "", ErrBusy
		}
		return "", "", fmt.Errorf("%w: %w", ErrStoreUnavailable, err)
	}
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier), gooidc.Nonce(nonce)}
	if s.Purpose == PurposeReauth {
		if p.freshReauth() {
			opts = append(opts, oauth2.SetAuthURLParam("prompt", "login"), oauth2.SetAuthURLParam("max_age", "0"))
		} else {
			// Google: the account picker, so the person picks the account
			// on purpose rather than being passed straight through.
			opts = append(opts, oauth2.SetAuthURLParam("prompt", "select_account"))
		}
	}
	return p.oauth.AuthCodeURL(state, opts...), state, nil
}

// Callback is the authorization response, from the callback's query.
type Callback struct {
	State string
	Code  string
	// Error is the error parameter; "" on success.
	Error string
	// Iss is the RFC 9207 iss parameter; "" when the provider sent none.
	Iss string
}

// CallbackFromQuery reads a Callback from the callback request's query. A
// parameter given twice is refused (ErrStateInvalid): which one counts
// would be up to whoever reads it.
func CallbackFromQuery(q url.Values) (Callback, error) {
	for _, k := range []string{"state", "code", "error", "iss"} {
		if len(q[k]) > 1 {
			return Callback{}, fmt.Errorf("%w: %s given twice", ErrStateInvalid, k)
		}
	}
	return Callback{State: q.Get("state"), Code: q.Get("code"), Error: q.Get("error"), Iss: q.Get("iss")}, nil
}

// Identity is who the provider says signed in.
type Identity struct {
	// Issuer (normalized) and Subject are the identity.
	Issuer  string
	Subject string
	// The rest only prefill the handle picker and the display name.
	PreferredUsername string
	Name              string
	Email             string
	EmailVerified     bool
	// AuthTime is when the person last authenticated at the provider;
	// zero when the token does not say.
	AuthTime time.Time
}

// Result is a finished sign-in: the identity and what it was begun for.
type Result struct {
	Identity
	Purpose  Purpose
	UserULID string
	Next     string
	// Handle is Start.Handle, as Begin kept it.
	Handle string
}

// Finish completes the sign-in the callback answers. browserState is the
// state cookie's value; a callback whose state is not this browser's is
// refused before the state is consumed, so a forwarded callback URL signs
// no one in. Every other refusal consumes the state.
func (p *Provider) Finish(ctx context.Context, store *PendingStore, browserState string, cb Callback) (Result, error) {
	if cb.State == "" || browserState == "" ||
		subtle.ConstantTimeCompare([]byte(cb.State), []byte(browserState)) != 1 {
		return Result{}, ErrStateInvalid
	}
	pend, ok, err := store.take(ctx, cb.State)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %w", ErrStoreUnavailable, err)
	}
	if !ok || pend.Issuer != p.issuer {
		return Result{}, ErrStateInvalid
	}
	res := Result{Purpose: pend.Purpose, UserULID: pend.UserULID, Next: pend.Next, Handle: pend.Handle}
	if cb.Error != "" {
		if cb.Error == "access_denied" {
			return res, ErrCancelled
		}
		return res, fmt.Errorf("%w: %q", ErrProviderError, truncate(cb.Error, maxErrorParam))
	}
	// RFC 9207, before the code goes anywhere: a response from another
	// provider (a mix-up) must not have its code sent to ours.
	switch {
	case cb.Iss != "" && cb.Iss != p.docIssuer:
		return res, fmt.Errorf("%w: authorization response from issuer %q", ErrTokenInvalid, cb.Iss)
	case cb.Iss == "" && p.requireIssParam:
		return res, fmt.Errorf("%w: authorization response has no iss", ErrTokenInvalid)
	}
	if cb.Code == "" {
		return res, fmt.Errorf("%w: no code", ErrTokenInvalid)
	}
	tok, err := p.oauth.Exchange(context.WithValue(ctx, oauth2.HTTPClient, p.client), cb.Code, oauth2.VerifierOption(pend.Verifier))
	if err != nil {
		// Only the status and the RFC 6749 error code are kept: the
		// response body is the provider's.
		var rerr *oauth2.RetrieveError
		if errors.As(err, &rerr) {
			status := 0
			if rerr.Response != nil {
				status = rerr.Response.StatusCode
			}
			if status >= 500 {
				return res, fmt.Errorf("%w: token endpoint answered %d", ErrUnavailable, status)
			}
			return res, fmt.Errorf("%w: code exchange refused (%d %q)", ErrTokenInvalid, status, truncate(rerr.ErrorCode, maxErrorParam))
		}
		return res, fmt.Errorf("%w: code exchange failed", ErrUnavailable)
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return res, fmt.Errorf("%w: no id_token in the token response", ErrTokenInvalid)
	}
	id, err := p.verifyIDToken(ctx, raw, pend.Nonce, pend.Purpose == PurposeReauth && p.freshReauth())
	if err != nil {
		return res, err
	}
	res.Identity = id
	return res, nil
}

// claims is the ID token's payload as this package reads it.
type claims struct {
	Subject           string       `json:"sub"`
	Azp               string       `json:"azp"`
	Nonce             string       `json:"nonce"`
	Exp               *numericDate `json:"exp"`
	Iat               *numericDate `json:"iat"`
	Nbf               *numericDate `json:"nbf"`
	AuthTime          *numericDate `json:"auth_time"`
	PreferredUsername string       `json:"preferred_username"`
	Name              string       `json:"name"`
	Email             string       `json:"email"`
	EmailVerified     flexBool     `json:"email_verified"`
}

// verifyIDToken checks raw: the signing key from the JWKS, go-oidc's
// signature, iss and aud checks, then checkClaims.
func (p *Provider) verifyIDToken(ctx context.Context, raw, nonce string, reauth bool) (Identity, error) {
	algs := make([]jose.SignatureAlgorithm, len(p.algs))
	for i, a := range p.algs {
		algs[i] = jose.SignatureAlgorithm(a)
	}
	jws, err := jose.ParseSigned(raw, algs)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: malformed or unsupported token: %v", ErrTokenInvalid, err)
	}
	if len(jws.Signatures) != 1 {
		return Identity{}, fmt.Errorf("%w: %d signatures", ErrTokenInvalid, len(jws.Signatures))
	}
	key, err := p.keys.signer(ctx, jws)
	if err != nil {
		return Identity{}, err
	}
	// The signature is good; go-oidc checks it again with that one key,
	// then iss and aud.
	verifier := gooidc.NewVerifier(p.docIssuer, &gooidc.StaticKeySet{PublicKeys: []crypto.PublicKey{key}}, &gooidc.Config{ClientID: p.oauth.ClientID,
		SupportedSigningAlgs: p.algs,
		// exp is checked here, with ClockSkew; go-oidc allows none.
		SkipExpiryCheck: true,
		Now:             p.now,
	})
	tok, err := verifier.Verify(ctx, raw)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: %v", ErrTokenInvalid, err)
	}
	var c claims
	if err := tok.Claims(&c); err != nil {
		return Identity{}, fmt.Errorf("%w: claims: %v", ErrTokenInvalid, err)
	}
	if err := checkClaims(c, tok.Audience, p.oauth.ClientID, nonce, reauth, p.now()); err != nil {
		return Identity{}, err
	}
	id := Identity{
		Issuer: p.issuer, Subject: c.Subject,
		PreferredUsername: c.PreferredUsername, Name: c.Name,
		Email: c.Email, EmailVerified: bool(c.EmailVerified),
	}
	if c.AuthTime != nil {
		id.AuthTime = c.AuthTime.Time()
	}
	return id, nil
}

// checkClaims is the checks go-oidc leaves to the caller.
func checkClaims(c claims, aud []string, clientID, nonce string, reauth bool, now time.Time) error {
	bad := func(why string) error { return fmt.Errorf("%w: %s", ErrTokenInvalid, why) }
	if c.Subject == "" {
		return bad("no sub")
	}
	if c.Exp == nil {
		return bad("no exp")
	}
	if now.After(c.Exp.Time().Add(ClockSkew)) {
		return bad("expired at " + c.Exp.Time().UTC().Format(time.RFC3339))
	}
	if c.Iat == nil {
		return bad("no iat")
	}
	if c.Iat.Time().After(now.Add(ClockSkew)) {
		return bad("issued in the future")
	}
	if c.Nbf != nil && c.Nbf.Time().After(now.Add(ClockSkew)) {
		return bad("not valid yet")
	}
	// azp: required to be our client when the token has other audiences
	// too, and our client whenever present.
	if len(aud) > 1 && c.Azp == "" {
		return bad("several audiences and no azp")
	}
	if c.Azp != "" && c.Azp != clientID {
		return bad("azp is another client")
	}
	if nonce == "" || subtle.ConstantTimeCompare([]byte(c.Nonce), []byte(nonce)) != 1 {
		return bad("nonce does not match")
	}
	if reauth {
		if c.AuthTime == nil {
			return fmt.Errorf("%w: no auth_time", ErrReauthStale)
		}
		at := c.AuthTime.Time()
		if at.After(now.Add(ClockSkew)) {
			return bad("auth_time in the future")
		}
		if now.Sub(at) > ReauthMaxAge {
			return fmt.Errorf("%w: authenticated at %s", ErrReauthStale, at.UTC().Format(time.RFC3339))
		}
	}
	return nil
}

// numericDate is a JWT NumericDate: seconds since the epoch, possibly
// fractional.
type numericDate float64

func (n *numericDate) UnmarshalJSON(b []byte) error {
	var f float64
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("not a NumericDate: %w", err)
	}
	*n = numericDate(f)
	return nil
}

// Time is n as a time.
func (n numericDate) Time() time.Time {
	sec := int64(n)
	return time.Unix(sec, int64((float64(n)-float64(sec))*1e9))
}

// flexBool reads a boolean claim some providers send as a string.
type flexBool bool

func (f *flexBool) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch x := v.(type) {
	case bool:
		*f = flexBool(x)
	case string:
		*f = flexBool(x == "true")
	default:
		*f = false
	}
	return nil
}

// keySet is the provider's JWKS. It is fetched on first use, and again
// (at most every jwksRefreshEvery, counting failed attempts) when no cached
// key verifies a token: the token names a key id the set lacks, or carries
// no key id and no key verifies it. One fetch runs at a time, outside the
// lock and on a context of its own, and every caller that needs it waits
// for that one; a caller that gives up does not fail the others.
type keySet struct {
	url    string
	client *http.Client
	now    func() time.Time

	mu          sync.Mutex
	keys        []jose.JSONWebKey
	fetched     bool      // a fetch has succeeded
	attemptedAt time.Time // the last fetch began, whatever it returned
	lastErr     error     // the last fetch's failure, nil after a success
	inflight    *jwksFetch
}

// jwksFetch is one fetch in progress; done closes when keys and err are set.
type jwksFetch struct {
	done chan struct{}
	keys []jose.JSONWebKey
	err  error
}

// signer returns the JWKS key that verifies jws: a key with the token's
// key id, or any key when the token has none. A JWKS whose keys carry no
// key id cannot verify a token that names one (RFC 7517 matches by kid),
// so such a token is refused. A fetch failure is ErrUnavailable and never
// carries the provider's body.
func (k *keySet) signer(ctx context.Context, jws *jose.JSONWebSignature) (crypto.PublicKey, error) {
	kid := jws.Signatures[0].Header.KeyID
	keys, err := k.get(ctx, false)
	if err != nil {
		return nil, err
	}
	if key, ok := verifyingKey(jws, keys, kid); ok {
		return key, nil
	}
	// No cached key verifies it: the provider may have rotated its keys.
	keys, err = k.get(ctx, true)
	if err != nil {
		return nil, err
	}
	if key, ok := verifyingKey(jws, keys, kid); ok {
		return key, nil
	}
	if kid != "" && !hasKeyID(keys, kid) {
		return nil, fmt.Errorf("%w: no key in the provider's JWKS has the token's key id", ErrTokenInvalid)
	}
	return nil, fmt.Errorf("%w: failed to verify signature with the provider's keys", ErrTokenInvalid)
}

// verifyingKey is the key among keys (those with kid, or all when kid is
// "") whose signature check jws passes.
func verifyingKey(jws *jose.JSONWebSignature, keys []jose.JSONWebKey, kid string) (crypto.PublicKey, bool) {
	for _, key := range keys {
		if kid != "" && key.KeyID != kid {
			continue
		}
		if _, err := jws.Verify(key.Key); err == nil {
			return key.Key, true
		}
	}
	return nil, false
}

func hasKeyID(keys []jose.JSONWebKey, kid string) bool {
	return slices.ContainsFunc(keys, func(k jose.JSONWebKey) bool { return k.KeyID == kid })
}

// get returns the cached keys, fetching first when there are none yet or
// refresh asks and the last attempt is jwksRefreshEvery old. A refresh
// inside the interval returns the cached keys; with none cached, it
// returns the last failure.
func (k *keySet) get(ctx context.Context, refresh bool) ([]jose.JSONWebKey, error) {
	k.mu.Lock()
	call := k.inflight
	if call == nil {
		due := k.attemptedAt.IsZero() || k.now().Sub(k.attemptedAt) >= jwksRefreshEvery
		switch {
		case k.fetched && (!refresh || !due):
			keys := k.keys
			k.mu.Unlock()
			return keys, nil
		case !k.fetched && !due:
			err := k.lastErr
			k.mu.Unlock()
			return nil, fmt.Errorf("%w: jwks unavailable, next try within %s: %v", ErrUnavailable, jwksRefreshEvery, err)
		}
		call = &jwksFetch{done: make(chan struct{})}
		k.inflight, k.attemptedAt = call, k.now()
		// The fetch belongs to every waiter, not to the request that
		// started it: its own context, keeping the starter's values.
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), discoveryTimeout)
		go func() {
			defer cancel()
			keys, err := k.fetch(fetchCtx)
			k.mu.Lock()
			if err == nil {
				k.keys, k.fetched = keys, true
			}
			k.lastErr = err
			k.inflight = nil
			k.mu.Unlock()
			call.keys, call.err = keys, err
			close(call.done)
		}()
	}
	k.mu.Unlock()
	select {
	case <-call.done:
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: gave up waiting for the jwks: %v", ErrUnavailable, ctx.Err())
	}
	if call.err != nil {
		k.mu.Lock()
		defer k.mu.Unlock()
		if !k.fetched {
			return nil, call.err
		}
		// A refresh failed; the keys from the last good fetch still serve.
		return k.keys, nil
	}
	return call.keys, nil
}

// fetch GETs the JWKS and keeps its public signing keys.
func (k *keySet) fetch(ctx context.Context) ([]jose.JSONWebKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: jwks request: %v", ErrUnavailable, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := k.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: jwks unreachable", ErrUnavailable)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: jwks answered %s", ErrUnavailable, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDiscoveryBytes+1))
	if err != nil || len(body) > maxDiscoveryBytes {
		return nil, fmt.Errorf("%w: jwks unreadable or over %d bytes", ErrUnavailable, maxDiscoveryBytes)
	}
	var set jose.JSONWebKeySet
	if err := json.Unmarshal(body, &set); err != nil {
		return nil, fmt.Errorf("%w: jwks is not a key set", ErrUnavailable)
	}
	var keys []jose.JSONWebKey
	for _, key := range set.Keys {
		if key.Use == "enc" {
			continue
		}
		pub := key.Public()
		switch pub.Key.(type) {
		case *rsa.PublicKey, *ecdsa.PublicKey, ed25519.PublicKey:
			keys = append(keys, pub)
		}
	}
	return keys, nil
}

// truncate keeps at most n bytes of s, for an error message.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("oidc: random: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
