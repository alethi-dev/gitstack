// Package fakegithub stands in for GitHub's side of "Sign in with GitHub"
// (the OAuth app, not the GitHub App), for the local sandbox and the
// browser e2e: an authorize page where a person, or a test, picks which
// GitHub account signs in, the code exchange, and GET /user and
// /user/emails for that account. It also stands in for registering a
// GitHub App from a manifest, the setup wizard's Connect GitHub
// (manifest.go).
//
// The server serves it under Path on its own listener, ahead of every
// middleware (httpapi.Server.UseLocalGitHubOAuth), and only with
// GITSTACK_GH_OAUTH_MODE=local, which needs GITSTACK_DEV_AUTH (config and
// check-config refuse it otherwise). The browser reaches the authorize
// page there; the server's own calls, the code exchange and the API, never
// leave the process: Transport answers them from Handler.
package fakegithub

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
)

// Path is where the stand-in answers on the server.
const Path = "/_dev/github"

// apiHost is the host of the server's own calls, which Transport answers
// in-process; it never resolves.
const apiHost = "http://github.invalid"

// The client the stand-in knows when Options name none.
const (
	DefaultClientID     = "gitstack-local"
	DefaultClientSecret = "gitstack-local-secret"
)

// Account is a GitHub account that can sign in.
type Account struct {
	ID    int64
	Login string
	Name  string
	// PublicEmail is the profile's public email, "" for none (GitHub's
	// default).
	PublicEmail string
	// Emails are the account's verified emails; the first is the primary.
	Emails []string
	// Unverified are emails on the account GitHub has not verified.
	Unverified []string
}

// DefaultAccounts are the accounts the sandbox's page offers from the
// start.
var DefaultAccounts = []Account{
	{ID: 1001, Login: "octo-dev", Name: "Octo Dev", Emails: []string{"octo-dev@example.com"}},
	{ID: 1002, Login: "octo-reviewer", Name: "Octo Reviewer", Emails: []string{"octo-reviewer@example.com", "reviewer@work.example"}},
}

// Options configure the stand-in.
type Options struct {
	// ClientID and ClientSecret are the one OAuth app it knows; ""
	// uses DefaultClientID and DefaultClientSecret.
	ClientID     string
	ClientSecret string
	// CallbackURL is the only redirect_uri it sends people back to, as
	// GitHub holds an app to its callback URL. New requires it, so the
	// page never redirects anywhere else.
	CallbackURL string
	// Accounts are offered on the page from the start, in order.
	Accounts []Account
}

// GitHub is a running stand-in.
type GitHub struct {
	opts Options
	mux  *http.ServeMux

	mu sync.Mutex
	// accounts are the accounts the page offers: the starting ones, then
	// every one that signed in, in order.
	accounts []Account
	codes    map[string]grant
	tokens   map[string]int64
	nextID   int64
	// manifests are Apps the new-app page made, by code, until converted
	// (manifest.go).
	manifests map[string]manifestApp
}

// grant is a code the stand-in issued: the redirect it was for and the
// account approved.
type grant struct {
	redirectURI string
	accountID   int64
}

// New returns a stand-in.
func New(opts Options) (*GitHub, error) {
	if u, err := url.Parse(opts.CallbackURL); err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("fakegithub: the callback URL %q is not an absolute URL", opts.CallbackURL)
	}
	if opts.ClientID == "" {
		opts.ClientID = DefaultClientID
	}
	if opts.ClientSecret == "" {
		opts.ClientSecret = DefaultClientSecret
	}
	// New accounts' ids start at the clock's seconds, so after a restart
	// they start above the ids the last run handed out, unless it handed
	// out more of them than it ran seconds. An id typed on the page is the
	// typist's to keep apart.
	g := &GitHub{opts: opts, codes: map[string]grant{}, tokens: map[string]int64{}, nextID: time.Now().Unix()}
	for _, a := range opts.Accounts {
		g.remember(a)
	}
	g.mux = http.NewServeMux()
	g.mux.HandleFunc("GET "+Path+"/login/oauth/authorize", g.authorizePage)
	g.mux.HandleFunc("POST "+Path+"/login/oauth/authorize", g.authorizeAnswer)
	g.mux.HandleFunc("POST "+Path+"/login/oauth/access_token", g.token)
	g.mux.HandleFunc("GET "+Path+"/api/user", g.user)
	g.mux.HandleFunc("GET "+Path+"/api/user/emails", g.emails)
	g.registerManifest()
	return g, nil
}

// Handler serves every path under Path.
func (g *GitHub) Handler() http.Handler { return g.mux }

// Transport answers the server's calls to Endpoints' token and API URLs
// from Handler, in-process.
func (g *GitHub) Transport() http.RoundTripper { return transport{g.mux} }

// Endpoints are the stand-in's addresses for githuboauth.Config. The
// authorize URL is a path, so the browser stays on whichever host it
// reached the server by.
func (g *GitHub) Endpoints() githuboauth.Endpoints {
	return githuboauth.Endpoints{
		AuthorizeURL: Path + "/login/oauth/authorize",
		TokenURL:     apiHost + Path + "/login/oauth/access_token",
		APIBaseURL:   apiHost + Path + "/api",
		Transport:    g.Transport(),
	}
}

// ClientID is the OAuth app the stand-in knows.
func (g *GitHub) ClientID() string { return g.opts.ClientID }

// ClientSecret is that app's secret.
func (g *GitHub) ClientSecret() string { return g.opts.ClientSecret }

// Accounts are the accounts the page offers now.
func (g *GitHub) Accounts() []Account {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]Account(nil), g.accounts...)
}

// Approve answers the authorize request at authURL as the person signing
// in as a would, without a browser: it returns the callback URL the page
// would send them to, with a code for a.
func (g *GitHub) Approve(authURL string, a Account) (string, error) {
	q, err := authorizeQuery(authURL)
	if err != nil {
		return "", err
	}
	if err := g.checkRequest(q); err != nil {
		return "", err
	}
	return g.approve(q, a)
}

// Deny answers the authorize request at authURL as a person who
// cancelled: the callback URL with error=access_denied.
func (g *GitHub) Deny(authURL string) (string, error) {
	q, err := authorizeQuery(authURL)
	if err != nil {
		return "", err
	}
	if err := g.checkRequest(q); err != nil {
		return "", err
	}
	return callback(q, url.Values{"error": {"access_denied"}})
}

// authorizeQuery is the query of the stand-in's authorize URL.
func authorizeQuery(authURL string) (url.Values, error) {
	u, err := url.Parse(authURL)
	if err != nil {
		return nil, err
	}
	if u.Path != Path+"/login/oauth/authorize" {
		return nil, fmt.Errorf("fakegithub: %s is not the authorize URL", authURL)
	}
	return u.Query(), nil
}

// checkRequest refuses an authorize request for another app, another
// callback or without a state, as GitHub would.
func (g *GitHub) checkRequest(q url.Values) error {
	switch {
	case q.Get("client_id") != g.opts.ClientID:
		return fmt.Errorf("fakegithub: unknown client_id %q", q.Get("client_id"))
	case q.Get("redirect_uri") != g.opts.CallbackURL:
		return fmt.Errorf("fakegithub: redirect_uri %q is not the app's callback URL", q.Get("redirect_uri"))
	case q.Get("state") == "":
		return errors.New("fakegithub: no state")
	}
	return nil
}

// approve remembers a (a new account, or a known one's new details),
// issues a code for it under the request q and returns the callback URL.
func (g *GitHub) approve(q url.Values, a Account) (string, error) {
	a.Login = strings.TrimSpace(a.Login)
	if a.Login == "" {
		return "", errors.New("fakegithub: an account needs a login")
	}
	code, err := randomToken()
	if err != nil {
		return "", err
	}
	g.mu.Lock()
	a = g.rememberLocked(a)
	g.codes[code] = grant{redirectURI: q.Get("redirect_uri"), accountID: a.ID}
	g.mu.Unlock()
	return callback(q, url.Values{"code": {code}})
}

// remember adds a to the accounts the page offers.
func (g *GitHub) remember(a Account) Account {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.rememberLocked(a)
}

// rememberLocked adds a, or replaces the account with its id. An account
// with no id takes the id of the known account with its login, else a new
// one.
func (g *GitHub) rememberLocked(a Account) Account {
	if a.ID == 0 {
		for _, k := range g.accounts {
			if strings.EqualFold(k.Login, a.Login) {
				a.ID = k.ID
				break
			}
		}
	}
	if a.ID == 0 {
		a.ID = g.nextID
	}
	if a.ID >= g.nextID {
		g.nextID = a.ID + 1
	}
	for i, k := range g.accounts {
		if k.ID == a.ID {
			g.accounts[i] = a
			return a
		}
	}
	g.accounts = append(g.accounts, a)
	return a
}

// account is the known account with id.
func (g *GitHub) account(id int64) (Account, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, a := range g.accounts {
		if a.ID == id {
			return a, true
		}
	}
	return Account{}, false
}

// callback is the request's redirect_uri with its state and params.
func callback(q, params url.Values) (string, error) {
	ru, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || ru.Host == "" {
		return "", fmt.Errorf("fakegithub: bad redirect_uri %q", q.Get("redirect_uri"))
	}
	out := ru.Query()
	for k, v := range params {
		out[k] = v
	}
	out.Set("state", q.Get("state"))
	ru.RawQuery = out.Encode()
	return ru.String(), nil
}

// requestFields are the authorize request's params the page's forms carry.
var requestFields = []string{"client_id", "redirect_uri", "scope", "state", "login"}

// authorizePage is the page a person answers: one of the known accounts,
// another one typed in, or cancel.
func (g *GitHub) authorizePage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := pageData{Hidden: map[string]string{}, Hint: q.Get("login"), Accounts: g.Accounts()}
	for _, k := range requestFields {
		if v := q.Get(k); v != "" {
			d.Hidden[k] = v
		}
	}
	if err := g.checkRequest(q); err != nil {
		d.Err = strings.TrimPrefix(err.Error(), "fakegithub: ")
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = page.Execute(w, d)
}

// authorizeAnswer is the page's forms: a known account (account=<id>),
// the one typed in, or cancel.
func (g *GitHub) authorizeAnswer(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	q := url.Values{}
	for _, k := range requestFields {
		if v := r.PostForm.Get(k); v != "" {
			q.Set(k, v)
		}
	}
	if err := g.checkRequest(q); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var to string
	var err error
	switch r.PostForm.Get("answer") {
	case "cancel":
		to, err = callback(q, url.Values{"error": {"access_denied"}})
	case "account":
		id, _ := strconv.ParseInt(r.PostForm.Get("account"), 10, 64)
		a, ok := g.account(id)
		if !ok {
			http.Error(w, "fakegithub: no such account", http.StatusBadRequest)
			return
		}
		to, err = g.approve(q, a)
	default:
		a := Account{
			Login:      r.PostForm.Get("login_as"),
			Name:       strings.TrimSpace(r.PostForm.Get("name")),
			Emails:     splitList(r.PostForm.Get("emails")),
			Unverified: splitList(r.PostForm.Get("unverified")),
		}
		if v := strings.TrimSpace(r.PostForm.Get("id")); v != "" {
			a.ID, err = strconv.ParseInt(v, 10, 64)
			if err != nil || a.ID <= 0 {
				http.Error(w, "fakegithub: the user ID is a positive number", http.StatusBadRequest)
				return
			}
		}
		to, err = g.approve(q, a)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// splitList splits a field on commas and spaces.
func splitList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t' })
}

// token is the code exchange: the app by form fields or basic auth, and
// the code once, for the redirect it was issued to.
func (g *GitHub) token(w http.ResponseWriter, r *http.Request) {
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
	if subtle.ConstantTimeCompare([]byte(id), []byte(g.opts.ClientID)) != 1 ||
		subtle.ConstantTimeCompare([]byte(secret), []byte(g.opts.ClientSecret)) != 1 {
		refuse(http.StatusUnauthorized, "incorrect_client_credentials")
		return
	}
	code := r.PostForm.Get("code")
	g.mu.Lock()
	gr, found := g.codes[code]
	delete(g.codes, code)
	g.mu.Unlock()
	if !found || (r.PostForm.Get("redirect_uri") != "" && r.PostForm.Get("redirect_uri") != gr.redirectURI) {
		refuse(http.StatusBadRequest, "bad_verification_code")
		return
	}
	tok, err := randomToken()
	if err != nil {
		refuse(http.StatusInternalServerError, "server_error")
		return
	}
	tok = "gho_local_" + tok
	g.mu.Lock()
	g.tokens[tok] = gr.accountID
	g.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]string{
		"access_token": tok, "token_type": "bearer", "scope": "read:user,user:email",
	})
}

// bearer is the account the request's token names.
func (g *GitHub) bearer(r *http.Request) (Account, bool) {
	h := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(h, "Bearer ")
	if !ok {
		tok, ok = strings.CutPrefix(h, "token ")
	}
	if !ok || tok == "" {
		return Account{}, false
	}
	g.mu.Lock()
	id, found := g.tokens[tok]
	g.mu.Unlock()
	if !found {
		return Account{}, false
	}
	return g.account(id)
}

// unauthorized is GitHub's answer to a missing or unknown token.
func unauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
}

// user is GET /user.
func (g *GitHub) user(w http.ResponseWriter, r *http.Request) {
	a, ok := g.bearer(r)
	if !ok {
		unauthorized(w)
		return
	}
	body := map[string]any{"id": a.ID, "login": a.Login, "name": nil, "email": nil, "avatar_url": ""}
	if a.Name != "" {
		body["name"] = a.Name
	}
	if a.PublicEmail != "" {
		body["email"] = a.PublicEmail
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// ghEmail is one entry of GET /user/emails.
type ghEmail struct {
	Email      string  `json:"email"`
	Primary    bool    `json:"primary"`
	Verified   bool    `json:"verified"`
	Visibility *string `json:"visibility"`
}

// emails is GET /user/emails: the verified emails, the first primary,
// then the unverified ones.
func (g *GitHub) emails(w http.ResponseWriter, r *http.Request) {
	a, ok := g.bearer(r)
	if !ok {
		unauthorized(w)
		return
	}
	out := []ghEmail{}
	for i, e := range a.Emails {
		out = append(out, ghEmail{Email: e, Primary: i == 0, Verified: true})
	}
	for _, e := range a.Unverified {
		out = append(out, ghEmail{Email: e})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// transport serves a request from h in-process.
type transport struct{ h http.Handler }

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	w := &response{header: http.Header{}}
	t.h.ServeHTTP(w, r.Clone(r.Context()))
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return &http.Response{
		Status:     fmt.Sprintf("%d %s", w.status, http.StatusText(w.status)),
		StatusCode: w.status,
		Proto:      "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:        w.header,
		Body:          io.NopCloser(bytes.NewReader(w.body.Bytes())),
		ContentLength: int64(w.body.Len()),
		Request:       r,
	}, nil
}

// response is the http.ResponseWriter transport hands the handler: what
// it wrote, kept for the http.Response.
type response struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (w *response) Header() http.Header { return w.header }

func (w *response) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *response) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.body.Write(b)
}

func randomToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// pageData is the authorize page.
type pageData struct {
	Hidden   map[string]string
	Hint     string
	Accounts []Account
	Err      string
}

var page = template.Must(template.New("authorize").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Local GitHub sign-in</title>
<style>
body{font:14px system-ui,sans-serif;background:#f4f4f5;color:#18181b;margin:0;padding:32px 16px}
main{max-width:420px;margin:0 auto;background:#fff;border:1px solid #d4d4d8;border-radius:6px;padding:20px}
h1{font-size:16px;margin:0 0 4px}h2{font-size:13px;margin:20px 0 8px}p{margin:0 0 12px;color:#52525b}
form{margin:0}.acct{display:flex;align-items:center;justify-content:space-between;gap:12px;border-top:1px solid #e4e4e7;padding:10px 0}
.acct span{display:flex;flex-direction:column;gap:2px;min-width:0}.acct small{color:#71717a;font:12px ui-monospace,monospace;overflow-wrap:anywhere}
label{display:block;font-size:12px;font-weight:600;margin:12px 0 4px}
input[type=text]{width:100%;box-sizing:border-box;height:32px;padding:0 8px;border:1px solid #d4d4d8;border-radius:3px;font:13px ui-monospace,monospace}
.row{display:flex;gap:8px;margin-top:16px}button{height:32px;padding:0 14px;border-radius:3px;border:1px solid #d4d4d8;background:#fff;font:600 13px system-ui;cursor:pointer}
button.primary{background:#1f883d;border-color:#1f883d;color:#fff}.err{color:#b91c1c}
</style></head><body><main>
<h1>Local GitHub</h1>
<p>Pick the GitHub account that signs in to GitStack. This is the sandbox's stand-in; nothing here reaches github.com.</p>
{{if .Hint}}<p data-login-hint>GitStack suggested @{{.Hint}}.</p>{{end}}
{{if .Err}}<p class="err" role="alert">{{.Err}}</p>{{else}}
{{if .Accounts}}<h2>Accounts</h2>
{{range .Accounts}}<form method="post" class="acct">
{{range $k, $v := $.Hidden}}<input type="hidden" name="{{$k}}" value="{{$v}}">{{end}}
<input type="hidden" name="answer" value="account"><input type="hidden" name="account" value="{{.ID}}">
<span><strong>@{{.Login}}</strong><small>id {{.ID}}{{range .Emails}} · {{.}}{{end}}</small></span>
<button type="submit" aria-label="Continue as @{{.Login}}">Continue</button>
</form>{{end}}{{end}}
<h2>Another account</h2>
<form method="post">
{{range $k, $v := .Hidden}}<input type="hidden" name="{{$k}}" value="{{$v}}">{{end}}
<label for="login_as">Login</label><input id="login_as" name="login_as" type="text" value="{{.Hint}}" required autocomplete="off">
<label for="id">User ID</label><input id="id" name="id" type="text" inputmode="numeric" placeholder="the known one for this login, or a new one" autocomplete="off">
<label for="name">Name</label><input id="name" name="name" type="text" autocomplete="off">
<label for="emails">Verified emails</label><input id="emails" name="emails" type="text" placeholder="first is primary, comma separated" autocomplete="off">
<label for="unverified">Unverified emails</label><input id="unverified" name="unverified" type="text" autocomplete="off">
<div class="row"><button type="submit" name="answer" value="new" class="primary">Authorize</button><button type="submit" name="answer" value="cancel" formnovalidate>Cancel</button></div>
</form>{{end}}
</main></body></html>`))
