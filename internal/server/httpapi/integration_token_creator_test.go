package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// creatorFixture is a server with a personal repo (tester/demo, owned by
// tester) and an org repo (acme/app), and the stores a test changes to
// take a token's creator's admin away.
type creatorFixture struct {
	t     *testing.T
	ts    *httptest.Server
	srv   *Server
	users *users.PostgresStore
	repos *registry.PostgresStore
	orgs  *registry.OrgMemberPostgresStore
	ints  *integrations.Store
	// ids are the users' ULIDs by handle.
	ids map[string]string
	n   int
}

// newCreatorFixture makes users tester (owns tester/demo), alice and
// carol (no rights yet) and root (a site admin with no grant).
func newCreatorFixture(t *testing.T) *creatorFixture {
	t.Helper()
	return newCreatorFixtureReading(t, nil)
}

// newCreatorFixtureReading is newCreatorFixture with the server reading
// users through wrap(f.users) when wrap is set.
func newCreatorFixtureReading(t *testing.T, wrap func(users.Store) users.Store) *creatorFixture {
	t.Helper()
	ctx := context.Background()
	root := repocachetest.Root(t)
	for _, r := range [][2]string{{"tester", "demo"}, {"acme", "app"}} {
		if err := repotest.CreateWithOptions(root, r[0], r[1], repo.CreateOptions{Seed: true}); err != nil {
			t.Fatal(err)
		}
	}
	sqlDB := dbtest.Open(t)
	f := &creatorFixture{t: t, users: users.NewPostgresStore(sqlDB), repos: registry.NewPostgresStore(sqlDB),
		orgs: registry.NewOrgMemberPostgresStore(sqlDB), ints: integrations.NewStore(sqlDB, sqlDB, "server-secret"), ids: map[string]string{}}
	for _, h := range []string{"tester", "alice", "carol", "root"} {
		id, _ := ulid.New()
		f.ids[h] = id
		if err := f.users.Add(ctx, users.User{ULID: id, Handle: h, IsAdmin: h == "root", CreatedAt: "2026-11-22T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range [][2]string{{"tester", "demo"}, {"acme", "app"}} {
		if err := f.repos.Create(ctx, registry.Repo{ID: repotest.ID(r[0], r[1]), Namespace: r[0], Name: r[1], OwnerULID: f.ids["tester"],
			CreatedAt: "2026-11-22T00:00:00Z", Visibility: registry.VisibilityPrivate}); err != nil {
			t.Fatal(err)
		}
	}
	ds := devices.NewPostgresStore(sqlDB)
	dev, _ := ulid.New()
	if err := ds.Create(ctx, devices.Device{ULID: dev, UserULID: f.ids["tester"], Name: "d", TokenHash: auth.HashToken("test-token"), CreatedAt: "2026-11-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	var usrs users.Store = f.users
	if wrap != nil {
		usrs = wrap(f.users)
	}
	s, err := New(&config.Config{Listen: "127.0.0.1:0", RepoRoot: root}, "test-token", usrs, f.repos, sessions.NewStore(nil), ds, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.WithAdminDB(sqlDB)
	s.WithOrgMembers(f.orgs)
	s.WithIntegrations(f.ints)
	s.WithCIConnectors(connect.Registry{"buildkite": buildkite.CI{}})
	f.srv = s
	f.ts = httptest.NewServer(s.Handler())
	t.Cleanup(f.ts.Close)
	return f
}

// token connects a new integration to ns/name and makes its token as
// handle ("" for a token from before creators were recorded).
func (f *creatorFixture) token(ns, name, handle string) string {
	f.t.Helper()
	ctx := context.Background()
	f.n++
	in, err := f.ints.Create(ctx, integrations.Integration{RepoID: repotest.ID(ns, name), Kind: "buildkite", Job: integrations.JobCI,
		RemoteID: "acme/p" + string(rune('a'+f.n)), CreatedBy: f.ids[handle]})
	if err != nil {
		f.t.Fatal(err)
	}
	tok, _, err := f.ints.NewToken(ctx, in.ID, integrations.TokenFetch, f.ids[handle], integrations.TokenSpec{Scopes: []string{integrations.ScopeChecks}})
	if err != nil {
		f.t.Fatal(err)
	}
	return tok
}

// fetch asks for ns/name's upload-pack advertisement with token, as a CI
// agent's clone does first, and answers the status and body.
func (f *creatorFixture) fetch(ns, name, token string) (int, string) {
	f.t.Helper()
	req, _ := http.NewRequest("GET", f.ts.URL+"/"+ns+"/"+name+".git/info/refs?service=git-upload-pack", nil)
	req.SetBasicAuth("ci", token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func (f *creatorFixture) grant(handle string, role registry.Role) {
	f.t.Helper()
	if err := f.repos.SetGrant(context.Background(), "tester", "demo", f.ids[handle], role, f.ids["tester"]); err != nil {
		f.t.Fatal(err)
	}
}

// wantWorks and wantRefused check a fetch with token, which says why it
// is refused and how to fix it.
func (f *creatorFixture) wantWorks(ns, name, token, why string) {
	f.t.Helper()
	if status, body := f.fetch(ns, name, token); status != 200 {
		f.t.Fatalf("%s: fetch = %d %s, want 200", why, status, body)
	}
}

func (f *creatorFixture) wantRefused(ns, name, token, why string) {
	f.t.Helper()
	status, body := f.fetch(ns, name, token)
	if status != http.StatusForbidden || !strings.Contains(body, "no longer administers this repo") || !strings.Contains(body, "Settings > CI checks") {
		f.t.Fatalf("%s: fetch = %d %q, want 403 naming the creator and the fix", why, status, body)
	}
}

func TestTokenStopsWhenItsCreatorIsDemoted(t *testing.T) {
	t.Parallel()
	f := newCreatorFixture(t)
	f.grant("alice", registry.RoleOwner)
	tok := f.token("tester", "demo", "alice")
	f.wantWorks("tester", "demo", tok, "creator administers the repo")
	f.grant("alice", registry.RoleWrite)
	f.wantRefused("tester", "demo", tok, "creator demoted to write")
	// git prints the reason in the CI log.
	out, err := exec.Command("git", "clone", strings.Replace(f.ts.URL, "http://", "http://ci:"+tok+"@", 1)+"/tester/demo.git", filepath.Join(t.TempDir(), "c")).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "remote: "+tokenCreatorLapsedMsg) {
		t.Fatalf("git clone with the token: %v\n%s\nwant it to print the reason", err, out)
	}
	// The checks API refuses it too, with the same reason.
	req, _ := http.NewRequest("POST", f.ts.URL+"/api/v1/repos/tester/demo/commits/"+strings.Repeat("ab", 20)+"/checks", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "token_creator_not_admin") {
		t.Fatalf("checks API with the token = %d %s, want 403 token_creator_not_admin", res.StatusCode, b)
	}
	// Admin again, it works again: nothing was revoked.
	f.grant("alice", registry.RoleOwner)
	f.wantWorks("tester", "demo", tok, "creator made admin again")
}

func TestTokenStopsWhenItsCreatorLeavesTheOrg(t *testing.T) {
	t.Parallel()
	f := newCreatorFixture(t)
	ctx := context.Background()
	if err := db.New(f.srv.sqlDB).InsertOrgNamespace(ctx, db.InsertOrgNamespaceParams{Handle: "acme", CreatedByULID: f.ids["tester"], CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := f.orgs.Upsert(ctx, registry.OrgMember{OrgHandle: "acme", UserULID: f.ids["carol"], Role: registry.OrgRoleAdmin, CreatedAt: "2026-11-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	tok := f.token("acme", "app", "carol")
	f.wantWorks("acme", "app", tok, "creator is an org admin")
	if err := f.orgs.Remove(ctx, "acme", f.ids["carol"]); err != nil {
		t.Fatal(err)
	}
	f.wantRefused("acme", "app", tok, "creator removed from the org")
}

func TestTokenStopsWhenItsCreatorIsDisabled(t *testing.T) {
	t.Parallel()
	f := newCreatorFixture(t)
	f.grant("alice", registry.RoleOwner)
	tok := f.token("tester", "demo", "alice")
	f.wantWorks("tester", "demo", tok, "creator administers the repo")
	disabled := true
	if _, err := f.users.SetAccess(context.Background(), f.ids["alice"], users.AccessChange{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	f.wantRefused("tester", "demo", tok, "creator disabled")
}

func TestTokenStopsWhenItsCreatorIsDeleted(t *testing.T) {
	t.Parallel()
	f := newCreatorFixture(t)
	f.grant("alice", registry.RoleOwner)
	tok := f.token("tester", "demo", "alice")
	if _, err := f.repos.RemoveGrant(context.Background(), "tester", "demo", f.ids["alice"]); err != nil {
		t.Fatal(err)
	}
	if err := f.users.Delete(context.Background(), f.ids["alice"]); err != nil {
		t.Fatal(err)
	}
	f.wantRefused("tester", "demo", tok, "creator deleted")
}

// A site admin administers every repo, so a token one made keeps working
// with no grant; an unattributed token (from before creators were
// recorded) keeps working too.
func TestTokenOfSiteAdminOrNoOneKeepsWorking(t *testing.T) {
	t.Parallel()
	f := newCreatorFixture(t)
	f.wantWorks("tester", "demo", f.token("tester", "demo", "root"), "site admin creator")
	f.wantWorks("tester", "demo", f.token("tester", "demo", ""), "unattributed token")
}

// The first refusal of a credential is audited; a CI loop retrying it
// writes no more rows.
func TestCreatorLapseIsAuditedOnce(t *testing.T) {
	t.Parallel()
	f := newCreatorFixture(t)
	f.grant("alice", registry.RoleOwner)
	tok := f.token("tester", "demo", "alice")
	f.grant("alice", registry.RoleWrite)
	for range 5 {
		f.wantRefused("tester", "demo", tok, "creator demoted")
	}
	rows := auditArgsFor(t, f.srv, "integration.creator_not_admin")
	if len(rows) != 1 || !strings.Contains(rows[0], f.ids["alice"]) || !strings.Contains(rows[0], `"credential":"token"`) {
		t.Fatalf("audit rows = %v, want one naming the token and its creator", rows)
	}
}

// The integrations list (the settings page's source) marks the token and
// the signing secret whose maker no longer administers the repo.
func TestIntegrationsListMarksCreatorNoLongerAdmin(t *testing.T) {
	t.Parallel()
	f := newCreatorFixture(t)
	f.grant("alice", registry.RoleOwner)
	f.token("tester", "demo", "alice")
	list := func() map[string]any {
		t.Helper()
		req, _ := http.NewRequest("GET", f.ts.URL+"/api/v1/repos/tester/demo/integrations", nil)
		req.Header.Set("Authorization", "Bearer test-token")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var got struct {
			Integrations []map[string]any `json:"integrations"`
		}
		if err := json.NewDecoder(res.Body).Decode(&got); err != nil || len(got.Integrations) != 1 {
			t.Fatalf("list = %v, %v", got, err)
		}
		return got.Integrations[0]
	}
	if in := list(); in["token_creator_not_admin"] != nil || in["secret_creator_not_admin"] != nil {
		t.Fatalf("listed while alice administers the repo = %v", in)
	}
	f.grant("alice", registry.RoleWrite)
	if in := list(); in["token_creator_not_admin"] != true || in["secret_creator_not_admin"] != true {
		t.Fatalf("listed after alice was demoted = %v, want both marked", in)
	}
}

// failingUserReads is a users store whose batch read fails, as a database
// error does.
type failingUserReads struct{ users.Store }

func (failingUserReads) ByULIDs(context.Context, []string) (map[string]*users.User, error) {
	return nil, errors.New("db: injected failure")
}

// A failed read of the creator is not a lapse: the token is answered 503
// unavailable, as a failed integration lookup is, and nothing is audited.
func TestCreatorReadFailureAnswersUnavailable(t *testing.T) {
	t.Parallel()
	f := newCreatorFixtureReading(t, func(s users.Store) users.Store { return failingUserReads{s} })
	f.grant("alice", registry.RoleOwner)
	tok := f.token("tester", "demo", "alice")
	if status, body := f.fetch("tester", "demo", tok); status != http.StatusServiceUnavailable {
		t.Fatalf("fetch with the creator unreadable = %d %q, want 503", status, body)
	}
	if rows := auditArgsFor(t, f.srv, "integration.creator_not_admin"); len(rows) != 0 {
		t.Fatalf("audit rows = %v, want none for a failed read", rows)
	}
}
