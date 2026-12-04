package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// inviteTestServer bundles a Server with the shared SQLite handle so tests
// can drive both the HTTP surface and the invites service directly.
type inviteTestServer struct {
	*Server
	users    users.Store
	invites  *invites.Service
	inviter  *users.User
	rawToken string
}

// newInviteTestServer seeds one inviter with one pending invite and wires a
// fake OAuth client that returns profile, under signup mode "closed" — the
// mode where ONLY an invite can admit a new user.
func newInviteTestServer(t *testing.T, profile users.GitHubProfile) *inviteTestServer {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewSQLiteStore(sqlDB)
	uid, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := us.Add(context.Background(), users.User{
		ULID: uid, Handle: "alice", CreatedAt: "2026-07-16T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	alice, _ := us.ByULID(context.Background(), uid)

	sess := sessions.NewStore(nil)
	srv, err := New(nil, "", us, registry.NewSQLiteStore(sqlDB), sess, devices.NewSQLiteStore(sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := invites.NewService(sqlDB)
	srv.WithInvites(svc)
	srv.ghClient = &fakeOAuthClient{profile: profile}
	srv.ghStates = githuboauth.NewPendingStore(timeNow)
	srv.ghConfig = githuboauth.Config{
		ClientID: "Iv1.abc", ClientSecret: "shh",
		CallbackURL: "https://gs.dev/auth/github/callback",
	}
	srv.testAuth().SignupMode = "closed"

	_, raw, err := svc.Create(context.Background(), alice, "friend@example.com")
	if err != nil {
		t.Fatalf("seed invite: %v", err)
	}
	return &inviteTestServer{Server: srv, users: us, invites: svc, inviter: alice, rawToken: raw}
}

// land drives GET /invite/<token> and returns the response.
func (ts *inviteTestServer) land(t *testing.T, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/invite/"+token, nil)
	w := httptest.NewRecorder()
	ts.Handler().ServeHTTP(w, req)
	return w
}

// callback drives GET /auth/github/callback with a fresh pending state and
// the given invite cookie value ("" for none).
func (ts *inviteTestServer) callback(t *testing.T, inviteCookie string) *httptest.ResponseRecorder {
	t.Helper()
	state := "state-" + ulidOrDie(t)
	ts.ghStates.Put(context.Background(), state, githuboauth.Pending{
		Next: "/", ExpiresAt: timeNow().Add(10 * time.Minute),
	})
	req := oauthCallbackRequest("code=c&state=" + state)
	if inviteCookie != "" {
		req.AddCookie(&http.Cookie{Name: inviteCookieName, Value: inviteCookie})
	}
	w := httptest.NewRecorder()
	ts.Handler().ServeHTTP(w, req)
	return confirmSignup(t, ts.Server, w, ts.ghClient.(*fakeOAuthClient).profile.Login)
}

func ulidOrDie(t *testing.T) string {
	t.Helper()
	id, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func cookieValue(res *http.Response, name string) (string, bool) {
	for _, c := range res.Cookies() {
		if c.Name == name {
			return c.Value, true
		}
	}
	return "", false
}

// TestInviteLandingRendersOnboardingAndStashesToken: the landing renders the
// #176 onboarding page (inviter, pitch, continue button) instead of a blind
// OAuth redirect, stashes the raw token in the invite cookie, and stays
// peek-only — reloading the page any number of times never burns the invite.
func TestInviteLandingRendersOnboardingAndStashesToken(t *testing.T) {
	t.Parallel()
	ts := newInviteTestServer(t, users.GitHubProfile{ID: 42, Login: "newbie"})

	for i := 0; i < 3; i++ {
		w := ts.land(t, ts.rawToken)
		if w.Code != http.StatusOK {
			t.Fatalf("landing %d status = %d; want 200; body=%s", i, w.Code, w.Body.String())
		}
		body := w.Body.String()
		if !strings.Contains(body, "data-invite-inviter") || !strings.Contains(body, "@alice") {
			t.Errorf("landing %d missing inviter attribution; body=%s", i, body)
		}
		if !strings.Contains(body, "Continue with GitHub") || !strings.Contains(body, `href="/auth/github/start"`) {
			t.Errorf("landing %d missing the continue link; body=%s", i, body)
		}
		if !strings.Contains(body, "data-invite-expiry") {
			t.Errorf("landing %d missing the expiry; body=%s", i, body)
		}
		// Token-keyed URL + Set-Cookie + state that changes over time:
		// the onboarding page must never be cached.
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("landing %d Cache-Control = %q; want no-store", i, cc)
		}
		// The next page must not learn the token from its Referer (it
		// would send it to analytics as $referrer).
		if rp := w.Header().Get("Referrer-Policy"); rp != "no-referrer" {
			t.Errorf("landing %d Referrer-Policy = %q; want no-referrer", i, rp)
		}
		got, ok := cookieValue(w.Result(), inviteCookieName)
		if !ok || got != ts.rawToken {
			t.Errorf("landing %d invite cookie = (%q, %v); want the raw token", i, got, ok)
		}
		// Landing must only peek, never consume: still claimable afterwards.
		if _, err := ts.invites.Peek(context.Background(), ts.rawToken); err != nil {
			t.Fatalf("Peek after landing %d = %v; want claimable", i, err)
		}
	}
}

// TestInviteLandingDeadTokenShowsErrorPage: unknown and revoked tokens get a
// clear 404 error page — not a redirect, and no cookie.
func TestInviteLandingDeadTokenShowsErrorPage(t *testing.T) {
	t.Parallel()
	ts := newInviteTestServer(t, users.GitHubProfile{ID: 42, Login: "newbie"})
	list, err := ts.invites.ListByInviter(context.Background(), ts.inviter.ULID)
	if err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	revoked := ts.rawToken
	if err := ts.invites.Revoke(context.Background(), ts.inviter.ULID, list[0].ULID); err != nil {
		t.Fatal(err)
	}

	for _, token := range []string{"no-such-token", revoked} {
		w := ts.land(t, token)
		if w.Code != http.StatusNotFound {
			t.Fatalf("land(%q) status = %d; want 404", token, w.Code)
		}
		if loc := w.Header().Get("Location"); loc != "" {
			t.Errorf("land(%q) redirected to %q; want an error page", token, loc)
		}
		if !strings.Contains(w.Body.String(), "data-invite-invalid") {
			t.Errorf("land(%q) missing the error state; body=%s", token, w.Body.String())
		}
		// The dead-token page must be uncacheable too: a cached copy
		// would misrepresent the invite's validity state.
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("land(%q) Cache-Control = %q; want no-store", token, cc)
		}
		if _, ok := cookieValue(w.Result(), inviteCookieName); ok {
			t.Errorf("dead token %q still set the invite cookie", token)
		}
	}
}

// TestInviteOnboardingContinueFlowClaims drives the whole #176 entry path:
// land on the onboarding page, take the stashed cookie, follow the continue
// action into OAuth, and finish the callback — the invite is claimed and the
// new user admitted.
func TestInviteOnboardingContinueFlowClaims(t *testing.T) {
	t.Parallel()
	ts := newInviteTestServer(t, users.GitHubProfile{ID: 42, Login: "newbie"})

	land := ts.land(t, ts.rawToken)
	if land.Code != http.StatusOK {
		t.Fatalf("landing status = %d", land.Code)
	}
	stashed, ok := cookieValue(land.Result(), inviteCookieName)
	if !ok {
		t.Fatal("landing did not stash the invite cookie")
	}
	// The continue button is a plain link to /auth/github/start; the
	// cookie rides along on that navigation and into the callback.
	w := ts.callback(t, stashed)
	if w.Code != http.StatusFound {
		t.Fatalf("callback status = %d; body=%s", w.Code, w.Body.String())
	}
	newbie, found, _ := ts.users.ByGitHubID(context.Background(), 42)
	if !found {
		t.Fatal("invited user not provisioned via the onboarding entry path")
	}
	if newbie.InvitedBy != ts.inviter.ULID {
		t.Errorf("InvitedBy = %q; want %s", newbie.InvitedBy, ts.inviter.ULID)
	}
	list, err := ts.invites.ListByInviter(context.Background(), ts.inviter.ULID)
	if err != nil || len(list) != 1 || list[0].Status != invites.StatusAccepted {
		t.Fatalf("invite after continue flow = %+v, %v; want accepted", list, err)
	}
}

func TestInviteRedemptionAdmitsNewUserWhileSignupClosed(t *testing.T) {
	t.Parallel()
	ts := newInviteTestServer(t, users.GitHubProfile{
		ID: 42, Login: "newbie", Email: "n@example.com",
	})

	w := ts.callback(t, ts.rawToken)
	if w.Code != http.StatusFound {
		t.Fatalf("status = %d; want 302; body=%s", w.Code, w.Body.String())
	}
	if loc := w.Header().Get("Location"); loc != "/login/continue?next=%2F" {
		t.Errorf("Location = %q; want /login/continue?next=%%2F", loc)
	}
	// Session minted.
	if sid, ok := cookieValue(w.Result(), sessions.CookieName); !ok || sid == "" {
		t.Errorf("no session cookie set")
	}
	// Invite cookie cleared.
	for _, c := range w.Result().Cookies() {
		if c.Name == inviteCookieName && c.MaxAge >= 0 {
			t.Errorf("invite cookie not cleared: %+v", c)
		}
	}
	// User provisioned with invited_by; invite accepted + stamped.
	newbie, ok, _ := ts.users.ByGitHubID(context.Background(), 42)
	if !ok {
		t.Fatal("invited user not provisioned")
	}
	if newbie.InvitedBy != ts.inviter.ULID {
		t.Errorf("InvitedBy = %q; want %s", newbie.InvitedBy, ts.inviter.ULID)
	}
	list, err := ts.invites.ListByInviter(context.Background(), ts.inviter.ULID)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListByInviter = %v, %v", list, err)
	}
	if list[0].Status != invites.StatusAccepted || list[0].RedeemedBy != newbie.ULID {
		t.Errorf("invite row = %+v; want accepted by %s", list[0], newbie.ULID)
	}
}

func TestInviteRedemptionIsSingleUse(t *testing.T) {
	t.Parallel()
	ts := newInviteTestServer(t, users.GitHubProfile{ID: 42, Login: "newbie"})
	if w := ts.callback(t, ts.rawToken); w.Code != http.StatusFound {
		t.Fatalf("first redemption status = %d", w.Code)
	}

	// A DIFFERENT new GitHub user re-plays the same token.
	ts.ghClient = &fakeOAuthClient{profile: users.GitHubProfile{ID: 43, Login: "copycat"}}
	w := ts.callback(t, ts.rawToken)
	if loc := w.Header().Get("Location"); loc != "/login?err=invite_invalid" {
		t.Errorf("Location = %q; want /login?err=invite_invalid", loc)
	}
	if _, ok, _ := ts.users.ByGitHubID(context.Background(), 43); ok {
		t.Errorf("second user admitted on a spent token")
	}
}

func TestInviteCallbackWithRevokedTokenRejects(t *testing.T) {
	t.Parallel()
	ts := newInviteTestServer(t, users.GitHubProfile{ID: 42, Login: "newbie"})
	list, err := ts.invites.ListByInviter(context.Background(), ts.inviter.ULID)
	if err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	if err := ts.invites.Revoke(context.Background(), ts.inviter.ULID, list[0].ULID); err != nil {
		t.Fatal(err)
	}

	w := ts.callback(t, ts.rawToken)
	if loc := w.Header().Get("Location"); loc != "/login?err=invite_invalid" {
		t.Errorf("Location = %q; want /login?err=invite_invalid", loc)
	}
	if _, ok, _ := ts.users.ByGitHubID(context.Background(), 42); ok {
		t.Errorf("user admitted on a revoked token")
	}
}

func TestAdminSetInviteQuotaAndListInvites(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)

	// Raise bob's quota via the PatchUser verb pattern.
	res := doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/users/bob", `{"invite_quota":25}`, adminToken)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("patch invite_quota = %d; want 200", res.StatusCode)
	}
	res.Body.Close()

	// Negative quota refused.
	res = doAuthReq(t, ts, http.MethodPatch, "/api/v1/admin/users/bob", `{"invite_quota":-1}`, adminToken)
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("negative quota = %d; want 400", res.StatusCode)
	}
	res.Body.Close()

	// The support listing reflects the new quota.
	got := readJSON(t, doAuthGET(t, ts, "/api/v1/admin/users/bob/invites", adminToken))
	if got["invite_quota"] != float64(25) || got["remaining"] != float64(25) {
		t.Errorf("invites summary = %v; want quota 25, remaining 25", got)
	}
	if got["unlimited"] != false {
		t.Errorf("unlimited = %v; want false for non-admin", got["unlimited"])
	}

	// A site admin reads as unlimited.
	got = readJSON(t, doAuthGET(t, ts, "/api/v1/admin/users/root/invites", adminToken))
	if got["unlimited"] != true {
		t.Errorf("root unlimited = %v; want true", got["unlimited"])
	}
}

// newInviteStatsAdminServer wires the admin API plus direct store handles so
// a test can seed an invite forest: root (site admin) and alice, with
// bearer-token auth via the devices store.
func newInviteStatsAdminServer(t *testing.T) (*httptest.Server, users.Store, *invites.Service, *users.User) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	admin := adminUser()
	alice := aliceUser()
	us := users.NewSQLiteStore(sqlDB)
	for _, u := range []users.User{admin, alice} {
		if err := us.Add(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	sess := sessions.NewStore(nil)
	srv, err := New(nil, "test-token", us, registry.NewSQLiteStore(sqlDB), sess,
		seedDevicesForUsers(t, []users.User{admin, alice}, sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := invites.NewService(sqlDB)
	srv.WithInvites(svc)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	a, _ := us.ByULID(context.Background(), alice.ULID)
	return ts, us, svc, a
}

// seedInvitedAccount provisions an account with invited_by stamped and runs
// the full invite redemption (create, claim, stamp) from the inviter.
func seedInvitedAccount(t *testing.T, us users.Store, svc *invites.Service, inviter *users.User, handle string) *users.User {
	t.Helper()
	uid := ulidOrDie(t)
	if err := us.Add(context.Background(), users.User{
		ULID: uid, Handle: handle, CreatedAt: "2026-07-16T00:00:00Z", InvitedBy: inviter.ULID,
	}); err != nil {
		t.Fatal(err)
	}
	inv, raw, err := svc.Create(context.Background(), inviter, handle+"@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Claim(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if err := svc.CompleteRedemption(context.Background(), inv.ULID, uid); err != nil {
		t.Fatal(err)
	}
	u, _ := us.ByULID(context.Background(), uid)
	return u
}

// adminInviteTree decodes GET /api/v1/admin/invites/tree.
type adminInviteTree struct {
	TotalInvited int               `json:"total_invited"`
	Roots        []*inviteTreeNode `json:"roots"`
}

func getInvitesTree(t *testing.T, ts *httptest.Server) adminInviteTree {
	t.Helper()
	res := doAuthGET(t, ts, "/api/v1/admin/invites/tree", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET invites/tree = %d", res.StatusCode)
	}
	var tree adminInviteTree
	if err := json.NewDecoder(res.Body).Decode(&tree); err != nil {
		t.Fatal(err)
	}
	return tree
}

// TestAdminInvitesTreeReturns500OnStoreError is the regression test for
// #175's other consumer: a users.Store.All() read failure must surface as a
// 500 from the invite-forest endpoint too, not the misleading empty forest
// ({"total_invited":0,"roots":[]}) All() used to serve by swallowing the
// error.
func TestAdminInvitesTreeReturns500OnStoreError(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{adminUser(), aliceUser()}, nil)
	srv.users = failingUsersAll{Store: srv.users}
	res := doAuthGET(t, ts, "/api/v1/admin/invites/tree", adminToken)
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d; want 500 on a store read failure", res.StatusCode)
	}
}

// TestAdminUserInvitesTransitiveCountAndTree seeds the #172 acceptance
// forest — alice invited bea and cal, bea invited dana — and checks both the
// per-user support endpoint's stats and the forest dump, including the
// deleted-inviter orphan case.
func TestAdminUserInvitesTransitiveCountAndTree(t *testing.T) {
	t.Parallel()
	ts, us, svc, alice := newInviteStatsAdminServer(t)
	bea := seedInvitedAccount(t, us, svc, alice, "bea")
	seedInvitedAccount(t, us, svc, alice, "cal")
	dana := seedInvitedAccount(t, us, svc, bea, "dana")
	if _, _, err := svc.Create(context.Background(), alice, "pending@example.com"); err != nil {
		t.Fatal(err)
	}

	got := readJSON(t, doAuthGET(t, ts, "/api/v1/admin/users/alice/invites", adminToken))
	if got["sent"] != float64(3) || got["accepted"] != float64(2) {
		t.Errorf("direct stats = sent %v, accepted %v; want 3, 2", got["sent"], got["accepted"])
	}
	if got["transitive_accepted"] != float64(3) {
		t.Errorf("transitive_accepted = %v; want 3 (bea, cal, dana)", got["transitive_accepted"])
	}
	// A user with no invites at all reads as explicit zeros.
	got = readJSON(t, doAuthGET(t, ts, "/api/v1/admin/users/root/invites", adminToken))
	if got["sent"] != float64(0) || got["transitive_accepted"] != float64(0) {
		t.Errorf("zero-invite stats = %v; want zeros", got)
	}

	tree := getInvitesTree(t, ts)
	if tree.TotalInvited != 3 {
		t.Errorf("total_invited = %d; want 3", tree.TotalInvited)
	}
	if len(tree.Roots) != 1 || tree.Roots[0].Handle != "alice" {
		t.Fatalf("roots = %+v; want just alice", tree.Roots)
	}
	kids := map[string]*inviteTreeNode{}
	for _, k := range tree.Roots[0].Invited {
		kids[k.Handle] = k
	}
	if len(kids) != 2 || kids["bea"] == nil || kids["cal"] == nil {
		t.Fatalf("alice's invitees = %+v; want bea and cal", tree.Roots[0].Invited)
	}
	if len(kids["bea"].Invited) != 1 || kids["bea"].Invited[0].Handle != "dana" {
		t.Errorf("bea's subtree = %+v; want dana", kids["bea"].Invited)
	}
	if len(kids["cal"].Invited) != 0 {
		t.Errorf("cal's subtree = %+v; want empty", kids["cal"].Invited)
	}

	// Deleting bea orphans dana: she surfaces as her own root, and alice's
	// reachable subtree shrinks to cal.
	if err := us.Delete(context.Background(), bea.ULID); err != nil {
		t.Fatal(err)
	}
	tree = getInvitesTree(t, ts)
	if tree.TotalInvited != 2 {
		t.Errorf("total_invited after delete = %d; want 2 (cal, dana)", tree.TotalInvited)
	}
	handles := map[string]bool{}
	for _, r := range tree.Roots {
		handles[r.Handle] = true
	}
	if len(tree.Roots) != 2 || !handles["alice"] || !handles[dana.Handle] {
		t.Errorf("roots after delete = %+v; want alice + orphaned dana", tree.Roots)
	}
	got = readJSON(t, doAuthGET(t, ts, "/api/v1/admin/users/alice/invites", adminToken))
	if got["transitive_accepted"] != float64(1) {
		t.Errorf("transitive_accepted after delete = %v; want 1 (only cal remains reachable)", got["transitive_accepted"])
	}
}

func TestExistingUserFollowingInviteLinkJustLogsIn(t *testing.T) {
	t.Parallel()
	ts := newInviteTestServer(t, users.GitHubProfile{ID: 42, Login: "newbie"})
	// Provision the GitHub identity first (as if they signed up earlier).
	if _, err := ts.users.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{ID: 42, Login: "newbie"}, "", "")); err != nil {
		t.Fatal(err)
	}

	w := ts.callback(t, ts.rawToken)
	if w.Code != http.StatusFound {
		t.Fatalf("status = %d; body=%s", w.Code, w.Body.String())
	}
	if loc := w.Header().Get("Location"); loc == "/login?err=invite_invalid" {
		t.Fatalf("existing user bounced as invalid invite")
	}
	// The invite must survive, still pending, for an actually-new user.
	if _, err := ts.invites.Peek(context.Background(), ts.rawToken); err != nil {
		t.Errorf("invite consumed by an existing user: %v", err)
	}
}

// The Invites section's methods are the ways an invite admits a new
// account here: GitHub with its OAuth app, a passkey with passkey signup.
func TestInviteSignupMethods(t *testing.T) {
	t.Parallel()
	if got := newPasskeyEnv(t, config.AuthConfig{}).srv.InviteSignupMethods(); len(got) != 0 {
		t.Errorf("passkey signup off, no GitHub: %v; want none", got)
	}
	e := newPasskeyEnv(t, config.AuthConfig{PasskeySignup: true})
	if got := e.srv.InviteSignupMethods(); strings.Join(got, ",") != "a passkey" {
		t.Errorf("passkey signup on: %v; want [a passkey]", got)
	}
	e.srv.ghClient = &fakeOAuthClient{}
	if got := e.srv.InviteSignupMethods(); strings.Join(got, ",") != "GitHub,a passkey" {
		t.Errorf("with GitHub: %v; want [GitHub a passkey]", got)
	}
}
