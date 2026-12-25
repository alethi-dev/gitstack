package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

const (
	aliceToken = "alice-token"
	bobToken   = "bob-token"
	eveToken   = "eve-token"
	adminToken = "admin-token"
)

// aliceUser/bobUser/eveUser/adminUser return fresh, stable test fixtures.
// Each call yields a new ULID; callers should reuse the returned user in a
// single test rather than calling twice. Phase G removed TokenHash from
// the User record — the per-handle plaintext token lives in tokenFor and
// is wired into a devices.Store row by the test helpers below.
func aliceUser() users.User {
	uid, _ := ulid.New()
	return users.User{ULID: uid, Handle: "alice", DisplayName: "Alice", GitHubLogin: "alice",
		CreatedAt: time.Now().UTC().Format(time.RFC3339)}
}
func bobUser() users.User {
	uid, _ := ulid.New()
	return users.User{ULID: uid, Handle: "bob", DisplayName: "Bob",
		CreatedAt: time.Now().UTC().Format(time.RFC3339)}
}
func eveUser() users.User {
	uid, _ := ulid.New()
	return users.User{ULID: uid, Handle: "eve", DisplayName: "Eve",
		CreatedAt: time.Now().UTC().Format(time.RFC3339)}
}
func adminUser() users.User {
	uid, _ := ulid.New()
	return users.User{ULID: uid, Handle: "root", DisplayName: "Root", GitHubLogin: "root",
		CreatedAt: time.Now().UTC().Format(time.RFC3339), IsAdmin: true}
}

// tokenFor returns the plaintext bearer token associated with a known
// test handle. Returns "" for unknown handles, in which case
// seedDevicesForUsers skips the user.
func tokenFor(handle string) string {
	switch handle {
	case "alice":
		return aliceToken
	case "bob":
		return bobToken
	case "eve":
		return eveToken
	case "root":
		return adminToken
	}
	return ""
}

func newServerWithUsers(t *testing.T, in []users.User) (*httptest.Server, *Server) {
	t.Helper()
	dir := repocachetest.Root(t)
	sqlDB := dbtest.Open(t)
	st := users.NewPostgresStore(sqlDB)
	for _, u := range in {
		if err := st.Add(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{
		Listen:   "127.0.0.1:0",
		RepoRoot: dir,
	}
	rs := registry.NewPostgresStore(sqlDB)
	sess := sessions.NewStore(nil)
	srv, err := New(cfg, "legacy-test-token", st, rs, sess, seedDevicesForUsers(t, in, sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	wireTestSizes(srv, sqlDB)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, srv
}

// seedDevicesForUsers builds a database-backed devices.Store with one device
// row per supplied user whose handle is registered in tokenFor. Test
// helpers use this so Bearer/Basic-authenticated requests resolve via
// the post-Phase-G two-step lookup (devices.ByTokenHash → users.ByULID).
// Users whose handle is unknown to tokenFor are skipped.
// When sqlDB is nil, a fresh in-memory db is opened.
func seedDevicesForUsers(t *testing.T, in []users.User, sqlDB ...*sql.DB) devices.Store {
	t.Helper()
	var db *sql.DB
	if len(sqlDB) > 0 && sqlDB[0] != nil {
		db = sqlDB[0]
	} else {
		db = dbtest.Open(t)
	}
	ds := devices.NewPostgresStore(db)
	for _, u := range in {
		plaintext := tokenFor(u.Handle)
		if plaintext == "" {
			continue
		}
		dULID, _ := ulid.New()
		if err := ds.Create(context.Background(), devices.Device{
			ULID: dULID, UserULID: u.ULID, Name: u.Handle + "-device",
			TokenHash: auth.HashToken(plaintext), CreatedAt: u.CreatedAt,
		}); err != nil {
			t.Fatalf("seed device for %s: %v", u.Handle, err)
		}
	}
	return ds
}

// newServerWithUsersAndRepos builds a fully wired Server with the supplied
// users and pre-populated repos store. Returns (httptest.Server, *Server)
// for tests that want both URL and direct router access.
func newServerWithUsersAndRepos(t *testing.T, in []users.User, rs []registry.Repo) (*Server, *httptest.Server) {
	t.Helper()
	dir := repocachetest.Root(t)
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	for _, u := range in {
		if err := us.Add(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	rps := registry.NewPostgresStore(sqlDB)
	for _, r := range rs {
		if err := rps.Create(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: dir}
	sess := sessions.NewStore(nil)
	srv, err := New(cfg, "test-token", us, rps, sess, seedDevicesForUsers(t, in, sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.WithAdminDB(sqlDB) // share the DB so plan owner-resolution sees users/orgs
	wireTestSizes(srv, sqlDB)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts
}

// doAuthGET sends a GET request bearing the supplied token.
func doAuthGET(t *testing.T, ts *httptest.Server, path, tok string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", ts.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// doAuthPOST sends a JSON POST with the supplied token.
func doAuthPOST(t *testing.T, ts *httptest.Server, path, body, tok string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", ts.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// readJSON decodes res.Body into a map. Closes the body.
func readJSON(t *testing.T, res *http.Response) map[string]any {
	t.Helper()
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	_ = json.Unmarshal(body, &out)
	return out
}

// TestAuthAnonymousPassesThroughWithNilUser asserts that after Phase C, an
// anonymous request to a route mounted directly on srv.router (no gate)
// reaches its handler with ctxUser(r) == nil rather than being denied at
// the auth middleware or panicking inside ctxUser. This test stays red
// until the Task 2 auth() rewrite lands; Task 1 only removes the panic.
func TestAuthAnonymousPassesThroughWithNilUser(t *testing.T) {
	t.Parallel()
	ts, srv := newServerWithUsers(t, nil)
	srv.router.Get("/__anoncheck", func(w http.ResponseWriter, r *http.Request) {
		u := ctxUser(r)
		if u != nil {
			w.Header().Set("X-User", u.Handle)
		} else {
			w.Header().Set("X-User", "<nil>")
		}
		w.WriteHeader(http.StatusOK)
	})

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	res, err := client.Get(ts.URL + "/__anoncheck")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", res.StatusCode)
	}
	if got := res.Header.Get("X-User"); got != "<nil>" {
		t.Errorf("X-User = %q; want %q", got, "<nil>")
	}
}

// TestAuthBearerUnknownDeniesDoesNotFallThrough locks in the post-Phase-C
// precedence rule: a present-but-unknown Bearer token is a 401, NOT a
// silent fallthrough to anonymous. A future "fix" that lets unknown
// Bearer tokens fall through would mask token misconfiguration on the
// client and is the regression this test catches.
func TestAuthBearerUnknownDeniesDoesNotFallThrough(t *testing.T) {
	t.Parallel()
	ts, _ := newServerWithUsers(t, nil)
	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer bogus")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d; want 401", res.StatusCode)
	}
	body := readJSON(t, res)
	errObj, _ := body["error"].(map[string]any)
	if errObj == nil || errObj["code"] != "unauthorized" {
		t.Errorf("body = %+v; want unauthorized envelope", body)
	}
}

// TestAuthExpiredCookieStrippedAndAnonymous asserts that a cookie pointing
// at an unknown / expired session clears the cookie AND treats the
// request as anonymous (status 200 on a no-gate handler), per Phase C.
func TestAuthExpiredCookieStrippedAndAnonymous(t *testing.T) {
	t.Parallel()
	ts, srv := newServerWithUsers(t, nil)
	srv.router.Get("/__anonprobe", func(w http.ResponseWriter, r *http.Request) {
		u := ctxUser(r)
		if u == nil {
			w.Header().Set("X-User", "<nil>")
		} else {
			w.Header().Set("X-User", u.Handle)
		}
		w.WriteHeader(http.StatusOK)
	})

	req, _ := http.NewRequest("GET", ts.URL+"/__anonprobe", nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "nope-not-a-real-sid"})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("status = %d; want 200 (anonymous pass-through)", res.StatusCode)
	}
	if got := res.Header.Get("X-User"); got != "<nil>" {
		t.Errorf("X-User = %q; want %q", got, "<nil>")
	}
	// Verify the cookie-strip Set-Cookie header is present.
	var stripped bool
	for _, c := range res.Cookies() {
		if c.Name == sessions.CookieName && c.Value == "" && c.MaxAge < 0 {
			stripped = true
		}
	}
	if !stripped {
		t.Errorf("expected Set-Cookie %s= Max-Age<=0; got cookies %v", sessions.CookieName, res.Cookies())
	}
}

// TestAnonymousJSONOnPublicRepo200: anonymous JSON GET on a PUBLIC repo's
// public read surface (the review list) returns 200 — the authz.CanRead
// public short-circuit. The repo-metadata GET itself is now owner-only (see
// TestRepoGetOwnerOnly), so the short-circuit is exercised here via a
// still-public sub-route.
func TestAnonymousJSONOnPublicRepo200(t *testing.T) {
	t.Parallel()
	owner := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{owner}, nil)
	seedPublicRepo(t, srv, owner.Handle, "site")

	res, err := http.Get(ts.URL + "/api/v1/repos/" + owner.Handle + "/site/reviews")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("status = %d; want 200 (anonymous on public)", res.StatusCode)
	}
}

// TestAuthedNonCollaboratorOnPublicRepo200: an authenticated stranger reading
// a PUBLIC repo's public surface (the review list) gets 200 — the
// authz.CanRead public short-circuit. The repo-metadata GET itself is now
// owner-only (see TestRepoGetOwnerOnly).
func TestAuthedNonCollaboratorOnPublicRepo200(t *testing.T) {
	t.Parallel()
	owner := aliceUser()
	stranger := eveUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{owner, stranger}, nil)
	seedPublicRepo(t, srv, owner.Handle, "site")

	res := doAuthGET(t, ts, "/api/v1/repos/"+owner.Handle+"/site/reviews", eveToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("status = %d; want 200 (authed stranger on public)", res.StatusCode)
	}
}

// TestRequireAuthMeAnonymous401 asserts /api/v1/me rejects anonymous
// callers with a 401 envelope (no Basic challenge — this is the API
// audience). Before Phase C the auth middleware did this directly;
// after Phase C the new requireAuth gate must do it.
func TestRequireAuthMeAnonymous401(t *testing.T) {
	t.Parallel()
	ts, _ := newServerWithUsers(t, nil)
	res, err := http.Get(ts.URL + "/api/v1/me")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d; want 401", res.StatusCode)
	}
	if c := res.Header.Get("WWW-Authenticate"); c != "" {
		t.Errorf("API path sent Basic challenge %q; want none", c)
	}
}

// TestRequireAuthMeAuthed200 smoke-tests that requireAuth is not
// over-gating: an authed caller still gets 200 from /api/v1/me.
func TestRequireAuthMeAuthed200(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	ts, _ := newServerWithUsers(t, []users.User{alice})
	res := doAuthGET(t, ts, "/api/v1/me", aliceToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("status = %d; want 200", res.StatusCode)
	}
}

func TestAuthAttachesULIDOnBearer(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	ts, srv := newServerWithUsers(t, []users.User{alice})

	srv.router.Get("/__authcheck", func(w http.ResponseWriter, r *http.Request) {
		if u, ok := AuthorULID(r.Context()); ok {
			w.Header().Set("X-ULID", u)
			w.WriteHeader(200)
			return
		}
		w.WriteHeader(500)
	})

	req, _ := http.NewRequest("GET", ts.URL+"/__authcheck", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Header.Get("X-ULID") != alice.ULID {
		body, _ := io.ReadAll(res.Body)
		t.Errorf("ulid header = %q want %q (status %d body %q)",
			res.Header.Get("X-ULID"), alice.ULID, res.StatusCode, body)
	}
}

func TestAuthRejectsUnknownToken(t *testing.T) {
	t.Parallel()
	ts, _ := newServerWithUsers(t, nil)
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/health", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer nope")
	res, _ := http.DefaultClient.Do(req)
	if res.StatusCode != 401 {
		t.Errorf("status = %d", res.StatusCode)
	}
}

// TestAuthAttachesOrgMemberships: the auth middleware loads the caller's
// stored org roles onto the request-scoped user, so the pure authz checks
// can consult them the same way they consult GitHubInstallations.
func TestAuthAttachesOrgMemberships(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	sqlDB := dbtest.Open(t)
	st := users.NewPostgresStore(sqlDB)
	if err := st.Add(context.Background(), alice); err != nil {
		t.Fatal(err)
	}
	ons := registry.NewOrgNamespacePostgresStore(sqlDB)
	if err := ons.Add(context.Background(), registry.OrgNamespace{Handle: "acme", GitHubOwner: "acme", CreatedByULID: alice.ULID, CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	oms := registry.NewOrgMemberPostgresStore(sqlDB)
	if err := oms.Upsert(context.Background(), registry.OrgMember{OrgHandle: "acme", UserULID: alice.ULID, Role: registry.OrgRoleAdmin, CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: repocachetest.Root(t)}
	sess := sessions.NewStore(nil)
	srv, err := New(cfg, "legacy-test-token", st, registry.NewPostgresStore(sqlDB), sess, seedDevicesForUsers(t, []users.User{alice}, sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.WithOrgMembers(oms)
	srv.router.Get("/__membercheck", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Org-Role", ctxUser(r).OrgMemberships["acme"])
		w.WriteHeader(200)
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	res := doAuthGET(t, ts, "/__membercheck", aliceToken)
	defer res.Body.Close()
	if got := res.Header.Get("X-Org-Role"); got != registry.OrgRoleAdmin {
		t.Errorf("org role = %q; want %q (status %d)", got, registry.OrgRoleAdmin, res.StatusCode)
	}
}

func TestAuthAttachesUser(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	ts, srv := newServerWithUsers(t, []users.User{alice})
	srv.router.Get("/__authcheck", func(w http.ResponseWriter, r *http.Request) {
		u := ctxUser(r)
		w.Header().Set("X-Handle", u.Handle)
		w.WriteHeader(200)
	})
	req, _ := http.NewRequest("GET", ts.URL+"/__authcheck", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, _ := http.DefaultClient.Do(req)
	if res.Header.Get("X-Handle") != "alice" {
		t.Errorf("handle = %q (status %d)", res.Header.Get("X-Handle"), res.StatusCode)
	}
}
