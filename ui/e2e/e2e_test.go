//go:build e2e

// Package e2e drives the review viewer + ActionPanel in a real browser.
//
// It is build-tagged `e2e` so normal `go test ./...` skips it. Run with:
//
//	mage ui build           # ensure ui/static/dist (chunks + manifest) is current
//	go test -tags e2e ./ui/e2e/...
//
// The test seeds a throwaway instance entirely in-process: a bare repo
// with real commits (including a rename, to exercise the file-list
// rename handling), a user/repo/review/session, then composes the JSON
// API + UI HTML routers exactly like production (httpserver.Server.New +
// ui/httpapi.RegisterRoutes on one router) behind httptest. It exports the
// base URL + session cookie via env and invokes `bunx playwright test`
// (skips when bunx is absent).
package e2e

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/gitstackissues"
	"github.com/alethi-dev/gitstack/internal/server/connect/httptracker"
	"github.com/alethi-dev/gitstack/internal/server/connect/webhook"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	httpserver "github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/clihandshake"
	"github.com/alethi-dev/gitstack/internal/server/identity/contactemail"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth/fakegithub"
	"github.com/alethi-dev/gitstack/internal/server/identity/loginlinks"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc/oidctest"
	"github.com/alethi-dev/gitstack/internal/server/identity/passkeys"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/notices"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// TestMain gives the instance a review database of its own (pgtest), as
// the server keeps every repo's review data in Postgres, and each test's
// repo root a storage core of its own (repocachetest.Route), as the server
// keeps its repos on the core.
func TestMain(m *testing.M) {
	os.Exit(pgtest.Run(func(url string) int {
		reviewDBURL = url
		return dbtest.Run(func() int { return repocachetest.Route(m.Run) })
	}))
}

// reviewDBURL is the instance's review database.
var reviewDBURL string

// useReviewData wires the instance's review data as the server's review
// data node does: the review database's Chooser and RepoAdmin.
func useReviewData(t *testing.T) {
	t.Helper()
	db, err := reviewdb.Open(context.Background(), reviewDBURL)
	if err != nil {
		t.Fatalf("open the review database: %v", err)
	}
	t.Cleanup(db.Close)
	conn := reviewdb.Ready(db)
	t.Cleanup(store.UseChooser(conn.Choose))
	t.Cleanup(store.UseRepoAdmin(conn))
}

func TestReviewViewerE2E(t *testing.T) {
	if _, err := exec.LookPath("bunx"); err != nil {
		t.Skip("bunx not found; skipping browser e2e")
	}
	specs := e2eSpecs(t, []string{"review-action-panel.spec.ts", "diff-viewer.spec.ts", "06-diff-interactions.spec.ts",
		"theme.spec.ts", "mobile-a11y.spec.ts", "global-search.spec.ts",
		"tree-sidebar-scroll.spec.ts", "tree-sidebar-collapse.spec.ts",
		"code-browser-references.spec.ts", "code-browser-history.spec.ts", "code-browser-lines.spec.ts",
		"settings-rail.spec.ts", "cli-login.spec.ts", "reauth.spec.ts", "signup.spec.ts", "passkeys.spec.ts", "oidc.spec.ts", "recovery.spec.ts",
		"recovery-codes.spec.ts",
		"boosted-nav-body-class.spec.ts", "boosted-raw-swap.spec.ts", "nav-prefetch.spec.ts", "layout-fit.spec.ts", "site-home.spec.ts", "commit-identity.spec.ts",
		"browser-errors.spec.ts", "create-repo.spec.ts", "contact-email.spec.ts", "builders.spec.ts", "ready-line.spec.ts", "policy-checks.spec.ts",
		"issues.spec.ts", "issue-trackers.spec.ts", "repo-rename.spec.ts", "live-checks.spec.ts", "live-dashboard.spec.ts",
		"review-reviewers.spec.ts"})
	useReviewData(t)

	root := repocachetest.Root(t)
	const ns, name = "tester", "demo"
	bare := repotest.Path(root, ns, name)
	base, tip := buildBareWithCommits(t, bare)

	authorULID := "01HZ" + strings.Repeat("A", 22)
	ownerULID := "01HZ" + strings.Repeat("B", 22)

	// Stores. All share one app database so foreign-key references resolve.
	sqlDB := dbtest.Open(t)
	usrs := users.NewPostgresStore(sqlDB)
	mustAdd(t, usrs, users.User{ULID: authorULID, Handle: "alice", DisplayName: "Alice"})
	mustAdd(t, usrs, users.User{ULID: ownerULID, Handle: "bob", DisplayName: "Bob"})

	rps := registry.NewPostgresStore(sqlDB)
	if err := rps.Create(t.Context(), registry.Repo{ID: repotest.ID(ns, name), Namespace: ns, Name: name, OwnerULID: ownerULID}); err != nil {
		t.Fatalf("repo create: %v", err)
	}

	sess := sessions.NewStore(sqlDB)
	cookie := randHex(t)
	csrf := randHex(t)
	// Logged-in user is the owner (write perm) but NOT the review author,
	// so capabilities allow LGTM.
	sess.Put(t.Context(), cookie, sessions.Session{
		UserULID:  ownerULID,
		CSRFToken: csrf,
		ExpiresAt: time.Now().Add(time.Hour),
		// Just signed in, so the gs login confirm page offers Approve.
		AuthedAt: time.Now(),
	})
	// The owner again, on a session whose sign-in is past the
	// recent-authentication window, for reauth.spec.ts.
	staleCookie := randHex(t)
	sess.Put(t.Context(), staleCookie, sessions.Session{
		UserULID:  ownerULID,
		CSRFToken: randHex(t),
		ExpiresAt: time.Now().Add(time.Hour),
		AuthedAt:  time.Now().Add(-time.Hour),
	})

	// carol, for commit-identity.spec.ts: GitHub-connected with two
	// verified emails, on a fresh session and on one past the
	// recent-authentication window.
	carol, err := usrs.Create(t.Context(), users.NewGitHubUser(users.GitHubProfile{
		ID: 7301, Login: "carol-gh", DisplayName: "Carol", VerifiedEmails: []string{"carol@work.example", "carol@home.example"},
	}, "carol", ""))
	if err != nil {
		t.Fatalf("carol: %v", err)
	}
	commitCookie, commitStaleCookie := randHex(t), randHex(t)
	sess.Put(t.Context(), commitCookie, sessions.Session{
		UserULID: carol.ULID, CSRFToken: randHex(t), ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now(),
	})
	sess.Put(t.Context(), commitStaleCookie, sessions.Session{
		UserULID: carol.ULID, CSRFToken: randHex(t), ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now().Add(-time.Hour),
	})

	rev := &store.Review{
		ReviewID:         "R1",
		Repo:             ns + "/" + name,
		BranchName:       "feat",
		BaseBranch:       "main",
		PositionInStack:  1,
		AuthorULID:       authorULID,
		Title:            "demo review",
		Status:           store.StatusOpen,
		CreatedAt:        "2026-05-22T10:00:00Z",
		DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{
			Num:          1,
			Kind:         store.PatchsetKindInitial,
			BaseSHA:      base,
			TipSHA:       tip,
			CommitSHAs:   []string{tip},
			BranchPushID: "push-1",
			CreatedAt:    "2026-05-22T10:00:00Z",
			PushedByULID: authorULID,
		}},
	}
	if _, err := storetest.SaveReview(context.Background(), bare, rev, ""); err != nil {
		t.Fatalf("seed review: %v", err)
	}

	// dana, for create-repo.spec.ts: a passkey-style account with no
	// GitHub at all, creating a repository from the dashboard's card.
	danaULID := "01HZ" + strings.Repeat("D", 22)
	mustAdd(t, usrs, users.User{ULID: danaULID, Handle: "dana", DisplayName: "Dana"})
	plainCookie := randHex(t)
	sess.Put(t.Context(), plainCookie, sessions.Session{
		UserULID: danaULID, CSRFToken: randHex(t), ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now(),
	})

	// erin, for contact-email.spec.ts: a passkey-style account with no
	// email, just signed in, who adds one in Settings.
	erinULID := "01HZ" + strings.Repeat("E", 22)
	mustAdd(t, usrs, users.User{ULID: erinULID, Handle: "erin", DisplayName: "Erin"})
	contactCookie := randHex(t)
	sess.Put(t.Context(), contactCookie, sessions.Session{
		UserULID: erinULID, CSRFToken: randHex(t), ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now(),
	})

	// olive, for live-dashboard.spec.ts: the owner of acme/live
	// (reviewfixture.BuildMany), whose dashboard lists her stack on
	// "stack" and wren's on "solo-1". A policy.star on main requires the
	// check "live", which the spec reports on her stack's tip.
	for ulid, handle := range map[string]string{
		reviewfixture.Owner: reviewfixture.OwnerHandle, reviewfixture.Writer: reviewfixture.WriterHandle,
		reviewfixture.Reviewer: reviewfixture.ReviewerHandle,
	} {
		mustAdd(t, usrs, users.User{ULID: ulid, Handle: handle, DisplayName: handle})
	}
	live := reviewfixture.BuildMany(t, root, "live", 1)
	gittest.WriteCommits(t, live.Bare, gittest.Commit{Ref: "refs/heads/main", Parent: "refs/heads/main", Message: "require the live check",
		Files: map[string]string{".gitstack/policy.star": "def review(r):\n    return [lgtms(1), check(\"live\")]\n"}})
	storetest.MarkReady(t, live.Bare, "solo-1", live.Solos[0])
	if err := rps.Create(t.Context(), live.Rec); err != nil {
		t.Fatalf("live repo create: %v", err)
	}
	// olive/home, in her own namespace, so her Repositories view lists it
	// (acme/live is in no namespace of hers): its main's checks are the
	// row's badge.
	if err := repotest.Create(root, reviewfixture.OwnerHandle, "home"); err != nil {
		t.Fatalf("home repo: %v", err)
	}
	gittest.WriteCommits(t, repotest.Path(root, reviewfixture.OwnerHandle, "home"), gittest.Commit{Ref: "refs/heads/main", Message: "initial",
		Files: map[string]string{"README.md": "home\n"}})
	liveHome := registry.Repo{ID: repotest.ID(reviewfixture.OwnerHandle, "home"), Namespace: reviewfixture.OwnerHandle, Name: "home",
		OwnerULID: reviewfixture.Owner, DefaultBranch: "main", CreatedAt: "2026-05-20T00:00:00Z", Visibility: registry.VisibilityPrivate}
	if err := rps.Create(t.Context(), liveHome); err != nil {
		t.Fatalf("home repo create: %v", err)
	}
	// wren/shared, wren's private repo that grants olive write: her
	// Repositories view lists it, live like her own.
	if err := repotest.Create(root, reviewfixture.WriterHandle, "shared"); err != nil {
		t.Fatalf("shared repo: %v", err)
	}
	gittest.WriteCommits(t, repotest.Path(root, reviewfixture.WriterHandle, "shared"), gittest.Commit{Ref: "refs/heads/main", Message: "initial",
		Files: map[string]string{"README.md": "shared\n"}})
	liveShared := registry.Repo{ID: repotest.ID(reviewfixture.WriterHandle, "shared"), Namespace: reviewfixture.WriterHandle, Name: "shared",
		OwnerULID: reviewfixture.Writer, DefaultBranch: "main", CreatedAt: "2026-05-20T00:00:00Z", Visibility: registry.VisibilityPrivate}
	if err := rps.Create(t.Context(), liveShared); err != nil {
		t.Fatalf("shared repo create: %v", err)
	}
	if err := rps.SetGrant(t.Context(), liveShared.Namespace, liveShared.Name, reviewfixture.Owner, registry.RoleWrite, reviewfixture.Writer); err != nil {
		t.Fatalf("shared repo grant: %v", err)
	}
	liveCookie := randHex(t)
	sess.Put(t.Context(), liveCookie, sessions.Session{
		UserULID: reviewfixture.Owner, CSRFToken: randHex(t), ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now(),
	})

	// acme/people, for review-reviewers.spec.ts: wren wrote its solo-1
	// review and co-owns the repo, so she may add and remove its
	// reviewers; rhea, its reviewer already, may write, so she may only
	// add; pia owns the repo; rory may only read it. Its two-review stack
	// is for the picker's "This review | Whole stack".
	people := reviewfixture.BuildMany(t, root, "people", 2)
	piaULID, roryULID := "01HZ"+strings.Repeat("P", 22), "01HZ"+strings.Repeat("Y", 22)
	mustAdd(t, usrs, users.User{ULID: piaULID, Handle: "pia", DisplayName: "Pia"})
	mustAdd(t, usrs, users.User{ULID: roryULID, Handle: "rory", DisplayName: "Rory"})
	peopleRec := people.Rec
	peopleRec.OwnerULID, peopleRec.WriteCollabs = piaULID, nil
	if err := rps.Create(t.Context(), peopleRec); err != nil {
		t.Fatalf("people repo create: %v", err)
	}
	for ulid, role := range map[string]registry.Role{
		reviewfixture.Writer: registry.RoleOwner, reviewfixture.Reviewer: registry.RoleWrite, roryULID: registry.RoleRead,
	} {
		if err := rps.SetGrant(t.Context(), peopleRec.Namespace, peopleRec.Name, ulid, role, ""); err != nil {
			t.Fatalf("people grant: %v", err)
		}
	}
	peopleCookies := map[string]string{}
	for who, ulid := range map[string]string{"author": reviewfixture.Writer, "writer": reviewfixture.Reviewer, "reader": roryULID} {
		peopleCookies[who] = randHex(t)
		sess.Put(t.Context(), peopleCookies[who], sessions.Session{
			UserULID: ulid, CSRFToken: randHex(t), ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now(),
		})
	}

	// Compose the production wiring: JSON API + UI HTML on one router.
	// Hosted, as production is: specs walk the public site too.
	cfg := &config.Config{RepoRoot: root, Hosted: true, Auth: config.AuthConfig{SignupMode: "open"}}
	bus := events.New()
	devs := devices.NewPostgresStore(sqlDB)
	srv, err := httpserver.New(cfg, "srv-token", usrs, rps, sess, devs, bus)
	if err != nil {
		t.Fatalf("httpserver.New: %v", err)
	}
	// gs login handshakes for cli-login.spec.ts: two begun from the
	// address the spec says it is (ui/e2e/harness.ts lists them), so they
	// read as this machine's, and one from another network. reauth.spec.ts's
	// begins from its own address.
	cliStore := clihandshake.NewStore(time.Now, devs)
	// Each returns the login's id and the user code gs would print.
	beginCLI := func(ip string) (string, string) {
		id, code, err := cliStore.Begin(context.Background(), strings.Repeat("e2e0", 16), "e2e-laptop", ip, clihandshake.BeginOptions{})
		if err != nil {
			t.Fatalf("begin handshake: %v", err)
		}
		return id, code
	}
	cliApprove, cliApproveCode := beginCLI("198.51.100.1")
	cliDeny, _ := beginCLI("198.51.100.1")
	cliElsewhere, _ := beginCLI("203.0.113.9")
	cliReauth, cliReauthCode := beginCLI("198.51.100.2")
	// Dev login is a sign-in method here, so reauth.spec.ts can
	// re-authenticate (the login page keeps its GitHub-only form).
	srv.WithDevAuth(true)

	// Passkeys for passkeys.spec.ts: a relying party needs a domain, so
	// the server's listener is known up front and the relying party is
	// http://localhost:<port>. The other specs keep 127.0.0.1, a separate
	// cookie jar.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	passkeyURL := fmt.Sprintf("http://localhost:%d", ln.Addr().(*net.TCPAddr).Port)
	rp, err := passkeys.New(passkeyURL, "GitStack", nil)
	if err != nil {
		t.Fatalf("passkeys: %v", err)
	}
	srv.WithPasskeys(rp, true)

	// GitHub sign-in for signup.spec.ts: the sandbox's stand-in for
	// GitHub, whose authorize page the spec answers. Octo-Cat is a new
	// person; alice is a GitHub account whose login is already someone's
	// handle.
	if _, err := srv.UseLocalGitHubOAuth(githuboauth.Config{
		CallbackURL: "http://" + ln.Addr().String() + "/auth/github/callback",
	}, []fakegithub.Account{
		{ID: 9001, Login: "Octo-Cat", Emails: []string{"octo@example.com"}},
		{ID: 9002, Login: "alice", Emails: []string{"alice-gh@example.com"}},
	}, githuboauth.NewPendingStore(time.Now)); err != nil {
		t.Fatalf("github stand-in: %v", err)
	}

	// A recovery link for recovery.spec.ts, to an account with no sign-in
	// method; the spec adds a passkey at PASSKEY_BASE_URL to finish.
	links := loginlinks.NewStore(sqlDB)
	srv.WithLoginLinks(links)
	// Recovery codes for recovery-codes.spec.ts: a passkey signup makes a
	// set, and a code opens a recovery session.
	srv.WithRecoveryCodes(recoverycodes.NewStore(sqlDB))
	recoveryULID := "01HZ" + strings.Repeat("R", 22)
	mustAdd(t, usrs, users.User{ULID: recoveryULID, Handle: "rec-e2e", DisplayName: "Rec"})
	recoveryLink, _, err := links.Mint(t.Context(), recoveryULID, false)
	if err != nil {
		t.Fatalf("mint recovery link: %v", err)
	}

	// OIDC for oidc.spec.ts: oidctest's fake provider, plain HTTP on
	// 127.0.0.1 (the HTTPS rule allows a loopback issuer), with its own
	// authorization page the spec answers. The redirect URI is on BASE_URL.
	iss, err := oidctest.New(oidctest.Options{})
	if err != nil {
		t.Fatalf("oidc provider: %v", err)
	}
	defer iss.Close()
	// Every e2e browser is 127.0.0.1, one auth-tier bucket, so each spec
	// that signs in says it is a client of its own (X-Forwarded-For from a
	// loopback proxy; ui/e2e/harness.ts lists the addresses) and does not
	// spend the other specs' budget.
	proxies, err := clientip.ParseProxies([]string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("proxies: %v", err)
	}
	defer clientip.Use(proxies)()
	if err := srv.WithOIDC(t.Context(), oidc.Config{
		Issuer: iss.URL(), ClientID: iss.ClientID(), ClientSecret: iss.ClientSecret(),
		Name: "Test SSO", PublicURL: "http://" + ln.Addr().String(),
	}, false, oidc.Options{}); err != nil {
		t.Fatalf("oidc: %v", err)
	}

	// Contact emails for contact-email.spec.ts. Mail goes to e2eMailbox,
	// whose last message the spec reads at GET /_e2e/last-email, for the
	// confirm link.
	mailbox := &e2eMailbox{}
	contacts := contactemail.New(sqlDB, usrs)

	// Builders for builders.spec.ts, added from the repo settings page:
	// Buildkite against the server's own stand-in (API token
	// bkua_sandbox_local, pipeline sandbox/ci), and webhooks, which may
	// deliver to this server on loopback (/_e2e/builder answers Send test).
	checkStore := checks.NewStore(sqlDB)
	srv.WithChecks(checkStore)
	ints := integrations.NewStore(sqlDB, sqlDB, "e2e-secret-key")
	srv.WithIntegrations(ints)
	_, bk := srv.UseLocalBuildkite()
	hook := webhook.CI{PublicURL: "http://" + ln.Addr().String(), AllowPrivate: true, AllowLoopback: true}
	srv.WithCIConnectors(connect.Registry{bk.Kind(): bk, hook.Kind(): hook})
	// GitStack issues for issues.spec.ts: every repo has the tracker
	// (registry.Create adds its row), on the pages and the API alike.
	// issue-trackers.spec.ts connects the HTTP kind to a fake adapter this
	// server serves under /_e2e/adapter (e2eAdapter), on loopback.
	adapter := newE2EAdapter()
	issueSvc := issues.New(sqlDB, sqlDB, ints, connect.Trackers{
		gitstackissues.Kind: gitstackissues.New(sqlDB, sqlDB, usrs, ""),
		httptracker.Kind:    httptracker.New("http://"+ln.Addr().String(), true, true),
	})
	srv.WithIssues(issueSvc)
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
		Hosted: true,
		Users:  usrs, Repos: rps, RepoRoot: root, Sessions: sess, Devices: devs, Bus: bus,
		Feedback:           feedback.NewPostgresStore(sqlDB),
		ReviewAggregate:    srv.LiveReviewAggregate,
		CLILogins:          e2eCLILogins{cliStore},
		ReauthMethods:      srv.ReauthMethods,
		SignInMethods:      srv.SignInMethods,
		RecoveryCodes:      srv.RecoveryCodes(),
		GitHubOAuthEnabled: true,
		SignupOpen:         srv.SignupOpen,
		// browser-errors.spec.ts: a native form post the CSRF check
		// refuses gets the HTML page, as in production.
		InstallBrowserErrorPage: srv.WithBrowserErrorPage,
		// live-dashboard.spec.ts: the viewer's own event stream follows
		// the repos of their dashboard.
		InstallDashboardRepos: srv.WithDashboardRepos,
		// create-repo.spec.ts: the create card's GitStack-only create.
		CreateRepo: srv.CreateRepo,
		// contact-email.spec.ts: Settings, Account, Contact email.
		ContactEmails: contacts,
		Notices:       notices.NewNotifier(notices.NewOutbox(sqlDB, mailbox), contacts, "http://"+ln.Addr().String()),
		Mailer:        mailbox,
		Builders:      srv.BuildersService(),
		IssueTrackers: issueSvc,
		IssueSettings: issueSvc,
		Checks:        checkStore,
	}); err != nil {
		t.Fatalf("ui RegisterRoutes: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_e2e/last-email", mailbox.serveLast)
	mux.HandleFunc("POST /_e2e/builder", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	// live-checks.spec.ts: a builder's report on a commit of the repo, as
	// recorded and announced on the repo's event stream.
	mux.HandleFunc("POST /_e2e/check", e2eCheck(rps, checkStore, bus, ns, name))
	adapter.register(mux)
	mux.Handle("/", srv.Handler())
	ts := httptest.NewUnstartedServer(mux)
	_ = ts.Listener.Close()
	ts.Listener = ln
	ts.Start()
	defer ts.Close()

	runPlaywright(t, specs,
		"BASE_URL="+ts.URL,
		"TEST_REPO="+ns+"/"+name,
		"TEST_REVIEW_ID=R1",
		"TEST_SESSION="+cookie,
		// A commit on main, for the global search's commit lookup.
		"TEST_COMMIT_SHA="+base,
		"TEST_CLI_APPROVE="+cliApprove,
		"TEST_CLI_APPROVE_CODE="+cliApproveCode,
		"TEST_CLI_DENY="+cliDeny,
		"TEST_CLI_ELSEWHERE="+cliElsewhere,
		"TEST_CLI_REAUTH="+cliReauth,
		"TEST_CLI_REAUTH_CODE="+cliReauthCode,
		"TEST_STALE_SESSION="+staleCookie,
		"PASSKEY_BASE_URL="+passkeyURL,
		"TEST_RECOVERY_LINK="+recoveryLink,
		"TEST_COMMIT_SESSION="+commitCookie,
		"TEST_COMMIT_STALE_SESSION="+commitStaleCookie,
		"TEST_PLAIN_SESSION="+plainCookie,
		"TEST_CONTACT_SESSION="+contactCookie,
		"TEST_LIVE_SESSION="+liveCookie,
		"TEST_LIVE_REPO="+live.Rec.Namespace+"/"+live.Rec.Name,
		"TEST_LIVE_HOME_REPO="+liveHome.Namespace+"/"+liveHome.Name,
		"TEST_LIVE_GRANTED_REPO="+liveShared.Namespace+"/"+liveShared.Name,
		"TEST_PEOPLE_REPO="+peopleRec.Namespace+"/"+peopleRec.Name,
		"TEST_PEOPLE_REVIEW="+people.Solos[0],
		"TEST_PEOPLE_STACK_REVIEW="+people.Stack[1],
		"TEST_PEOPLE_AUTHOR_SESSION="+peopleCookies["author"],
		"TEST_PEOPLE_WRITER_SESSION="+peopleCookies["writer"],
		"TEST_PEOPLE_READER_SESSION="+peopleCookies["reader"],
	)
}

// runPlaywright runs bunx playwright test on specs from ui/, the parent of
// this package dir, where the playwright config and node_modules live, with
// env added to this process's environment. It fails the test, naming the
// failure artifacts, when playwright fails.
//
// --workers=1: every spec file drives one in-process server and its shared,
// mutable fixtures (R1's LGTM and comment state, the sessions, the CLI
// handshakes) over a small test DB pool, so specs run serially to stay
// deterministic.
func runPlaywright(t *testing.T, specs []string, env ...string) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	uiDir := filepath.Dir(wd)
	cmd := exec.Command("bunx", append([]string{"playwright", "test", "--workers=1"}, specs...)...)
	cmd.Dir = uiDir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	t.Logf("playwright output:\n%s", out)
	if err != nil {
		t.Fatalf("playwright failed: %v\n"+
			"failure artifacts (screenshot + video + trace): %s\n"+
			"browse the report:  (cd %s && npx playwright show-report)\n"+
			"open a trace:       (cd %s && npx playwright show-trace test-results/<test>/trace.zip)",
			err, filepath.Join(uiDir, "test-results"), uiDir, uiDir)
	}
}

// e2eSpecs is the specs to run: GITSTACK_E2E_SPECS (space-separated), for
// running a few while working on them, else all of them. A test whose
// specs the variable names none of is skipped.
func e2eSpecs(t *testing.T, all []string) []string {
	t.Helper()
	only := strings.Fields(os.Getenv("GITSTACK_E2E_SPECS"))
	if len(only) == 0 {
		return all
	}
	var out []string
	for _, s := range all {
		if slices.Contains(only, s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		t.Skipf("GITSTACK_E2E_SPECS names none of this test's specs")
	}
	return out
}

// e2eCLILogins is the confirm page's handshake over a real store; Approve
// checks the code as production does, then marks the handshake ready with
// a stand-in device rather than minting.
type e2eCLILogins struct{ store *clihandshake.Store }

func (l e2eCLILogins) Lookup(ctx context.Context, id string) (clihandshake.Pending, bool, error) {
	return l.store.Lookup(ctx, id)
}

func (l e2eCLILogins) Approve(ctx context.Context, id, code string, u *users.User) (string, error) {
	if err := l.store.CheckCode(ctx, id, code); err != nil {
		return "", err
	}
	if err := l.store.MarkReady(ctx, id, u.ULID, "e2e-device", "e2e-token"); err != nil {
		return "", err
	}
	return "e2e-device", nil
}

func (l e2eCLILogins) Deny(ctx context.Context, id string) error { return l.store.Cancel(ctx, id) }

// buildBareWithCommits creates a work repo with two commits — a base
// (a.go, old.go) and a tip that modifies a.go, adds b.go, and renames
// old.go -> new.go — then clones it bare at barePath. Returns base & tip
// commit SHAs. The rename exercises the file-list rename normalization.
//
// The base commit also seeds a nested tree for the code-browse specs
// (tree-sidebar-scroll / tree-sidebar-collapse): README.md, src/foo.go,
// src/bar/baz.go (the shape ui/testdata/codebrowse-fixture.sh documents),
// plus enough pad files that the tree sidebar overflows a 500px-tall
// viewport — the scroll spec fails when nothing overflows. All of
// it is unchanged between base and tip, so none of it appears in the
// review diff the other specs assert on.
func buildBareWithCommits(t *testing.T, barePath string) (base, tip string) {
	t.Helper()
	work := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", work}, args...)...)
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e.test",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e.test",
		)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	// -b main: the tree specs browse TEST_TREE_REV (default "main"), so the
	// branch name must not depend on the host git's init.defaultBranch.
	git("init", "-q", "-b", "main")
	writeFile(t, work, "a.go", "package a\n\nfunc A() int { return 1 }\n")
	writeFile(t, work, "old.go", "package old\n\nfunc Old() {}\n")
	writeFile(t, work, "README.md", "# demo fixture\n")
	writeFile(t, work, "src/foo.go", "package foo\n\nfunc Foo() string { return \"foo\" }\n")
	writeFile(t, work, "src/bar/baz.go", "package bar\n\nfunc Baz() int { return 42 }\n")
	// qux.go calls Baz from another file and uses its own parameter n,
	// for the code-browser-references spec. It names nothing the global-search spec counts matches of.
	writeFile(t, work, "src/bar/qux.go", "package bar\n\nfunc Qux(n int) int {\n\treturn Baz() + n\n}\n")
	// registry.go's method name sits far along its lines (a long receiver,
	// a long condition), for the code-browser-references spec's result
	// lines that fold and unfold with the side panel's width.
	writeFile(t, work, "src/reg/registry.go", "package reg\n\ntype widgetRegistryController struct{}\n\n"+
		"func (c *widgetRegistryController) Lookup(key string) bool { return key != \"\" }\n\n"+
		"func warm(c *widgetRegistryController) bool {\n\treturn c != nil && len(\"primary-widget\") > 0 && c.Lookup(\"primary\")\n}\n")
	for i := 0; i < 24; i++ {
		writeFile(t, work, fmt.Sprintf("pad_%02d.txt", i), "sidebar padding\n")
	}
	// A path too long for the code browser's header, for the
	// code-browser-references spec's crumb folding.
	writeFile(t, work, "deep/one/two/three/four/five/six/seven/crowded_header.txt", "deep path fixture\n")
	// The default landing policy needs no LGTM, so the review would read as
	// approved before anyone LGTMs; the action-panel spec's LGTM round trip
	// pins the one-LGTM rule.
	writeFile(t, work, ".gitstack/policy.star", "def review(r):\n    return [lgtms(1)]\n")
	// Issue templates, for the issues spec's template tabs.
	writeFile(t, work, ".gitstack/issue_templates/bug_report.md",
		"---\nname: Bug report\nabout: Something is broken\ntitle: \"Bug: \"\nlabels: bug, triage\n---\n**Steps**\n1.\n\n**Expected**\n\n**Actual**\n")
	writeFile(t, work, ".gitstack/issue_templates/feature_request.md",
		"---\nname: Feature request\nlabels: feature\n---\nWhat should it do, and for whom?\n")
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	base = git("rev-parse", "HEAD")

	git("mv", "old.go", "new.go")
	writeFile(t, work, "a.go", "package a\n\nfunc A() int { return 2 }\n\nfunc B() {}\n")
	writeFile(t, work, "b.go", "package a\n\nfunc C() {}\n")
	git("add", "-A")
	git("commit", "-q", "-m", "tip")
	tip = git("rev-parse", "HEAD")

	if err := os.MkdirAll(filepath.Dir(barePath), 0o755); err != nil {
		t.Fatalf("mkdir bare parent: %v", err)
	}
	c := exec.Command("git", "clone", "--bare", "-q", work, barePath)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git clone --bare: %v\n%s", err, out)
	}
	return base, tip
}

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// e2eMailbox is the Mailer and outbox sender of the e2e server: it keeps
// every email, and serves the last one's To, Subject and text part.
type e2eMailbox struct {
	mu   sync.Mutex
	sent []email.Message
}

func (m *e2eMailbox) Send(_ context.Context, msg email.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return nil
}

func (m *e2eMailbox) serveLast(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sent) == 0 {
		http.NotFound(w, r)
		return
	}
	last := m.sent[len(m.sent)-1]
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"to": last.To, "subject": last.Subject, "text": last.Text})
}

func mustAdd(t *testing.T, s users.Store, u users.User) {
	t.Helper()
	if err := s.Add(t.Context(), u); err != nil {
		t.Fatalf("users.Add %s: %v", u.Handle, err)
	}
}

func randHex(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("rand: %v", err)
	}
	return hex.EncodeToString(b)
}

// e2eCheck records the GitHub check "live" on the commit the form's sha
// names, in the repo the form's repo names ("ns/name", default the
// harness's repo), with the form's outcome, and publishes checks.updated on the
// repo's topic, as the server does for a reported check (the server side
// is httpapi's checks tests); live-checks.spec.ts watches the pages follow.
func e2eCheck(rps registry.Store, store *checks.Store, bus *events.Bus, ns, name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repoNS, repoName := ns, name
		if repo := r.FormValue("repo"); repo != "" {
			repoNS, repoName, _ = strings.Cut(repo, "/")
		}
		rec, ok := rps.Get(r.Context(), repoNS, repoName)
		sha := r.FormValue("sha")
		if !ok || sha == "" {
			http.Error(w, "no such repo or commit", http.StatusBadRequest)
			return
		}
		now := checks.Stamp(time.Now())
		if err := store.Upsert(r.Context(), checks.Check{RepoID: rec.ID, CommitSHA: sha, Integration: checks.KindGitHub, Kind: checks.KindGitHub,
			CheckName: "live", Outcome: checks.Outcome(r.FormValue("outcome")), UpdatedAt: now}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		body, _ := json.Marshal(map[string]any{"commit_shas": []string{sha}})
		bus.Publish(events.Event{Name: "checks.updated", Payload: body}, events.RepoTopic(rec.ID))
		w.WriteHeader(http.StatusNoContent)
	}
}
