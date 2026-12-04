// Package oidctest is a fake OpenID provider for tests, the browser e2e and
// a hand-driven sandbox: discovery, a JWKS, an authorization page a person
// (or a test) answers, and a token endpoint that checks the client and
// PKCE and answers with an RS256 ID token for the account approved.
//
// It is plain HTTP on 127.0.0.1 by default, which identity/oidc's HTTPS
// rule allows for a loopback issuer, or HTTPS with a certificate the
// caller gives (Options.Certificate). Nothing in the server imports it.
package oidctest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// Options configure the fake provider.
type Options struct {
	// ClientID and ClientSecret are the one client the provider knows;
	// "" uses DefaultClientID and DefaultClientSecret.
	ClientID     string
	ClientSecret string
	// Listener, when set, is where the provider serves; nil listens on a
	// free port on 127.0.0.1.
	Listener net.Listener
	// Certificate, when set, serves HTTPS with it; nil serves plain HTTP.
	Certificate *tls.Certificate
	// IssParam sends RFC 9207's iss on every authorization response and
	// says so in the discovery document.
	IssParam bool
	// Now is the clock for the ID tokens; nil is time.Now.
	Now func() time.Time
}

// The client a provider made with zero Options knows.
const (
	DefaultClientID     = "gitstack-test"
	DefaultClientSecret = "gitstack-test-secret"
)

// Account is who signs in at the provider: the ID token's claims.
type Account struct {
	Subject           string
	PreferredUsername string
	Name              string
	Email             string
	EmailVerified     bool
	// AuthTime is when the person signed in at the provider; zero is now.
	AuthTime time.Time
	// NoAuthTime leaves auth_time out of the ID token, as a provider that
	// does not send it would.
	NoAuthTime bool
}

// Issuer is a running fake provider.
type Issuer struct {
	srv          *httptest.Server
	clientID     string
	clientSecret string
	issParam     bool
	now          func() time.Time
	key          *rsa.PrivateKey

	mu    sync.Mutex
	codes map[string]grant
	// last is the most recent authorization request's query.
	last url.Values
}

// grant is a code the provider issued: the request it answers and the
// account approved.
type grant struct {
	challenge string
	nonce     string
	account   Account
}

// New starts a provider. Close it when done.
func New(opts Options) (*Issuer, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("oidctest: key: %w", err)
	}
	i := &Issuer{
		clientID: opts.ClientID, clientSecret: opts.ClientSecret, issParam: opts.IssParam,
		now: opts.Now, key: key, codes: map[string]grant{},
	}
	if i.clientID == "" {
		i.clientID = DefaultClientID
	}
	if i.clientSecret == "" {
		i.clientSecret = DefaultClientSecret
	}
	if i.now == nil {
		i.now = time.Now
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", i.discovery)
	mux.HandleFunc("GET /jwks", i.jwks)
	mux.HandleFunc("GET /authorize", i.authorizePage)
	mux.HandleFunc("POST /authorize", i.authorizeAnswer)
	mux.HandleFunc("POST /token", i.token)
	i.srv = httptest.NewUnstartedServer(mux)
	if opts.Listener != nil {
		_ = i.srv.Listener.Close()
		i.srv.Listener = opts.Listener
	}
	if opts.Certificate != nil {
		i.srv.TLS = &tls.Config{Certificates: []tls.Certificate{*opts.Certificate}, MinVersion: tls.VersionTLS12}
		i.srv.StartTLS()
	} else {
		i.srv.Start()
	}
	return i, nil
}

// URL is the issuer, as the discovery document names it.
func (i *Issuer) URL() string { return i.srv.URL }

// ClientID is the client the provider knows.
func (i *Issuer) ClientID() string { return i.clientID }

// ClientSecret is that client's secret.
func (i *Issuer) ClientSecret() string { return i.clientSecret }

// Client is an HTTP client that trusts the provider (for HTTPS with
// httptest's own certificate) and reaches it.
func (i *Issuer) Client() *http.Client { return i.srv.Client() }

// Close stops the provider.
func (i *Issuer) Close() { i.srv.Close() }

// LastAuthorization is the most recent authorization request's query
// (prompt, max_age, scope, ...), nil before the first.
func (i *Issuer) LastAuthorization() url.Values {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.last
}

// Approve answers the authorization request at authURL as the person
// signing in as a would, without a browser: it returns the callback URL
// the provider would redirect to, with a code for a.
func (i *Issuer) Approve(authURL string, a Account) (string, error) {
	q, err := i.request(authURL)
	if err != nil {
		return "", err
	}
	return i.approve(q, a)
}

// Deny answers the authorization request at authURL as a person who
// declined: the callback URL with error=access_denied.
func (i *Issuer) Deny(authURL string) (string, error) {
	q, err := i.request(authURL)
	if err != nil {
		return "", err
	}
	return i.callback(q, url.Values{"error": {"access_denied"}})
}

// request checks that authURL is this provider's authorization endpoint
// and records its query.
func (i *Issuer) request(authURL string) (url.Values, error) {
	u, err := url.Parse(authURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme+"://"+u.Host != i.srv.URL || u.Path != "/authorize" {
		return nil, fmt.Errorf("oidctest: %s is not this provider's authorization endpoint", authURL)
	}
	q := u.Query()
	i.mu.Lock()
	i.last = q
	i.mu.Unlock()
	return q, nil
}

// approve issues a code for a under the request q and returns the
// callback URL.
func (i *Issuer) approve(q url.Values, a Account) (string, error) {
	if q.Get("client_id") != i.clientID {
		return "", fmt.Errorf("oidctest: unknown client %q", q.Get("client_id"))
	}
	if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		return "", errors.New("oidctest: the request is not a code flow with PKCE S256")
	}
	if a.Subject == "" {
		return "", errors.New("oidctest: an account needs a subject")
	}
	code, err := randomToken()
	if err != nil {
		return "", err
	}
	i.mu.Lock()
	i.codes[code] = grant{challenge: q.Get("code_challenge"), nonce: q.Get("nonce"), account: a}
	i.mu.Unlock()
	return i.callback(q, url.Values{"code": {code}})
}

// callback is the redirect URI with the request's state and params.
func (i *Issuer) callback(q, params url.Values) (string, error) {
	ru, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || ru.Host == "" {
		return "", fmt.Errorf("oidctest: bad redirect_uri %q", q.Get("redirect_uri"))
	}
	out := ru.Query()
	for k, v := range params {
		out[k] = v
	}
	out.Set("state", q.Get("state"))
	if i.issParam {
		out.Set("iss", i.srv.URL)
	}
	ru.RawQuery = out.Encode()
	return ru.String(), nil
}

func (i *Issuer) discovery(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                                         i.srv.URL,
		"authorization_endpoint":                         i.srv.URL + "/authorize",
		"token_endpoint":                                 i.srv.URL + "/token",
		"jwks_uri":                                       i.srv.URL + "/jwks",
		"response_types_supported":                       []string{"code"},
		"subject_types_supported":                        []string{"public"},
		"id_token_signing_alg_values_supported":          []string{"RS256"},
		"code_challenge_methods_supported":               []string{"S256"},
		"authorization_response_iss_parameter_supported": i.issParam,
	})
}

func (i *Issuer) jwks(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
		{Key: &i.key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"},
	}})
}

// authorizeFields are the request's params the page carries through its
// form.
var authorizeFields = []string{
	"response_type", "client_id", "redirect_uri", "scope", "state", "nonce",
	"code_challenge", "code_challenge_method", "prompt", "max_age", "login_hint",
}

// pageData is the authorization page.
type pageData struct {
	Hidden  map[string]string
	Account Account
	Reauth  bool
	Err     string
}

var page = template.Must(template.New("authorize").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Test provider sign-in</title>
<style>
body{font:14px system-ui,sans-serif;background:#f4f4f5;color:#18181b;margin:0;padding:32px 16px}
main{max-width:360px;margin:0 auto;background:#fff;border:1px solid #d4d4d8;border-radius:6px;padding:20px}
h1{font-size:16px;margin:0 0 4px}p{margin:0 0 16px;color:#52525b}
label{display:block;font-size:12px;font-weight:600;margin:12px 0 4px}
input[type=text],input[type=email]{width:100%;box-sizing:border-box;height:32px;padding:0 8px;border:1px solid #d4d4d8;border-radius:3px;font:13px ui-monospace,monospace}
.check{display:flex;gap:8px;align-items:center;font-weight:400}
.row{display:flex;gap:8px;margin-top:20px}button{height:32px;padding:0 14px;border-radius:3px;border:1px solid #d4d4d8;background:#fff;font:600 13px system-ui}
button[value=approve]{background:#2563eb;border-color:#2563eb;color:#fff}.err{color:#b91c1c}
</style></head><body><main>
<h1>Test provider</h1>
<p>{{if .Reauth}}Sign in again to continue.{{else}}Sign in to continue.{{end}}</p>
{{if .Err}}<p class="err">{{.Err}}</p>{{end}}
<form method="post" action="/authorize">
{{range $k, $v := .Hidden}}<input type="hidden" name="{{$k}}" value="{{$v}}">{{end}}
<label for="sub">Subject</label><input id="sub" name="sub" type="text" value="{{.Account.Subject}}" required>
<label for="preferred_username">Username</label><input id="preferred_username" name="preferred_username" type="text" value="{{.Account.PreferredUsername}}">
<label for="name">Name</label><input id="name" name="name" type="text" value="{{.Account.Name}}">
<label for="email">Email</label><input id="email" name="email" type="email" value="{{.Account.Email}}">
<label class="check"><input name="email_verified" type="checkbox" value="1"{{if .Account.EmailVerified}} checked{{end}}> Email verified</label>
<label class="check"><input name="stale" type="checkbox" value="1"> Signed in an hour ago</label>
<label class="check"><input name="no_auth_time" type="checkbox" value="1"> No auth_time</label>
<div class="row"><button type="submit" name="answer" value="approve">Approve</button><button type="submit" name="answer" value="deny">Deny</button></div>
</form></main></body></html>`))

// authorizePage is the page a person answers: the account to sign in as,
// prefilled from login_hint (its subject and username).
func (i *Issuer) authorizePage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	i.mu.Lock()
	i.last = q
	i.mu.Unlock()
	d := pageData{Hidden: map[string]string{}, Reauth: q.Get("prompt") == "login"}
	for _, k := range authorizeFields {
		if v := q.Get(k); v != "" {
			d.Hidden[k] = v
		}
	}
	if hint := q.Get("login_hint"); hint != "" {
		d.Account = Account{Subject: hint, PreferredUsername: hint}
	}
	if q.Get("client_id") != i.clientID {
		d.Err = "Unknown client."
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = page.Execute(w, d)
}

// authorizeAnswer is the page's form: approve as the account it names, or
// deny.
func (i *Issuer) authorizeAnswer(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	q := url.Values{}
	for _, k := range authorizeFields {
		if v := r.PostForm.Get(k); v != "" {
			q.Set(k, v)
		}
	}
	var to string
	var err error
	if r.PostForm.Get("answer") == "deny" {
		to, err = i.callback(q, url.Values{"error": {"access_denied"}})
	} else {
		a := Account{
			Subject:           strings.TrimSpace(r.PostForm.Get("sub")),
			PreferredUsername: strings.TrimSpace(r.PostForm.Get("preferred_username")),
			Name:              strings.TrimSpace(r.PostForm.Get("name")),
			Email:             strings.TrimSpace(r.PostForm.Get("email")),
			EmailVerified:     r.PostForm.Get("email_verified") == "1",
			NoAuthTime:        r.PostForm.Get("no_auth_time") == "1",
		}
		if r.PostForm.Get("stale") == "1" {
			a.AuthTime = i.now().Add(-time.Hour)
		}
		to, err = i.approve(q, a)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// token is the code exchange: the client by basic auth or form fields, the
// code once, and the PKCE verifier against the request's challenge.
func (i *Issuer) token(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	refuse := func(status int, code string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
	}
	if err := r.ParseForm(); err != nil {
		refuse(http.StatusBadRequest, "invalid_request")
		return
	}
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if subtle.ConstantTimeCompare([]byte(id), []byte(i.clientID)) != 1 ||
		subtle.ConstantTimeCompare([]byte(secret), []byte(i.clientSecret)) != 1 {
		refuse(http.StatusUnauthorized, "invalid_client")
		return
	}
	code := r.PostForm.Get("code")
	i.mu.Lock()
	g, found := i.codes[code]
	delete(i.codes, code)
	i.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !found || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		refuse(http.StatusBadRequest, "invalid_grant")
		return
	}
	raw, err := i.idToken(g)
	if err != nil {
		refuse(http.StatusInternalServerError, "server_error")
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "at-" + code[:8], "token_type": "Bearer", "expires_in": 60, "id_token": raw,
	})
}

// idToken signs g's ID token.
func (i *Issuer) idToken(g grant) (string, error) {
	now := i.now()
	a := g.account
	claims := map[string]any{
		"iss": i.srv.URL, "sub": a.Subject, "aud": i.clientID,
		"exp": now.Add(5 * time.Minute).Unix(), "iat": now.Unix(), "nonce": g.nonce,
	}
	if !a.NoAuthTime {
		at := a.AuthTime
		if at.IsZero() {
			at = now
		}
		claims["auth_time"] = at.Unix()
	}
	for k, v := range map[string]string{"preferred_username": a.PreferredUsername, "name": a.Name, "email": a.Email} {
		if v != "" {
			claims[k] = v
		}
	}
	if a.Email != "" {
		claims["email_verified"] = a.EmailVerified
	}
	sig, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: i.key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"))
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	obj, err := sig.Sign(payload)
	if err != nil {
		return "", err
	}
	return obj.CompactSerialize()
}

func randomToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
