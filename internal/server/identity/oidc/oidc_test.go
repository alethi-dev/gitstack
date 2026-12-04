package oidc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

const (
	clientID = "gitstack-client"
	secret   = "client-secret"
	aliceID  = "01JBX7T2N9Q4S8V6W3Y5Z0A1B2"
	client   = "203.0.113.7"
)

// fakeIssuer is an OpenID provider on httptest: a discovery document, a
// JWKS, and a token endpoint that checks PKCE and answers with whatever ID
// token the test minted for the code.
type fakeIssuer struct {
	t   *testing.T
	srv *httptest.Server
	key *rsa.PrivateKey
	kid string

	mu sync.Mutex
	// doc overrides discovery document fields; "-" deletes one.
	doc map[string]any
	// docIssuer is the issuer the document names; "" is the server URL.
	docIssuer string
	// codes maps a code to the PKCE challenge it was issued under and the
	// ID token claims to answer with.
	codes map[string]issued
	// exchanges counts token endpoint calls.
	exchanges int
	// tokenStatus, when set, is the token endpoint's error answer.
	tokenStatus int
	// jwksStatus and jwksBody, when set, are the JWKS endpoint's answer.
	jwksStatus int
	jwksBody   string
	// jwksFetches counts JWKS requests.
	jwksFetches int
	// verifiers maps a code to the PKCE verifier its exchange sent.
	verifiers map[string]string
}

type issued struct {
	challenge string
	claims    map[string]any
	// raw replaces the signed token when set.
	raw string
}

func newFakeIssuer(t *testing.T, tlsOn bool) *fakeIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIssuer{t: t, key: key, kid: "k1", doc: map[string]any{}, codes: map[string]issued{}, verifiers: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", f.discovery)
	mux.HandleFunc("/jwks", f.jwks)
	mux.HandleFunc("/token", f.token)
	if tlsOn {
		f.srv = httptest.NewTLSServer(mux)
	} else {
		f.srv = httptest.NewServer(mux)
	}
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIssuer) url() string { return f.srv.URL }

func (f *fakeIssuer) issuer() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.docIssuer != "" {
		return f.docIssuer
	}
	return f.srv.URL
}

func (f *fakeIssuer) discovery(w http.ResponseWriter, _ *http.Request) {
	doc := map[string]any{
		"issuer":                                f.issuer(),
		"authorization_endpoint":                f.srv.URL + "/authorize",
		"token_endpoint":                        f.srv.URL + "/token",
		"jwks_uri":                              f.srv.URL + "/jwks",
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"code_challenge_methods_supported":      []string{"S256"},
	}
	f.mu.Lock()
	for k, v := range f.doc {
		if v == "-" {
			delete(doc, k)
		} else {
			doc[k] = v
		}
	}
	f.mu.Unlock()
	_ = json.NewEncoder(w).Encode(doc)
}

func (f *fakeIssuer) jwks(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jwksFetches++
	if f.jwksStatus != 0 {
		w.WriteHeader(f.jwksStatus)
		_, _ = w.Write([]byte(f.jwksBody))
		return
	}
	set := jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &f.key.PublicKey, KeyID: f.kid, Algorithm: "RS256", Use: "sig"}}}
	_ = json.NewEncoder(w).Encode(set)
}

func (f *fakeIssuer) token(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exchanges++
	if f.tokenStatus != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.tokenStatus)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		return
	}
	_ = r.ParseForm()
	user, pass, _ := r.BasicAuth()
	if user != clientID || pass != secret {
		http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
		return
	}
	f.verifiers[r.PostForm.Get("code")] = r.PostForm.Get("code_verifier")
	iss, ok := f.codes[r.PostForm.Get("code")]
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != iss.challenge {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		return
	}
	raw := iss.raw
	if raw == "" {
		raw = f.sign(iss.claims, f.key, jose.RS256)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "at", "token_type": "Bearer", "expires_in": 60, "id_token": raw,
	})
}

func (f *fakeIssuer) sign(claims map[string]any, key any, alg jose.SignatureAlgorithm) string {
	f.t.Helper()
	opts := (&jose.SignerOptions{}).WithType("JWT")
	if f.kid != "" {
		opts = opts.WithHeader("kid", f.kid)
	}
	sig, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: key}, opts)
	if err != nil {
		f.t.Fatal(err)
	}
	payload, _ := json.Marshal(claims)
	obj, err := sig.Sign(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	s, err := obj.CompactSerialize()
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

// approve plays the person approving the authorization request at
// authURL: it issues a code under the request's PKCE challenge, to be
// answered with the claims claims(nonce) builds, and returns the callback.
func (f *fakeIssuer) approve(t *testing.T, authURL string, mint func(nonce string) issued) Callback {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		t.Fatalf("authorization request has no S256 PKCE challenge: %s", authURL)
	}
	is := mint(q.Get("nonce"))
	is.challenge = q.Get("code_challenge")
	code := "code-" + q.Get("state")[:8]
	f.mu.Lock()
	f.codes[code] = is
	f.mu.Unlock()
	return Callback{State: q.Get("state"), Code: code}
}

// clock is a settable clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type setup struct {
	f     *fakeIssuer
	p     *Provider
	store *PendingStore
	clk   *clock
}

func newSetup(t *testing.T) setup {
	t.Helper()
	f := newFakeIssuer(t, true)
	clk := &clock{t: time.Now()}
	p, err := Discover(context.Background(), Config{
		Issuer: f.url(), ClientID: clientID, ClientSecret: secret, PublicURL: "https://gitstack.example",
	}, Options{HTTPClient: f.srv.Client(), Now: clk.now})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	return setup{f: f, p: p, store: NewPendingStore(clk.now), clk: clk}
}

// goodClaims is a valid ID token's claims for nonce at now.
func (s setup) goodClaims(nonce string) map[string]any {
	now := s.clk.now()
	return map[string]any{
		"iss": s.f.issuer(), "sub": "user-42", "aud": clientID,
		"exp": now.Add(5 * time.Minute).Unix(), "iat": now.Unix(),
		"nonce": nonce, "preferred_username": "Alice.Smith", "name": "Alice Smith",
		"email": "alice@example.com", "email_verified": true,
	}
}

// run begins a sign-in for purpose, has the provider answer with the
// claims edit leaves, and finishes it.
func (s setup) run(t *testing.T, purpose Purpose, edit func(c map[string]any)) (Result, error) {
	t.Helper()
	authURL, state, err := s.p.Begin(context.Background(), s.store, Start{Purpose: purpose, UserULID: aliceID, ClientKey: client, Next: "/after"})
	if err != nil {
		t.Fatal(err)
	}
	cb := s.f.approve(t, authURL, func(nonce string) issued {
		c := s.goodClaims(nonce)
		if edit != nil {
			edit(c)
		}
		return issued{claims: c}
	})
	return s.p.Finish(context.Background(), s.store, state, cb)
}

func TestSignIn(t *testing.T) {
	s := newSetup(t)
	res, err := s.run(t, PurposeSignIn, nil)
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if res.Issuer != s.f.url() || res.Subject != "user-42" {
		t.Errorf("identity = %q %q", res.Issuer, res.Subject)
	}
	if res.PreferredUsername != "Alice.Smith" || res.Email != "alice@example.com" || !res.EmailVerified {
		t.Errorf("profile claims = %+v", res.Identity)
	}
	if res.Purpose != PurposeSignIn || res.Next != "/after" {
		t.Errorf("result = %+v", res)
	}
}

// Begin keeps only a next nextpath.Safe passes, whatever the caller
// checked: the callback redirects to it, so an unchecked one would be an
// open redirect. A handle longer than one can be is dropped.
func TestBeginChecksNextAndHandle(t *testing.T) {
	s := newSetup(t)
	for _, tc := range []struct{ next, handle, wantNext, wantHandle string }{
		{"/after", "alice", "/after", "alice"},
		{`/\evil.com`, "", "/dashboard", ""},
		{"https://evil.com/x", "", "/dashboard", ""},
		{"", strings.Repeat("a", MaxHandle+1), "/dashboard", ""},
	} {
		authURL, state, err := s.p.Begin(context.Background(), s.store, Start{Purpose: PurposeSignIn, ClientKey: client, Next: tc.next, Handle: tc.handle})
		if err != nil {
			t.Fatal(err)
		}
		cb := s.f.approve(t, authURL, func(nonce string) issued { return issued{claims: s.goodClaims(nonce)} })
		res, err := s.p.Finish(context.Background(), s.store, state, cb)
		if err != nil {
			t.Fatalf("Finish: %v", err)
		}
		if res.Next != tc.wantNext || res.Handle != tc.wantHandle {
			t.Errorf("Begin(next %q, handle %q): result next %q, handle %q; want %q, %q", tc.next, tc.handle, res.Next, res.Handle, tc.wantNext, tc.wantHandle)
		}
	}
}

// A client past its cap loses its oldest sign-in, and the store counts it.
func TestPendingStoreCountsEvictions(t *testing.T) {
	s := newSetup(t)
	for range MaxSignInsPerClient + 2 {
		if _, _, err := s.p.Begin(context.Background(), s.store, Start{Purpose: PurposeSignIn, ClientKey: client}); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.store.Evicted(); got != 2 {
		t.Errorf("Evicted() = %d; want 2", got)
	}
}

func TestAuthorizationRequest(t *testing.T) {
	s := newSetup(t)
	authURL, state, err := s.p.Begin(context.Background(), s.store, Start{Purpose: PurposeSignIn, ClientKey: client})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(authURL)
	q := u.Query()
	for k, want := range map[string]string{
		"response_type": "code", "client_id": clientID, "state": state,
		"redirect_uri": "https://gitstack.example/auth/oidc/callback",
		"scope":        "openid email profile", "code_challenge_method": "S256",
	} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	if len(q.Get("nonce")) < 32 || len(state) < 32 {
		t.Errorf("nonce %q or state %q is short", q.Get("nonce"), state)
	}
	if q.Has("prompt") || q.Has("max_age") {
		t.Errorf("a sign-in asks for prompt or max_age: %s", authURL)
	}

	reauth, _, err := s.p.Begin(context.Background(), s.store, Start{Purpose: PurposeReauth, UserULID: aliceID})
	if err != nil {
		t.Fatal(err)
	}
	u, _ = url.Parse(reauth)
	if u.Query().Get("prompt") != "login" || u.Query().Get("max_age") != "0" {
		t.Errorf("re-authentication does not force a fresh sign-in: %s", reauth)
	}
	if _, _, err := s.p.Begin(context.Background(), s.store, Start{Purpose: PurposeLink}); err == nil {
		t.Error("a link began with no signed-in user")
	}
}

func TestIDTokenRefusals(t *testing.T) {
	s := newSetup(t)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := s.clk.now()
	cases := []struct {
		name    string
		purpose Purpose
		edit    func(c map[string]any)
		// raw mints a token from the claims instead of the issuer's
		// key.
		raw  func(c map[string]any) string
		want error
		// wantMsg is in the error when it fails for the stated reason.
		wantMsg string
	}{
		{name: "signed by another key", raw: func(c map[string]any) string { return s.f.sign(c, other, jose.RS256) }, want: ErrTokenInvalid, wantMsg: "failed to verify signature"},
		{name: "alg none", raw: func(c map[string]any) string {
			h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
			p, _ := json.Marshal(c)
			return h + "." + base64.RawURLEncoding.EncodeToString(p) + "."
		}, want: ErrTokenInvalid, wantMsg: `algorithm "none"`},
		{name: "HMAC keyed by the client secret", raw: func(c map[string]any) string {
			return s.f.sign(c, []byte(strings.Repeat(secret, 4)), jose.HS256)
		}, want: ErrTokenInvalid, wantMsg: `algorithm "HS256"`},
		{name: "another issuer", edit: func(c map[string]any) { c["iss"] = "https://evil.example" }, want: ErrTokenInvalid, wantMsg: "different provider"},
		{name: "another audience", edit: func(c map[string]any) { c["aud"] = "someone-else" }, want: ErrTokenInvalid, wantMsg: "expected audience"},
		{name: "several audiences, no azp", edit: func(c map[string]any) { c["aud"] = []string{clientID, "other"} }, want: ErrTokenInvalid, wantMsg: "no azp"},
		{name: "several audiences, azp another client", edit: func(c map[string]any) {
			c["aud"] = []string{clientID, "other"}
			c["azp"] = "other"
		}, want: ErrTokenInvalid, wantMsg: "azp is another client"},
		{name: "azp another client", edit: func(c map[string]any) { c["azp"] = "other" }, want: ErrTokenInvalid, wantMsg: "azp is another client"},
		{name: "expired past the skew", edit: func(c map[string]any) { c["exp"] = now.Add(-2 * time.Minute).Unix() }, want: ErrTokenInvalid, wantMsg: "expired at"},
		{name: "no exp", edit: func(c map[string]any) { delete(c, "exp") }, want: ErrTokenInvalid, wantMsg: "no exp"},
		{name: "issued in the future", edit: func(c map[string]any) { c["iat"] = now.Add(2 * time.Minute).Unix() }, want: ErrTokenInvalid, wantMsg: "issued in the future"},
		{name: "no iat", edit: func(c map[string]any) { delete(c, "iat") }, want: ErrTokenInvalid, wantMsg: "no iat"},
		{name: "not valid yet", edit: func(c map[string]any) { c["nbf"] = now.Add(2 * time.Minute).Unix() }, want: ErrTokenInvalid, wantMsg: "not valid yet"},
		{name: "another nonce", edit: func(c map[string]any) { c["nonce"] = "replayed" }, want: ErrTokenInvalid, wantMsg: "nonce does not match"},
		{name: "no nonce", edit: func(c map[string]any) { delete(c, "nonce") }, want: ErrTokenInvalid, wantMsg: "nonce does not match"},
		{name: "no sub", edit: func(c map[string]any) { delete(c, "sub") }, want: ErrTokenInvalid, wantMsg: "no sub"},
		{name: "re-authentication without auth_time", purpose: PurposeReauth, want: ErrReauthStale, wantMsg: "no auth_time"},
		{name: "re-authentication with an old auth_time", purpose: PurposeReauth,
			edit: func(c map[string]any) { c["auth_time"] = now.Add(-6 * time.Minute).Unix() }, want: ErrReauthStale, wantMsg: "authenticated at"},
		{name: "re-authentication with auth_time in the future", purpose: PurposeReauth,
			edit: func(c map[string]any) { c["auth_time"] = now.Add(2 * time.Minute).Unix() }, want: ErrTokenInvalid, wantMsg: "auth_time in the future"},

		{name: "expired within the skew passes", edit: func(c map[string]any) { c["exp"] = now.Add(-30 * time.Second).Unix() }},
		{name: "several audiences with our azp passes", edit: func(c map[string]any) {
			c["aud"] = []string{clientID, "other"}
			c["azp"] = clientID
		}},
		{name: "re-authentication with a recent auth_time passes", purpose: PurposeReauth,
			edit: func(c map[string]any) { c["auth_time"] = now.Add(-time.Minute).Unix() }},
		{name: "email_verified as a string", edit: func(c map[string]any) { c["email_verified"] = "true" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			purpose := c.purpose
			if purpose == "" {
				purpose = PurposeSignIn
			}
			authURL, state, err := s.p.Begin(context.Background(), s.store, Start{Purpose: purpose, UserULID: aliceID, ClientKey: client})
			if err != nil {
				t.Fatal(err)
			}
			cb := s.f.approve(t, authURL, func(nonce string) issued {
				cl := s.goodClaims(nonce)
				if c.edit != nil {
					c.edit(cl)
				}
				if c.raw != nil {
					return issued{raw: c.raw(cl)}
				}
				return issued{claims: cl}
			})
			_, err = s.p.Finish(context.Background(), s.store, state, cb)
			if c.want == nil {
				if err != nil {
					t.Fatalf("Finish = %v, want success", err)
				}
				return
			}
			if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.wantMsg) {
				t.Fatalf("Finish = %v, want %v saying %q", err, c.want, c.wantMsg)
			}
		})
	}
}

func TestStateRefusals(t *testing.T) {
	s := newSetup(t)
	begin := func() (Callback, string) {
		authURL, state, err := s.p.Begin(context.Background(), s.store, Start{Purpose: PurposeSignIn, ClientKey: client})
		if err != nil {
			t.Fatal(err)
		}
		return s.f.approve(t, authURL, func(n string) issued { return issued{claims: s.goodClaims(n)} }), state
	}
	ctx := context.Background()

	t.Run("another browser's callback is refused and not consumed", func(t *testing.T) {
		cb, state := begin()
		if _, err := s.p.Finish(ctx, s.store, "attacker-state", cb); !errors.Is(err, ErrStateInvalid) {
			t.Fatalf("Finish with another cookie = %v, want ErrStateInvalid", err)
		}
		if _, err := s.p.Finish(ctx, s.store, "", cb); !errors.Is(err, ErrStateInvalid) {
			t.Fatalf("Finish with no cookie = %v, want ErrStateInvalid", err)
		}
		if _, err := s.p.Finish(ctx, s.store, state, cb); err != nil {
			t.Fatalf("the right browser could not finish: %v", err)
		}
	})
	t.Run("a state finishes once", func(t *testing.T) {
		cb, state := begin()
		if _, err := s.p.Finish(ctx, s.store, state, cb); err != nil {
			t.Fatal(err)
		}
		if _, err := s.p.Finish(ctx, s.store, state, cb); !errors.Is(err, ErrStateInvalid) {
			t.Fatalf("replayed Finish = %v, want ErrStateInvalid", err)
		}
	})
	t.Run("an unknown state", func(t *testing.T) {
		cb := Callback{State: "made-up", Code: "x"}
		if _, err := s.p.Finish(ctx, s.store, "made-up", cb); !errors.Is(err, ErrStateInvalid) {
			t.Fatalf("Finish = %v, want ErrStateInvalid", err)
		}
	})
	t.Run("a state expires", func(t *testing.T) {
		cb, state := begin()
		s.clk.add(PendingTTL + time.Second)
		defer s.clk.add(-(PendingTTL + time.Second))
		if _, err := s.p.Finish(ctx, s.store, state, cb); !errors.Is(err, ErrStateInvalid) {
			t.Fatalf("Finish after expiry = %v, want ErrStateInvalid", err)
		}
	})
	t.Run("a state begun with another provider", func(t *testing.T) {
		other := newSetup(t)
		authURL, state, err := other.p.Begin(context.Background(), s.store, Start{Purpose: PurposeSignIn, ClientKey: client})
		if err != nil {
			t.Fatal(err)
		}
		cb := other.f.approve(t, authURL, func(n string) issued { return issued{claims: other.goodClaims(n)} })
		if _, err := s.p.Finish(ctx, s.store, state, cb); !errors.Is(err, ErrStateInvalid) {
			t.Fatalf("Finish at the wrong provider = %v, want ErrStateInvalid", err)
		}
	})
	t.Run("one client's sign-ins cancel its own oldest", func(t *testing.T) {
		store := NewPendingStore(s.clk.now)
		var states []string
		for range MaxSignInsPerClient + 1 {
			_, state, err := s.p.Begin(context.Background(), store, Start{Purpose: PurposeSignIn, ClientKey: client})
			if err != nil {
				t.Fatal(err)
			}
			states = append(states, state)
		}
		cb := Callback{State: states[0], Code: "x"}
		if _, err := s.p.Finish(ctx, store, states[0], cb); !errors.Is(err, ErrStateInvalid) {
			t.Fatalf("the client's oldest sign-in = %v, want it cancelled", err)
		}
		if _, _, err := s.p.Begin(context.Background(), store, Start{Purpose: PurposeSignIn}); err == nil {
			t.Fatal("a sign-in began with no client key")
		}
	})
	t.Run("a full sign-in store refuses, and signed-in users still link", func(t *testing.T) {
		store := NewPendingStore(s.clk.now)
		for i := range MaxPendingSignIns {
			if _, _, err := s.p.Begin(context.Background(), store, Start{Purpose: PurposeSignIn, ClientKey: fmt.Sprintf("c-%d", i/MaxSignInsPerClient)}); err != nil {
				t.Fatalf("begin %d: %v", i, err)
			}
		}
		if _, _, err := s.p.Begin(context.Background(), store, Start{Purpose: PurposeSignIn, ClientKey: "one-more"}); !errors.Is(err, ErrBusy) {
			t.Fatalf("Begin past the cap = %v, want ErrBusy", err)
		}
		for _, purpose := range []Purpose{PurposeLink, PurposeReauth} {
			if _, _, err := s.p.Begin(context.Background(), store, Start{Purpose: purpose, UserULID: aliceID, ClientKey: client}); err != nil {
				t.Fatalf("%s with the sign-in store full: %v", purpose, err)
			}
		}
	})
}

func TestPKCEVerifierIsTheStatesOwn(t *testing.T) {
	s := newSetup(t)
	ctx := context.Background()
	begin := func() (Callback, string) {
		authURL, state, err := s.p.Begin(context.Background(), s.store, Start{Purpose: PurposeSignIn, ClientKey: client})
		if err != nil {
			t.Fatal(err)
		}
		return s.f.approve(t, authURL, func(n string) issued { return issued{claims: s.goodClaims(n)} }), state
	}
	cbA, stateA := begin()
	_, stateB := begin()
	pendA, _, _ := s.store.signIns.Get(ctx, stateA)
	pendB, _, _ := s.store.signIns.Get(ctx, stateB)
	if pendA.Verifier == "" || pendA.Verifier == pendB.Verifier {
		t.Fatalf("verifiers %q and %q: want two distinct ones", pendA.Verifier, pendB.Verifier)
	}
	if _, err := s.p.Finish(ctx, s.store, stateA, cbA); err != nil {
		t.Fatal(err)
	}
	s.f.mu.Lock()
	sent := s.f.verifiers[cbA.Code]
	s.f.mu.Unlock()
	if sent != pendA.Verifier {
		t.Fatalf("the exchange sent verifier %q, want the one stored under its state %q", sent, pendA.Verifier)
	}
}

func TestAuthorizationResponseRefusals(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		doc      map[string]any
		callback func(cb *Callback, f *fakeIssuer)
		want     error
	}{
		{name: "the person declined", callback: func(cb *Callback, _ *fakeIssuer) { cb.Code, cb.Error = "", "access_denied" }, want: ErrCancelled},
		{name: "a provider error", callback: func(cb *Callback, _ *fakeIssuer) { cb.Code, cb.Error = "", "server_error" }, want: ErrProviderError},
		{name: "RFC 9207 iss from another issuer", callback: func(cb *Callback, _ *fakeIssuer) { cb.Iss = "https://evil.example" }, want: ErrTokenInvalid},
		{name: "RFC 9207 iss missing when the provider promises it",
			doc: map[string]any{"authorization_response_iss_parameter_supported": true}, want: ErrTokenInvalid},
		{name: "RFC 9207 iss present and right", callback: func(cb *Callback, f *fakeIssuer) { cb.Iss = f.issuer() }},
		{name: "no code", callback: func(cb *Callback, _ *fakeIssuer) { cb.Code = "" }, want: ErrTokenInvalid},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeIssuer(t, true)
			for k, v := range c.doc {
				f.doc[k] = v
			}
			clk := &clock{t: time.Now()}
			p, err := Discover(ctx, Config{Issuer: f.url(), ClientID: clientID, ClientSecret: secret, PublicURL: "https://gitstack.example"},
				Options{HTTPClient: f.srv.Client(), Now: clk.now})
			if err != nil {
				t.Fatal(err)
			}
			s := setup{f: f, p: p, store: NewPendingStore(clk.now), clk: clk}
			authURL, state, err := p.Begin(context.Background(), s.store, Start{Purpose: PurposeSignIn, ClientKey: client})
			if err != nil {
				t.Fatal(err)
			}
			cb := f.approve(t, authURL, func(n string) issued { return issued{claims: s.goodClaims(n)} })
			if c.callback != nil {
				c.callback(&cb, f)
			}
			_, err = p.Finish(ctx, s.store, state, cb)
			if c.want == nil {
				if err != nil {
					t.Fatalf("Finish = %v, want success", err)
				}
				return
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("Finish = %v, want %v", err, c.want)
			}
			if strings.Contains(c.name, "RFC 9207") && f.exchanges != 0 {
				t.Errorf("the code was exchanged %d times despite the iss check", f.exchanges)
			}
		})
	}
}

func TestTokenEndpointFailures(t *testing.T) {
	s := newSetup(t)
	s.f.tokenStatus = http.StatusBadRequest
	if _, err := s.run(t, PurposeSignIn, nil); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("refused exchange = %v, want ErrTokenInvalid", err)
	}
	s.f.tokenStatus = http.StatusBadGateway
	if _, err := s.run(t, PurposeSignIn, nil); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "502") {
		t.Fatalf("token endpoint 502 = %v, want ErrUnavailable", err)
	}

	s = newSetup(t)
	authURL, state, err := s.p.Begin(context.Background(), s.store, Start{Purpose: PurposeSignIn, ClientKey: client})
	if err != nil {
		t.Fatal(err)
	}
	cb := s.f.approve(t, authURL, func(n string) issued { return issued{claims: s.goodClaims(n)} })
	s.f.srv.Close()
	if _, err := s.p.Finish(context.Background(), s.store, state, cb); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unreachable token endpoint = %v, want ErrUnavailable", err)
	}
}

func TestJWKS(t *testing.T) {
	t.Run("a failing JWKS is unavailable and its body stays out", func(t *testing.T) {
		s := newSetup(t)
		s.f.jwksStatus, s.f.jwksBody = http.StatusInternalServerError, "SECRET-JWKS-BODY"
		_, err := s.run(t, PurposeSignIn, nil)
		if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("Finish = %v, want ErrUnavailable without the body", err)
		}
	})
	t.Run("a JWKS that is not a key set", func(t *testing.T) {
		s := newSetup(t)
		s.f.jwksStatus, s.f.jwksBody = http.StatusOK, "<html>SECRET</html>"
		_, err := s.run(t, PurposeSignIn, nil)
		if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("Finish = %v, want ErrUnavailable without the body", err)
		}
	})
	t.Run("a rotated key is fetched, at most every 30 seconds", func(t *testing.T) {
		s := newSetup(t)
		if _, err := s.run(t, PurposeSignIn, nil); err != nil {
			t.Fatal(err)
		}
		next, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		s.f.mu.Lock()
		s.f.key, s.f.kid = next, "k2"
		s.f.mu.Unlock()
		_, err = s.run(t, PurposeSignIn, nil)
		if !errors.Is(err, ErrTokenInvalid) || !strings.Contains(err.Error(), "key id") {
			t.Fatalf("a new key within 30 seconds of the last fetch = %v, want ErrTokenInvalid (no refetch)", err)
		}
		s.clk.add(jwksRefreshEvery)
		if _, err := s.run(t, PurposeSignIn, nil); err != nil {
			t.Fatalf("after the refresh interval: %v", err)
		}
		if s.f.jwksFetches != 2 {
			t.Errorf("JWKS fetched %d times, want 2", s.f.jwksFetches)
		}
	})
}

func TestJWKSRefresh(t *testing.T) {
	rotate := func(s setup, kid string) {
		t.Helper()
		next, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		s.f.mu.Lock()
		s.f.key, s.f.kid = next, kid
		s.f.mu.Unlock()
	}
	t.Run("keys without a key id are fetched again when none verifies", func(t *testing.T) {
		s := newSetup(t)
		s.f.kid = ""
		if _, err := s.run(t, PurposeSignIn, nil); err != nil {
			t.Fatal(err)
		}
		rotate(s, "")
		if _, err := s.run(t, PurposeSignIn, nil); !errors.Is(err, ErrTokenInvalid) || !strings.Contains(err.Error(), "failed to verify signature") {
			t.Fatalf("a rotated kid-less key within 30 seconds = %v, want ErrTokenInvalid (no refetch)", err)
		}
		s.clk.add(jwksRefreshEvery)
		if _, err := s.run(t, PurposeSignIn, nil); err != nil {
			t.Fatalf("a rotated kid-less key after the interval: %v", err)
		}
		if s.f.jwksFetches != 2 {
			t.Errorf("JWKS fetched %d times, want 2", s.f.jwksFetches)
		}
	})
	t.Run("a failed fetch is not retried for 30 seconds", func(t *testing.T) {
		s := newSetup(t)
		s.f.jwksStatus = http.StatusServiceUnavailable
		for range 3 {
			if _, err := s.run(t, PurposeSignIn, nil); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("Finish with the JWKS down = %v, want ErrUnavailable", err)
			}
		}
		if s.f.jwksFetches != 1 {
			t.Fatalf("JWKS fetched %d times in 30 seconds, want 1", s.f.jwksFetches)
		}
		s.f.mu.Lock()
		s.f.jwksStatus = 0
		s.f.mu.Unlock()
		s.clk.add(jwksRefreshEvery)
		if _, err := s.run(t, PurposeSignIn, nil); err != nil {
			t.Fatalf("after the interval with the JWKS back: %v", err)
		}
	})
	t.Run("a failed refresh keeps the last good keys", func(t *testing.T) {
		s := newSetup(t)
		if _, err := s.run(t, PurposeSignIn, nil); err != nil {
			t.Fatal(err)
		}
		s.f.mu.Lock()
		s.f.jwksStatus = http.StatusInternalServerError
		s.f.mu.Unlock()
		s.clk.add(jwksRefreshEvery)
		// A token from a key the set lacks makes it refresh; the refresh
		// fails, and a token from the old key still verifies.
		saved := s.f.key
		rotate(s, "k9")
		if _, err := s.run(t, PurposeSignIn, nil); !errors.Is(err, ErrTokenInvalid) {
			t.Fatalf("unknown key with the refresh failing = %v, want ErrTokenInvalid", err)
		}
		s.f.mu.Lock()
		s.f.key, s.f.kid = saved, "k1"
		s.f.mu.Unlock()
		if _, err := s.run(t, PurposeSignIn, nil); err != nil {
			t.Fatalf("the cached key after a failed refresh: %v", err)
		}
	})
}

// One fetch serves every waiter, and a waiter that gives up does not fail
// the others.
func TestJWKSSingleFetch(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	fetches := 0
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		fetches++
		mu.Unlock()
		<-release
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Use: "sig"}}})
	}))
	defer srv.Close()
	k := &keySet{url: srv.URL, client: noRedirects(srv.Client()), now: time.Now}

	impatient, cancel := context.WithCancel(context.Background())
	gaveUp := make(chan error, 1)
	go func() {
		_, err := k.get(impatient, false)
		gaveUp <- err
	}()
	waited := make(chan error, 1)
	var got []jose.JSONWebKey
	go func() {
		keys, err := k.get(context.Background(), false)
		got = keys
		waited <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-gaveUp; !errors.Is(err, ErrUnavailable) {
		t.Fatalf("the caller that gave up = %v, want ErrUnavailable", err)
	}
	close(release)
	if err := <-waited; err != nil || len(got) != 1 {
		t.Fatalf("the caller that waited = %d keys, %v; want the fetched key", len(got), err)
	}
	mu.Lock()
	defer mu.Unlock()
	if fetches != 1 {
		t.Errorf("JWKS fetched %d times, want 1", fetches)
	}
}

func TestCallbackFromQuery(t *testing.T) {
	cb, err := CallbackFromQuery(url.Values{"state": {"s"}, "code": {"c"}, "iss": {"https://idp.example"}})
	if err != nil || cb.State != "s" || cb.Code != "c" || cb.Iss != "https://idp.example" {
		t.Fatalf("CallbackFromQuery = %+v, %v", cb, err)
	}
	for _, k := range []string{"state", "code", "error", "iss"} {
		if _, err := CallbackFromQuery(url.Values{k: {"a", "b"}}); !errors.Is(err, ErrStateInvalid) {
			t.Errorf("%s twice = %v, want ErrStateInvalid", k, err)
		}
	}
}

func TestProviderErrorIsTruncated(t *testing.T) {
	s := newSetup(t)
	_, state, err := s.p.Begin(context.Background(), s.store, Start{Purpose: PurposeSignIn, ClientKey: client})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.p.Finish(context.Background(), s.store, state, Callback{State: state, Error: strings.Repeat("x", 5000)})
	if !errors.Is(err, ErrProviderError) || len(err.Error()) > 200 {
		t.Fatalf("Finish = %d bytes of error, want ErrProviderError cut short", len(err.Error()))
	}
}

func TestNormalizeIssuer(t *testing.T) {
	ok := map[string]string{
		"https://idp.example":               "https://idp.example",
		"https://idp.example/":              "https://idp.example",
		" https://kc.example/realms/main/ ": "https://kc.example/realms/main",
		"http://localhost:8080/realms/dev":  "http://localhost:8080/realms/dev",
		"http://127.0.0.1:9000":             "http://127.0.0.1:9000",
		"http://[::1]:9000/":                "http://[::1]:9000",
		"https://tenant.us.auth0.com/":      "https://tenant.us.auth0.com",
	}
	for in, want := range ok {
		got, err := NormalizeIssuer(in)
		if err != nil || got != want {
			t.Errorf("NormalizeIssuer(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for in, want := range map[string]error{
		"":                             ErrConfig,
		"idp.example":                  ErrConfig,
		"https://idp.example?tenant=a": ErrConfig,
		"https://idp.example#x":        ErrConfig,
		"https://user:pw@idp.example":  ErrConfig,
		"http://idp.example":           ErrInsecureEndpoint,
		"http://192.168.1.10:8080":     ErrInsecureEndpoint,
		"ftp://idp.example":            ErrInsecureEndpoint,
		"https://*.idp.example":        ErrConfig,
		"https://idp.example,evil.com": ErrConfig,
		"https://idp.example;x":        ErrConfig,
		"https://idp.example:44a3":     ErrConfig,
		"https://idp.example:":         ErrConfig,
		"https://[idp.example]":        ErrConfig,
		"https://[idp.example]:443":    ErrConfig,
	} {
		if _, err := NormalizeIssuer(in); !errors.Is(err, want) {
			t.Errorf("NormalizeIssuer(%q) = %v, want %v", in, err, want)
		}
	}
}

func TestDiscovery(t *testing.T) {
	ctx := context.Background()
	discover := func(f *fakeIssuer, issuer string) (*Provider, error) {
		return Discover(ctx, Config{Issuer: issuer, ClientID: clientID, ClientSecret: secret, PublicURL: "https://gitstack.example/"},
			Options{HTTPClient: f.srv.Client()})
	}

	t.Run("a trailing slash on either side is ignored, and the token must match the document", func(t *testing.T) {
		f := newFakeIssuer(t, true)
		f.docIssuer = f.url() + "/"
		p, err := discover(f, f.url())
		if err != nil {
			t.Fatalf("Discover: %v", err)
		}
		if p.Issuer() != f.url() {
			t.Errorf("Issuer() = %q, want it without the slash", p.Issuer())
		}
		if p.RedirectURL() != "https://gitstack.example/auth/oidc/callback" {
			t.Errorf("RedirectURL() = %q", p.RedirectURL())
		}
		s := setup{f: f, p: p, store: NewPendingStore(time.Now), clk: &clock{t: time.Now()}}
		if _, err := s.run(t, PurposeSignIn, nil); err != nil {
			t.Fatalf("token with the document's issuer: %v", err)
		}
		if _, err := s.run(t, PurposeSignIn, func(c map[string]any) { c["iss"] = f.url() }); !errors.Is(err, ErrTokenInvalid) {
			t.Fatalf("token with the slash dropped = %v, want ErrTokenInvalid", err)
		}
		if _, err := discover(f, f.url()+"/"); err != nil {
			t.Fatalf("Discover with the slash configured: %v", err)
		}
	})
	t.Run("another issuer", func(t *testing.T) {
		f := newFakeIssuer(t, true)
		f.docIssuer = "https://evil.example"
		if _, err := discover(f, f.url()); !errors.Is(err, ErrIssuerMismatch) {
			t.Fatalf("Discover = %v, want ErrIssuerMismatch", err)
		}
	})
	for _, ep := range []string{"authorization_endpoint", "token_endpoint", "jwks_uri", "userinfo_endpoint"} {
		t.Run(ep+" over http", func(t *testing.T) {
			f := newFakeIssuer(t, true)
			f.doc[ep] = "http://idp.example/x"
			if _, err := discover(f, f.url()); !errors.Is(err, ErrInsecureEndpoint) {
				t.Fatalf("Discover = %v, want ErrInsecureEndpoint", err)
			}
		})
	}
	t.Run("an endpoint whose host is not a plain name", func(t *testing.T) {
		f := newFakeIssuer(t, true)
		f.doc["authorization_endpoint"] = "https://*.idp.example/authorize"
		if _, err := discover(f, f.url()); !errors.Is(err, ErrConfig) {
			t.Fatalf("Discover = %v, want ErrConfig", err)
		}
	})
	t.Run("a missing endpoint", func(t *testing.T) {
		f := newFakeIssuer(t, true)
		f.doc["jwks_uri"] = "-"
		if _, err := discover(f, f.url()); !errors.Is(err, ErrDiscovery) {
			t.Fatalf("Discover = %v, want ErrDiscovery", err)
		}
	})
	t.Run("http on this machine is allowed", func(t *testing.T) {
		f := newFakeIssuer(t, false)
		p, err := discover(f, f.url())
		if err != nil {
			t.Fatalf("Discover over http on loopback: %v", err)
		}
		s := setup{f: f, p: p, store: NewPendingStore(time.Now), clk: &clock{t: time.Now()}}
		if _, err := s.run(t, PurposeSignIn, nil); err != nil {
			t.Fatalf("sign-in over http on loopback: %v", err)
		}
	})
	t.Run("only symmetric algorithms", func(t *testing.T) {
		f := newFakeIssuer(t, true)
		f.doc["id_token_signing_alg_values_supported"] = []string{"HS256", "none"}
		if _, err := discover(f, f.url()); !errors.Is(err, ErrDiscovery) {
			t.Fatalf("Discover = %v, want ErrDiscovery", err)
		}
	})
	t.Run("no PKCE S256", func(t *testing.T) {
		f := newFakeIssuer(t, true)
		f.doc["code_challenge_methods_supported"] = []string{"plain"}
		if _, err := discover(f, f.url()); !errors.Is(err, ErrDiscovery) {
			t.Fatalf("Discover = %v, want ErrDiscovery", err)
		}
	})
	t.Run("errors never carry the body", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("SECRET-INTERNAL-BODY"))
		}))
		defer srv.Close()
		_, err := Discover(ctx, Config{Issuer: srv.URL, ClientID: clientID, PublicURL: "https://gitstack.example"},
			Options{HTTPClient: srv.Client()})
		if !errors.Is(err, ErrDiscovery) || strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("Discover = %v, want ErrDiscovery without the body", err)
		}
	})
	t.Run("not JSON", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("<html>SECRET</html>"))
		}))
		defer srv.Close()
		_, err := Discover(ctx, Config{Issuer: srv.URL, ClientID: clientID, PublicURL: "https://gitstack.example"},
			Options{HTTPClient: srv.Client()})
		if !errors.Is(err, ErrDiscovery) || strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("Discover = %v, want ErrDiscovery without the body", err)
		}
	})
	t.Run("too large", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"issuer":"` + strings.Repeat("a", maxDiscoveryBytes) + `"}`))
		}))
		defer srv.Close()
		if _, err := Discover(ctx, Config{Issuer: srv.URL, ClientID: clientID, PublicURL: "https://gitstack.example"},
			Options{HTTPClient: srv.Client()}); !errors.Is(err, ErrDiscovery) {
			t.Fatalf("Discover = %v, want ErrDiscovery", err)
		}
	})
	t.Run("a redirect is not followed", func(t *testing.T) {
		f := newFakeIssuer(t, true)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, f.url()+"/.well-known/openid-configuration", http.StatusFound)
		}))
		defer srv.Close()
		if _, err := Discover(ctx, Config{Issuer: srv.URL, ClientID: clientID, PublicURL: "https://gitstack.example"},
			Options{HTTPClient: srv.Client()}); !errors.Is(err, ErrDiscovery) {
			t.Fatalf("Discover = %v, want ErrDiscovery", err)
		}
	})
	t.Run("config", func(t *testing.T) {
		f := newFakeIssuer(t, true)
		if _, err := Discover(ctx, Config{Issuer: f.url(), PublicURL: "https://gitstack.example"}, Options{HTTPClient: f.srv.Client()}); !errors.Is(err, ErrConfig) {
			t.Errorf("no client id = %v, want ErrConfig", err)
		}
		if _, err := Discover(ctx, Config{Issuer: f.url(), ClientID: clientID}, Options{HTTPClient: f.srv.Client()}); !errors.Is(err, ErrConfig) {
			t.Errorf("no public URL = %v, want ErrConfig", err)
		}
		if _, err := Discover(ctx, Config{Issuer: f.url(), ClientID: clientID, PublicURL: "http://gitstack.example"}, Options{HTTPClient: f.srv.Client()}); !errors.Is(err, ErrInsecureEndpoint) {
			t.Errorf("an http public URL = %v, want ErrInsecureEndpoint", err)
		}
		if _, err := Discover(ctx, Config{Issuer: f.url(), ClientID: clientID, PublicURL: "http://localhost:20001"}, Options{HTTPClient: f.srv.Client()}); err != nil {
			t.Errorf("an http localhost public URL: %v", err)
		}
		p, err := Discover(ctx, Config{Issuer: f.url(), ClientID: clientID, PublicURL: "https://gitstack.example", Scopes: []string{"email"}},
			Options{HTTPClient: f.srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		authURL, _, err := p.Begin(context.Background(), NewPendingStore(time.Now), Start{Purpose: PurposeSignIn, ClientKey: client})
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(authURL)
		if u.Query().Get("scope") != "openid email" {
			t.Errorf("scope = %q, want openid added", u.Query().Get("scope"))
		}
		if p.Name() != "127.0.0.1" {
			t.Errorf("Name() = %q, want the issuer's host", p.Name())
		}
	})
}

// Peek leaves the entry for Finish; Drop removes it and hands it back.
func TestPendingPeekAndDrop(t *testing.T) {
	s := newSetup(t)
	ctx := context.Background()
	_, state, err := s.p.Begin(ctx, s.store, Start{Purpose: PurposeLink, UserULID: aliceID, Next: "/settings#sign-in"})
	if err != nil {
		t.Fatal(err)
	}
	p, ok, err := s.store.Peek(ctx, state)
	if err != nil || !ok || p.Purpose != PurposeLink || p.Next != "/settings#sign-in" || p.UserULID != aliceID {
		t.Fatalf("Peek = %+v, %v, %v", p, ok, err)
	}
	if _, ok, _ := s.store.Peek(ctx, state); !ok {
		t.Fatal("Peek consumed the entry")
	}
	if p, ok, err := s.store.Drop(ctx, state); err != nil || !ok || p.Purpose != PurposeLink {
		t.Fatalf("Drop = %+v, %v, %v; want the link back", p, ok, err)
	}
	if _, ok, _ := s.store.Peek(ctx, state); ok {
		t.Fatal("Drop left the entry")
	}
	if n, _ := s.store.Len(ctx); n != 0 {
		t.Fatalf("Len after Drop = %d", n)
	}
	if _, ok, _ := s.store.Peek(ctx, ""); ok {
		t.Fatal("Peek of no state found an entry")
	}
}

func TestPlainHost(t *testing.T) {
	for host, want := range map[string]bool{
		"idp.example":       true,
		"idp.example:8443":  true,
		"127.0.0.1:9000":    true,
		"[::1]:9000":        true,
		"[::1]":             true,
		"idp.example:":      false,
		"[idp.example]":     false,
		"[idp.example]:443": false,
		"*.idp.example":     false,
		"a,b.example":       false,
		"idp.example:44a":   false,
		"":                  false,
	} {
		if got := PlainHost(host); got != want {
			t.Errorf("PlainHost(%q) = %v; want %v", host, got, want)
		}
	}
}

// TestGoogleReauth: Google takes no fresh-sign-in request and leaves
// auth_time out, so a re-authentication through it asks for the account
// picker instead of prompt=login and max_age=0, and passes without a
// recent auth_time. Every other provider keeps the fresh sign-in.
func TestGoogleReauth(t *testing.T) {
	s := newSetup(t)
	s.p.issuer = GoogleIssuer
	now := s.clk.now()
	for name, edit := range map[string]func(c map[string]any){
		"no auth_time":     nil,
		"an old auth_time": func(c map[string]any) { c["auth_time"] = now.Add(-time.Hour).Unix() },
	} {
		t.Run(name, func(t *testing.T) {
			authURL, state, err := s.p.Begin(context.Background(), s.store, Start{Purpose: PurposeReauth, UserULID: aliceID})
			if err != nil {
				t.Fatal(err)
			}
			u, _ := url.Parse(authURL)
			if q := u.Query(); q.Get("prompt") != "select_account" || q.Has("max_age") {
				t.Errorf("Google re-authentication URL = %s, want prompt=select_account and no max_age", authURL)
			}
			cb := s.f.approve(t, authURL, func(nonce string) issued {
				cl := s.goodClaims(nonce)
				if edit != nil {
					edit(cl)
				}
				return issued{claims: cl}
			})
			res, err := s.p.Finish(context.Background(), s.store, state, cb)
			if err != nil {
				t.Fatalf("Finish = %v, want success", err)
			}
			if res.Purpose != PurposeReauth || res.UserULID != aliceID || res.Issuer != GoogleIssuer {
				t.Errorf("Finish = %+v, want alice's re-authentication through Google", res)
			}
		})
	}
}

// Google's issuer with no GITSTACK_OIDC_NAME is labelled Google, so its
// button reads "Sign in with Google" and draws Google's mark.
func TestLabelGoogle(t *testing.T) {
	for _, c := range []struct {
		cfg  Config
		want string
	}{
		{Config{Issuer: "https://accounts.google.com"}, "Google"},
		{Config{Issuer: "https://accounts.google.com/"}, "Google"},
		{Config{Issuer: "https://accounts.google.com", Name: "Work Google"}, "Work Google"},
		{Config{Issuer: "https://sso.acme.example"}, "sso.acme.example"},
	} {
		if got := Label(c.cfg); got != c.want {
			t.Errorf("Label(%+v) = %q, want %q", c.cfg, got, c.want)
		}
	}
}
