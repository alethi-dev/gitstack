package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// stubOrgProvider is a githubapp.Provider fake whose only live methods are
// ListUserInstallations and ConfirmOrgMembership. The org-create path (in
// local mode) never calls any other provider method, so the embedded nil
// interface is never dereferenced. listCalls counts ListUserInstallations
// invocations so tests can prove the home render does NOT hit GitHub (the
// panel loads its org list lazily). GitHub confirms the viewer as an admin
// of every org except those in nonMembers (outside collaborators) and
// plainMembers (members without the admin role).
type stubOrgProvider struct {
	githubapp.Provider
	installs     []githubapp.UserInstallation
	nonMembers   map[string]bool
	plainMembers map[string]bool
	listCalls    atomic.Int64
}

func (p *stubOrgProvider) ListUserInstallations(context.Context, string) ([]githubapp.UserInstallation, error) {
	p.listCalls.Add(1)
	return p.installs, nil
}

func (p *stubOrgProvider) ConfirmOrgMembership(_ context.Context, _, org string) (githubapp.OrgMembership, error) {
	if p.nonMembers[org] {
		return githubapp.OrgMembership{}, githubapp.ErrNotOrgMember
	}
	if p.plainMembers[org] {
		return githubapp.OrgMembership{Role: githubapp.OrgRoleMember}, nil
	}
	return githubapp.OrgMembership{Role: githubapp.OrgRoleAdmin}, nil
}

// orgCreateFixture boots a test server in local GitHub App mode with a
// signed-in viewer holding the given installation ids, and a provider that
// reports installs as the viewer's installations. Returns the base URL, the
// options, the viewer ULID, and the session id.
func orgCreateFixture(t *testing.T, installs []githubapp.UserInstallation, heldInstallations []int64) (string, uiserver.Options, string, string) {
	t.Helper()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppMode = "local"
		opts.GitHubAppProvider = &stubOrgProvider{installs: installs}
	})
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		// A connected GitHub account; one with only an installation
		// connects first (TestOrgCreateForm_ConnectFirst).
		ULID: uid, Handle: "alice", DisplayName: "Alice", GitHubID: 1, GitHubLogin: "alice",
		CreatedAt: "2026-05-22T00:00:00Z", GitHubInstallations: heldInstallations,
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour),
	})
	return hs.URL, opts, uid, sid
}

func postOrgCreate(t *testing.T, base, sid, installationID string) *http.Response {
	t.Helper()
	form := url.Values{"installation_id": {installationID}}
	req, _ := http.NewRequest(http.MethodPost, base+"/-/orgs/create", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /-/orgs/create: %v", err)
	}
	return resp
}

// TestHandleNamespace_ShowsOrgCreatePanelOnOwnHome verifies the "New
// organization" panel renders on the viewer's own home with their installed
// GitHub orgs as choices, and is not shown to anonymous visitors.
func TestHandleNamespace_ShowsOrgCreatePanelOnOwnHome(t *testing.T) {
	t.Parallel()
	base, opts, _, sid := orgCreateFixture(t,
		[]githubapp.UserInstallation{{ID: 1, Account: "acme"}}, []int64{1})

	req, _ := http.NewRequest(http.MethodGet, base+"/alice", nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /alice: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	// The panel is titled "Organizations" and shows the viewer's memberships
	// (none here) plus a "New organization" creator that loads its GitHub org
	// picker on demand -- the picker itself is NOT rendered until opened.
	for _, want := range []string{
		`id="organizations-card"`,
		`You are not a member of any organization yet.`,
		`data-org-create-open`,
		`hx-get="/-/orgs/new"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("own-home organizations panel missing %q\nbody:\n%s", want, html)
		}
	}
	for _, absent := range []string{`name="installation_id"`, `>acme</option>`} {
		if strings.Contains(html, absent) {
			t.Errorf("home render eagerly rendered the picker (%q); it should load on demand", absent)
		}
	}
	// Proof the home render made NO GitHub call: the installations lookup only
	// runs when the viewer opens the creator (GET /-/orgs/new).
	if n := opts.GitHubAppProvider.(*stubOrgProvider).listCalls.Load(); n != 0 {
		t.Errorf("home render called ListUserInstallations %d times; want 0 (lazy)", n)
	}

	// Anonymous visitors never see the organizations panel.
	anonReq, _ := http.NewRequest(http.MethodGet, base+"/alice", nil)
	anonResp, err := http.DefaultClient.Do(anonReq)
	if err != nil {
		t.Fatalf("GET /alice (anon): %v", err)
	}
	defer anonResp.Body.Close()
	anonBody, _ := io.ReadAll(anonResp.Body)
	if strings.Contains(string(anonBody), `id="organizations-card"`) {
		t.Errorf("anonymous view leaks the organizations panel")
	}
}

// TestHandleNamespace_ListsOrgMemberships verifies the Organizations panel
// lists the orgs the viewer belongs to, each with the role they hold, sourced
// from local membership state (no GitHub call).
func TestHandleNamespace_ListsOrgMemberships(t *testing.T) {
	t.Parallel()
	base, opts, uid, sid := orgCreateFixture(t, nil, nil)
	for _, o := range []struct{ handle, role string }{
		{"acme", registry.OrgRoleOwner},
		{"globex", registry.OrgRoleMember},
	} {
		if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
			Handle: o.handle, GitHubOwner: o.handle, CreatedByULID: uid, CreatedAt: "2026-07-10T00:00:00Z",
		}); err != nil {
			t.Fatalf("OrgNamespaces.Add(%s): %v", o.handle, err)
		}
		if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{
			OrgHandle: o.handle, UserULID: uid, Role: o.role, CreatedAt: "2026-07-10T00:00:00Z",
		}); err != nil {
			t.Fatalf("OrgMembers.Upsert(%s): %v", o.handle, err)
		}
	}

	req, _ := http.NewRequest(http.MethodGet, base+"/alice", nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /alice: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	for _, want := range []string{
		`data-org-membership="acme"`,
		`data-org-membership-role>owner</span>`,
		`data-org-membership="globex"`,
		`data-org-membership-role>member</span>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("organizations panel missing %q\nbody:\n%s", want, html)
		}
	}
	if strings.Contains(html, `You are not a member of any organization yet.`) {
		t.Error("panel shows the empty state despite the viewer having memberships")
	}
	if n := opts.GitHubAppProvider.(*stubOrgProvider).listCalls.Load(); n != 0 {
		t.Errorf("listing memberships called GitHub %d times; want 0 (local data)", n)
	}
}

// TestHandleOrgCreateForm_LoadsPicker verifies the lazy panel's on-open fetch
// (GET /-/orgs/new) returns the populated picker, and only then hits GitHub.
func TestHandleOrgCreateForm_LoadsPicker(t *testing.T) {
	t.Parallel()
	base, opts, _, sid := orgCreateFixture(t,
		[]githubapp.UserInstallation{{ID: 1, Account: "acme"}}, []int64{1})

	req, _ := http.NewRequest(http.MethodGet, base+"/-/orgs/new", nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /-/orgs/new: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	for _, want := range []string{`id="github-org-create-form"`, `name="installation_id"`, `>acme</option>`} {
		if !strings.Contains(html, want) {
			t.Errorf("loaded picker missing %q\nbody:\n%s", want, html)
		}
	}
	if n := opts.GitHubAppProvider.(*stubOrgProvider).listCalls.Load(); n != 1 {
		t.Errorf("ListUserInstallations calls = %d; want 1 (fetched on open)", n)
	}

	// The picker fetch is gated like the rest of the panel: anonymous callers
	// are bounced to login, never served the org list.
	anonReq, _ := http.NewRequest(http.MethodGet, base+"/-/orgs/new", nil)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	anonResp, err := client.Do(anonReq)
	if err != nil {
		t.Fatalf("GET /-/orgs/new (anon): %v", err)
	}
	defer anonResp.Body.Close()
	if anonResp.StatusCode != http.StatusFound {
		t.Errorf("anon GET /-/orgs/new = %d; want 302 to login", anonResp.StatusCode)
	}
}

func TestHandleOrgCreate_Success(t *testing.T) {
	t.Parallel()
	base, opts, uid, sid := orgCreateFixture(t,
		[]githubapp.UserInstallation{{ID: 7, Account: "acme"}}, []int64{7})

	resp := postOrgCreate(t, base, sid, "7")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d; want 204\n%s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("HX-Redirect"); got != "/acme" {
		t.Errorf("HX-Redirect = %q; want /acme", got)
	}
	org, ok := opts.OrgNamespaces.ByHandle(context.Background(), "acme")
	if !ok {
		t.Fatal("org namespace acme not created")
	}
	if org.InstallationID != 7 {
		t.Errorf("InstallationID = %d; want 7", org.InstallationID)
	}
	if org.CreatedByULID != uid {
		t.Errorf("CreatedByULID = %q; want %q", org.CreatedByULID, uid)
	}
	member, ok := opts.OrgMembers.Get(context.Background(), "acme", uid)
	if !ok || member.Role != registry.OrgRoleOwner {
		t.Fatalf("creator not seeded as owner: member=%+v ok=%v", member, ok)
	}
}

// TestHandleOrgCreate_RejectsNonMember: the viewer holds a DIFFERENT
// installation than the one posted, so the org resolves to nothing they hold
// and creation is refused, creating no namespace.
func TestHandleOrgCreate_RejectsNonMember(t *testing.T) {
	t.Parallel()
	base, opts, _, sid := orgCreateFixture(t,
		[]githubapp.UserInstallation{{ID: 7, Account: "acme"}}, []int64{9})

	resp := postOrgCreate(t, base, sid, "7")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200\n%s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "You can create a GitStack organization only for a GitHub organization you are an admin of, with the GitStack App installed.") {
		t.Errorf("missing not-installed error\nbody:\n%s", body)
	}
	if _, ok := opts.OrgNamespaces.ByHandle(context.Background(), "acme"); ok {
		t.Error("org namespace created for a non-member")
	}
}

// TestHandleOrgCreate_HandleCollision: the org login already belongs to a
// GitStack user, so EnsureOrg's collision guard fires and surfaces a friendly
// message.
func TestHandleOrgCreate_HandleCollision(t *testing.T) {
	t.Parallel()
	base, opts, _, sid := orgCreateFixture(t,
		[]githubapp.UserInstallation{{ID: 7, Account: "acme"}}, []int64{7})
	otherULID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: otherULID, Handle: "acme", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add(acme): %v", err)
	}

	resp := postOrgCreate(t, base, sid, "7")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "That name already belongs to a GitStack user.") {
		t.Errorf("missing collision error\nbody:\n%s", body)
	}
	if _, ok := opts.OrgNamespaces.ByHandle(context.Background(), "acme"); ok {
		t.Error("org namespace created despite user collision")
	}
}

// TestHandleOrgCreate_OccupiedNamespace: the org login matches a deleted
// account's leftover repos (#133); creation fails closed with the operator
// message and no namespace row.
func TestHandleOrgCreate_OccupiedNamespace(t *testing.T) {
	t.Parallel()
	base, opts, _, sid := orgCreateFixture(t,
		[]githubapp.UserInstallation{{ID: 7, Account: "ghost"}}, []int64{7})
	// A repo under "ghost" whose owner is no longer a user: the residue guard
	// must refuse the claim.
	testutil.MustRegisterRepo(t, opts, "ghost", "legacy", "dead-ulid")

	resp := postOrgCreate(t, base, sid, "7")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "still holds repositories from a deleted account") {
		t.Errorf("missing occupied-namespace error\nbody:\n%s", body)
	}
	if _, ok := opts.OrgNamespaces.ByHandle(context.Background(), "ghost"); ok {
		t.Error("org namespace created despite occupancy refusal")
	}
}

// TestHandleOrgCreate_ReservedName: a reserved GitHub login (GitHub allows an
// org named "settings") surfaces the not-available message, not a 500.
func TestHandleOrgCreate_ReservedName(t *testing.T) {
	t.Parallel()
	base, opts, _, sid := orgCreateFixture(t,
		[]githubapp.UserInstallation{{ID: 7, Account: "settings"}}, []int64{7})

	resp := postOrgCreate(t, base, sid, "7")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "That organization name is not available on GitStack.") {
		t.Errorf("missing reserved-name error\nbody:\n%s", body)
	}
	if _, ok := opts.OrgNamespaces.ByHandle(context.Background(), "settings"); ok {
		t.Error("org namespace created for a reserved name")
	}
}

// TestHandleOrgCreate_AlreadyExistsNavigates: re-creating an existing org just
// redirects to it (idempotent), rather than erroring.
func TestHandleOrgCreate_AlreadyExistsNavigates(t *testing.T) {
	t.Parallel()
	base, opts, uid, sid := orgCreateFixture(t,
		[]githubapp.UserInstallation{{ID: 7, Account: "acme"}}, []int64{7})
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", InstallationID: 7,
		CreatedByULID: uid, CreatedAt: "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	if err := opts.OrgMembers.SeedOwner(context.Background(), "acme", uid, "2026-05-22T00:00:00Z"); err != nil {
		t.Fatalf("SeedOwner: %v", err)
	}

	resp := postOrgCreate(t, base, sid, "7")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d; want 204\n%s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("HX-Redirect"); got != "/acme" {
		t.Errorf("HX-Redirect = %q; want /acme", got)
	}
}

// TestHandleOrgCreate_RejectsOutsideCollaborator: the viewer holds the org's
// installation because they collaborate on one of its repos, but GitHub does
// not confirm they are an org member. Creating the org would make them its
// owner, so the picker must not offer it and a forged post must be refused.
func TestHandleOrgCreate_RejectsOutsideCollaborator(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppMode = "local"
		opts.GitHubAppProvider = &stubOrgProvider{
			installs:   []githubapp.UserInstallation{{ID: 7, Account: "acme"}},
			nonMembers: map[string]bool{"acme": true},
		}
	})
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		// A connected GitHub account; one with only an installation
		// connects first (TestOrgCreateForm_ConnectFirst).
		ULID: uid, Handle: "alice", DisplayName: "Alice", GitHubID: 1, GitHubLogin: "alice",
		CreatedAt: "2026-05-22T00:00:00Z", GitHubInstallations: []int64{7},
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour),
	})

	resp := postOrgCreate(t, hs.URL, sid, "7")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200\n%s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "You can create a GitStack organization only for a GitHub organization you are an admin of, with the GitStack App installed.") {
		t.Errorf("missing refusal\nbody:\n%s", body)
	}
	if _, ok := opts.OrgNamespaces.ByHandle(context.Background(), "acme"); ok {
		t.Fatal("org namespace created for an outside collaborator")
	}
}

// A plain member of an org on GitHub can't create its GitStack org: they
// would become its owner. The picker leaves it out and says why, and a
// forged post is refused. Before the fix any confirmed member could.
func TestHandleOrgCreate_RejectsPlainMember(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppMode = "local"
		opts.GitHubAppProvider = &stubOrgProvider{
			installs:     []githubapp.UserInstallation{{ID: 7, Account: "acme"}, {ID: 8, Account: "globex"}},
			plainMembers: map[string]bool{"acme": true},
		}
	})
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID: uid, Handle: "alice", DisplayName: "Alice", GitHubID: 1, GitHubLogin: "alice",
		CreatedAt: "2026-05-22T00:00:00Z", GitHubInstallations: []int64{7, 8},
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour),
	})

	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/-/orgs/new", nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	picker, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if strings.Contains(string(picker), `>acme</option>`) || !strings.Contains(string(picker), `>globex</option>`) {
		t.Errorf("picker should offer globex (admin) and not acme (member)\nbody:\n%s", picker)
	}
	if !strings.Contains(string(picker), "You&#39;re a member of acme on GitHub, not an admin. An admin of the organization creates it on GitStack and adds you.") {
		t.Errorf("picker does not say why acme is missing\nbody:\n%s", picker)
	}

	resp := postOrgCreate(t, hs.URL, sid, "7")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "you are an admin of") {
		t.Errorf("missing refusal\nbody:\n%s", body)
	}
	if _, ok := opts.OrgNamespaces.ByHandle(context.Background(), "acme"); ok {
		t.Fatal("org namespace created for a plain member")
	}
}

// An org on GitStack is matched by its GitHub id: a GitHub org that took
// an existing org's login (after a rename or a deletion) is a different
// account, and creating "it" must not lead into the existing org. Before
// the fix the login alone matched.
func TestHandleOrgCreate_RefusesOrgOfAnotherGitHubAccount(t *testing.T) {
	t.Parallel()
	base, opts, uid, sid := orgCreateFixture(t,
		[]githubapp.UserInstallation{{ID: 7, Account: "acme", AccountID: 5}}, []int64{7})
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", GitHubID: 77, InstallationID: 3,
		CreatedByULID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", CreatedAt: "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	resp := postOrgCreate(t, base, sid, "7")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "belongs to a different GitHub account") {
		t.Errorf("missing refusal\nbody:\n%s", body)
	}
	if _, member := opts.OrgMembers.Get(context.Background(), "acme", uid); member {
		t.Error("the viewer joined an org made for another GitHub account")
	}
	if org, _ := opts.OrgNamespaces.ByHandle(context.Background(), "acme"); org.GitHubID != 77 {
		t.Errorf("org id = %d; a recorded id must never change", org.GitHubID)
	}
}
