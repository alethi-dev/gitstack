//go:build e2e

package e2e

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	httpserver "github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth/fakegithub"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/passkeys"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// TestSignInE2E drives sign-in end to end on servers set up as production
// is, with GitHub sign-in on the sandbox's stand-in for GitHub
// (fakegithub, through UseLocalGitHubOAuth as the sandbox wires it) and no
// dev login:
//
//   - hosted: production's shape. GITSTACK_HOSTED, GITSTACK_PASSKEY_SIGNUP,
//     open mode, passkeys and GitHub, at http://localhost:<port> (a relying
//     party needs a domain).
//
//   - allowlist and closed: GitHub sign-in in those signup modes.
//
//   - closed with passkeys: closed mode on localhost with passkeys, where an
//     unknown GitHub account can still go to an account someone has.
//
// The hosted server also runs the local GitHub App, with a GitHub account
// behind its user token that the specs choose (POST /_e2e/app-account), as
// GitHub's App names the account a token is for.
//
// The specs are signin-prod-shape.spec.ts, signin-github.spec.ts,
// signin-github-link.spec.ts, signin-github-safety.spec.ts and
// no-github.spec.ts (a passkey account's GitHub surfaces before and after
// it connects GitHub, with the App's create and import wired as
// production wires them). After them
// the test checks what the browser cannot see: the audit rows of
// Connect GitHub, and the account email a link left alone.
func TestSignInE2E(t *testing.T) {
	if _, err := exec.LookPath("bunx"); err != nil {
		t.Skip("bunx not found; skipping browser e2e")
	}
	specs := e2eSpecs(t, []string{"signin-prod-shape.spec.ts", "signin-github.spec.ts", "signin-github-link.spec.ts", "signin-github-safety.spec.ts", "no-github.spec.ts"})
	useReviewData(t)
	// Every browser here is 127.0.0.1: the specs say they are other
	// clients (X-Forwarded-For from a loopback proxy), so each test's
	// sign-ins spend an auth-tier budget of their own.
	proxies, err := clientip.ParseProxies([]string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("proxies: %v", err)
	}
	defer clientip.Use(proxies)()

	hosted := newSignInServer(t, "localhost", config.AuthConfig{SignupMode: "open", Hosted: true, PasskeySignup: true}, signInExtras{passkeys: true, githubApp: true})
	// A GitHub account that already has a GitStack account.
	if _, err := hosted.users.Create(t.Context(), users.NewGitHubUser(users.GitHubProfile{
		ID: 7701, Login: "gh-known", DisplayName: "Known", VerifiedEmails: []string{"known@example.com"},
	}, "known", "")); err != nil {
		t.Fatalf("known: %v", err)
	}
	allowlist := newSignInServer(t, "127.0.0.1", config.AuthConfig{SignupMode: "allowlist", Allowlist: []string{"gh-listed"}}, signInExtras{})
	closed := newSignInServer(t, "127.0.0.1", config.AuthConfig{SignupMode: "closed"}, signInExtras{})
	closedPasskeys := newSignInServer(t, "localhost", config.AuthConfig{SignupMode: "closed", PasskeySignup: true}, signInExtras{passkeys: true})

	runPlaywright(t, specs,
		"SIGNIN_HOSTED_URL="+hosted.url,
		"SIGNIN_HOSTED_INVITES="+strings.Join(hosted.mintInvites(t, 4), ","),
		"SIGNIN_ALLOWLIST_URL="+allowlist.url,
		"SIGNIN_CLOSED_URL="+closed.url,
		"SIGNIN_CLOSED_INVITE="+closed.mintInvites(t, 1)[0],
		"SIGNIN_SAFETY_INVITES="+strings.Join(hosted.mintInvites(t, 8), ","),
		"SIGNIN_CLOSED_PASSKEYS_URL="+closedPasskeys.url,
		"SIGNIN_CLOSED_PASSKEYS_INVITE="+closedPasskeys.mintInvites(t, 1)[0],
		"NOGITHUB_INVITE="+hosted.mintInvites(t, 1)[0],
	)
	if slices.Contains(specs, "signin-github-safety.spec.ts") {
		hosted.checkSafetyAftermath(t)
	}
}

// checkSafetyAftermath checks what signin-github-safety.spec.ts leaves on
// the hosted server that no page shows: each first Connect GitHub wrote an
// auth.method_add row for the account it connected, and a link filled no
// account email over the one the account had.
func (s *signInServer) checkSafetyAftermath(t *testing.T) {
	t.Helper()
	rows, err := adminstate.ListAudit(t.Context(), db.New(s.db), adminstate.AuditFilter{Limit: 500})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	for handle, login := range map[string]string{"conn-a": "gh-app-a", "conn-b": "gh-app-b"} {
		u, ok := s.users.ByHandle(t.Context(), handle)
		if !ok {
			t.Errorf("%s: no such account", handle)
			continue
		}
		found := false
		for _, r := range rows {
			if r.Action == "auth.method_add" && r.TargetID == u.ULID && strings.Contains(r.Args, `"login":"`+login+`"`) && strings.Contains(r.Args, `"method":"github"`) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no auth.method_add row for @%s in %+v", handle, login, rows)
		}
	}
	// Adding a signup's GitHub to an account made no account of it.
	for _, h := range []string{"gh-own-a", "gh-own-b2", "gh-own-c"} {
		if _, ok := s.users.ByHandle(t.Context(), h); ok {
			t.Errorf("the link made an account %s", h)
		}
	}
	if u, ok := s.users.ByHandle(t.Context(), "mail-a"); !ok || u.Email != "own@example.com" {
		t.Errorf("mail-a's account email = %+v; want own@example.com kept", u)
	}
}

// signInServer is one server of TestSignInE2E.
type signInServer struct {
	url string
	// appRoot is the local GitHub App's GitHub (its repositories, by
	// owner), "" without the App.
	appRoot string
	db      *sql.DB
	users   users.Store
	invites *invites.Service
	inviter *users.User
}

// signInExtras are what a server of TestSignInE2E runs beyond sign-in.
type signInExtras struct {
	// passkeys: a relying party for the server's URL.
	passkeys bool
	// githubApp: the local GitHub App, with the account e2eApp names.
	githubApp bool
}

// e2eApp is the local GitHub App as the sandbox runs it, with a GitHub
// account behind its user token: the local App names none (one token for
// everyone), GitHub's names the token's own, and Connect GitHub records
// that account and, on a first connect, adds it as GitHub sign-in. The
// specs choose the account before each connect (POST /_e2e/app-account);
// they run one at a time.
type e2eApp struct {
	githubapp.Provider
	mu      sync.Mutex
	account githubapp.UserAccount
	emails  []githubapp.UserEmail
}

func (a *e2eApp) AuthenticatedUser(ctx context.Context, token string) (githubapp.UserAccount, error) {
	a.mu.Lock()
	acct := a.account
	a.mu.Unlock()
	if acct.ID == 0 {
		return a.Provider.AuthenticatedUser(ctx, token)
	}
	return acct, nil
}

func (a *e2eApp) UserEmails(ctx context.Context, token string) ([]githubapp.UserEmail, error) {
	a.mu.Lock()
	acct, emails := a.account, a.emails
	a.mu.Unlock()
	if acct.ID == 0 {
		return a.Provider.UserEmails(ctx, token)
	}
	return emails, nil
}

// set answers POST /_e2e/app-account: {"id", "login", "emails" (verified,
// the first primary), "unverified"}.
func (a *e2eApp) set(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID         int64    `json:"id"`
		Login      string   `json:"login"`
		Emails     []string `json:"emails"`
		Unverified []string `json:"unverified"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.ID <= 0 || in.Login == "" {
		http.Error(w, "want {id, login}", http.StatusBadRequest)
		return
	}
	var emails []githubapp.UserEmail
	for i, e := range in.Emails {
		emails = append(emails, githubapp.UserEmail{Email: e, Primary: i == 0, Verified: true})
	}
	for _, e := range in.Unverified {
		emails = append(emails, githubapp.UserEmail{Email: e})
	}
	a.mu.Lock()
	a.account, a.emails = githubapp.UserAccount{ID: in.ID, Login: in.Login}, emails
	a.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// newSignInServer starts a server at http://<host>:<port> with the signup
// posture auth, GitHub sign-in on the stand-in, invites, and the extras.
// It also answers POST /_e2e/stale-session, which moves the browser's
// sign-in an hour back, past the recent-sign-in window, as a session
// signed in yesterday would be, and POST /_e2e/account-email
// ({"email"}), which sets the signed-in account's email, as an account
// made by GitHub or the OIDC provider has one.
func newSignInServer(t *testing.T, host string, auth config.AuthConfig, extras signInExtras) *signInServer {
	t.Helper()
	sqlDB := dbtest.Open(t)
	usrs := users.NewPostgresStore(sqlDB)
	rps := registry.NewPostgresStore(sqlDB)
	sess := sessions.NewStore(sqlDB)
	devs := devices.NewPostgresStore(sqlDB)
	bus := events.New()
	root := repocachetest.Root(t)
	cfg := &config.Config{RepoRoot: root, Auth: auth, Hosted: auth.Hosted}
	if extras.githubApp {
		cfg.GitHubApp = config.GitHubAppConfig{Mode: "local", LocalRepoRoot: t.TempDir()}
	}
	orgNS := registry.NewOrgNamespacePostgresStore(sqlDB)
	orgMembers := registry.NewOrgMemberPostgresStore(sqlDB)
	srv, err := httpserver.New(cfg, "srv-token", usrs, rps, sess, devs, bus)
	if err != nil {
		t.Fatalf("httpserver.New: %v", err)
	}
	srv.WithAdminDB(sqlDB)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	base := fmt.Sprintf("http://%s:%d", host, ln.Addr().(*net.TCPAddr).Port)
	if _, err := srv.UseLocalGitHubOAuth(githuboauth.Config{
		CallbackURL: base + "/auth/github/callback",
	}, []fakegithub.Account{
		{ID: 7701, Login: "gh-known", Name: "Known", Emails: []string{"known@example.com"}},
	}, githuboauth.NewPendingStore(time.Now)); err != nil {
		t.Fatalf("github stand-in: %v", err)
	}
	var app *e2eApp
	if extras.githubApp {
		local, err := githubapp.NewProvider(cfg.GitHubApp)
		if err != nil {
			t.Fatalf("github app: %v", err)
		}
		app = &e2eApp{Provider: local}
		srv.WithGitHubApp(app, githubapp.NewPendingStore(time.Now), nil)
		srv.WithOrgNamespaces(orgNS)
		srv.WithOrgMembers(orgMembers)
	}
	if extras.passkeys {
		rp, err := passkeys.New(base, "GitStack", nil)
		if err != nil {
			t.Fatalf("passkeys: %v", err)
		}
		srv.WithPasskeys(rp, auth.PasskeySignup)
	}
	inv := invites.NewService(sqlDB)
	srv.WithInvites(inv)

	opts := uiserver.Options{
		Hosted: auth.Hosted,
		Users:  usrs, Repos: rps, RepoRoot: root, Sessions: sess, Devices: devs, Bus: bus,
		Feedback:            feedback.NewPostgresStore(sqlDB),
		ReviewAggregate:     srv.LiveReviewAggregate,
		ReauthMethods:       srv.ReauthMethods,
		SignInMethods:       srv.SignInMethods,
		RecoveryCodes:       srv.RecoveryCodes(),
		GitHubOAuthEnabled:  true,
		SignupOpen:          srv.SignupOpen,
		InviteSignupMethods: srv.InviteSignupMethods,
		GitHubAppEnabled:    app != nil,
		GitHubAppMode:       cfg.GitHubApp.Mode,
		GitHubAppProvider:   providerOrNil(app),
	}
	if app != nil {
		// The App's pages as production wires them: create, import and
		// the import listing are the JSON API's, and orgs are on.
		opts.OrgNamespaces, opts.OrgMembers = orgNS, orgMembers
		opts.CreateRepo = srv.CreateRepo
		opts.CreateGitHubRepo = srv.CreateGitHubRepo
		opts.ImportGitHubRepo = srv.ImportGitHubRepo
		opts.GitHubImportListing = srv.GitHubImportListing
	}
	if err := uiserver.RegisterRoutes(srv.Router(), opts); err != nil {
		t.Fatalf("ui RegisterRoutes: %v", err)
	}

	handler := srv.Handler()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /_e2e/stale-session", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessions.CookieName)
		if err != nil {
			http.Error(w, "no session", http.StatusUnauthorized)
			return
		}
		s, ok := sess.Get(context.Background(), c.Value)
		if !ok {
			http.Error(w, "no session", http.StatusUnauthorized)
			return
		}
		s.AuthedAt = time.Now().Add(-time.Hour)
		sess.Put(r.Context(), c.Value, s)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /_e2e/account-email", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessions.CookieName)
		if err != nil {
			http.Error(w, "no session", http.StatusUnauthorized)
			return
		}
		s, ok := sess.Get(context.Background(), c.Value)
		if !ok {
			http.Error(w, "no session", http.StatusUnauthorized)
			return
		}
		var in struct {
			Email string `json:"email"`
		}
		u, found := usrs.ByULID(r.Context(), s.UserULID)
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || !found {
			http.Error(w, "want {email}", http.StatusBadRequest)
			return
		}
		u.Email = in.Email
		if err := usrs.Update(r.Context(), *u); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if app != nil {
		mux.HandleFunc("POST /_e2e/app-account", app.set)
	}
	mux.Handle("/", handler)
	ts := httptest.NewUnstartedServer(mux)
	_ = ts.Listener.Close()
	ts.Listener = ln
	ts.Start()
	t.Cleanup(ts.Close)

	inviter := &users.User{ULID: "01HZ" + strings.Repeat("N", 22), Handle: "inviter", DisplayName: "Inviter", IsAdmin: true}
	mustAdd(t, usrs, *inviter)
	return &signInServer{url: base, appRoot: cfg.GitHubApp.LocalRepoRoot, db: sqlDB, users: usrs, invites: inv, inviter: inviter}
}

// providerOrNil is app as the ui's provider, nil (no interface value
// around a nil pointer) when the server runs no App.
func providerOrNil(app *e2eApp) githubapp.Provider {
	if app == nil {
		return nil
	}
	return app
}

// mintInvites makes n invites from the server's admin and returns their
// links' paths, /invite/<token>.
func (s *signInServer) mintInvites(t *testing.T, n int) []string {
	t.Helper()
	var out []string
	for i := range n {
		_, token, err := s.invites.Create(t.Context(), s.inviter, fmt.Sprintf("e2e invite %d", i+1))
		if err != nil {
			t.Fatalf("invite: %v", err)
		}
		out = append(out, "/invite/"+token)
	}
	return out
}
