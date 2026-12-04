package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// repoSettingsFixture seeds the private repo rowan/widgets with its owner, an
// owner-collaborator and a read collaborator (repo grants), an unaffiliated
// user, and a site admin, each with a live session. sids/uids are keyed by
// handle.
type repoSettingsFixture struct {
	opts uiserver.Options
	base string
	bare string
	sids map[string]string
	uids map[string]string
}

func newRepoSettingsFixture(t *testing.T) *repoSettingsFixture {
	t.Helper()
	return newRepoSettingsFixtureWithOptions(t, func(*uiserver.Options) {})
}

func newRepoSettingsFixtureWithOptions(t *testing.T, mutate func(*uiserver.Options)) *repoSettingsFixture {
	t.Helper()
	_, hs, opts := testutil.NewTestServerWithOptions(t, mutate)
	f := &repoSettingsFixture{opts: opts, base: hs.URL, sids: map[string]string{}, uids: map[string]string{}}

	addUser := func(handle string, isAdmin bool) string {
		t.Helper()
		uid, _ := ulid.New()
		if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: handle, IsAdmin: isAdmin, CreatedAt: "2026-07-16T00:00:00Z"}); err != nil {
			t.Fatalf("Users.Add(%s): %v", handle, err)
		}
		sid := "sid-" + handle
		opts.Sessions.Put(context.Background(), sid, sessions.Session{
			UserULID: uid, CSRFToken: "csrf-" + handle, ExpiresAt: time.Now().Add(time.Hour),
		})
		f.sids[handle] = sid
		f.uids[handle] = uid
		return uid
	}

	owner := addUser("rowan", false)
	addUser("casey", false)
	addUser("remy", false)
	addUser("drew", false)
	addUser("root", true) // site admin, no explicit grant

	testutil.MustRegisterRepo(t, opts, "rowan", "widgets", owner) // private by default
	f.bare = testutil.RepoPath(t, opts, "rowan", "widgets")
	seedMain(t, f.bare, nil)
	for handle, role := range map[string]registry.Role{"casey": registry.RoleOwner, "remy": registry.RoleRead} {
		if err := opts.Repos.SetGrant(context.Background(), "rowan", "widgets", f.uids[handle], role, owner); err != nil {
			t.Fatalf("SetGrant(%s): %v", handle, err)
		}
	}
	return f
}

// seedMain pushes an initial main commit carrying README.md and any extra
// files (path to body) into the (already-initialized, empty) bare repo.
func seedMain(t *testing.T, bare string, files map[string]string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "--initial-branch=main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("# widgets\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	for path, body := range files {
		if err := os.MkdirAll(filepath.Join(work, filepath.Dir(path)), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(work, path), []byte(body), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	run("add", "-A")
	run("commit", "-m", "seed")
	run("push", bare, "HEAD:refs/heads/main")
	cmd := exec.Command("git", "--git-dir", bare, "symbolic-ref", "HEAD", "refs/heads/main")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("symbolic-ref: %v\n%s", err, out)
	}
}

// role is handle's granted role on rowan/widgets, "" for none.
func (f *repoSettingsFixture) role(t *testing.T, handle string) registry.Role {
	t.Helper()
	rec, found := f.opts.Repos.Get(context.Background(), "rowan", "widgets")
	if !found {
		t.Fatal("rowan/widgets vanished")
	}
	return rec.GrantRole(f.uids[handle])
}

func (f *repoSettingsFixture) get(t *testing.T, handle, path string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, f.base+path, nil)
	if handle != "" {
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return resp
}

// post issues an htmx form post as handle and returns the HX-Redirect target
// (the handlers answer htmx posts with 204 + HX-Redirect).
func (f *repoSettingsFixture) post(t *testing.T, handle, path string, form url.Values) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST %s = %d: %s", path, resp.StatusCode, body)
	}
	return resp.Header.Get("HX-Redirect")
}

func TestRepoSettings_AccessControl(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)

	// Anonymous → login redirect.
	resp := f.get(t, "", "/rowan/widgets/settings")
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || !strings.Contains(resp.Header.Get("Location"), "/login?next=") {
		t.Errorf("anonymous = %d %q; want 302 to login", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Read collaborators and unaffiliated users see a 404 — the page's
	// existence is not revealed to non-admins (same posture as org settings).
	for _, handle := range []string{"remy", "drew"} {
		resp := f.get(t, handle, "/rowan/widgets/settings")
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s GET settings = %d; want 404", handle, resp.StatusCode)
		}
	}

	// Owner, owner-collaborator (a grant), and site admin all reach the
	// page.
	for _, handle := range []string{"rowan", "casey", "root"} {
		resp := f.get(t, handle, "/rowan/widgets/settings")
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s GET settings = %d; want 200", handle, resp.StatusCode)
			continue
		}
		if !strings.Contains(string(body), `data-repo-owner>rowan</span>`) {
			t.Errorf("%s page missing owner handle", handle)
		}
	}

	// A missing repo 404s for signed-in users.
	resp = f.get(t, "rowan", "/rowan/ghost/settings")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing repo settings = %d; want 404", resp.StatusCode)
	}
}

func TestRepoSettings_RendersCollaborators(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)

	resp := f.get(t, "rowan", "/rowan/widgets/settings")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	html := string(body)

	// The rows are the repo's grants.
	for _, want := range []string{
		`data-collab-row="casey"`,
		`data-collab-row="remy"`,
		`data-remove-collab="casey"`,
		`<option value="owner" selected>owner</option>`, // casey's row
		`<option value="read" selected>read</option>`,   // remy's row
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q\nbody:\n%s", want, html)
		}
	}
}

func TestRepoSettings_AddChangeRemove(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)

	// Owner grants drew read access; it holds at once.
	target := f.post(t, "rowan", "/rowan/widgets/settings/collaborators", url.Values{"handle": {"drew"}, "role": {"read"}})
	if target != "/rowan/widgets/settings?granted=drew" {
		t.Fatalf("add redirect = %q", target)
	}
	if got := f.role(t, "drew"); got != registry.RoleRead {
		t.Fatalf("drew's role = %q; want read", got)
	}
	if html := f.page(t, "rowan", target); !strings.Contains(html, "@drew now has read access.") {
		t.Error("confirmation missing after the add")
	}

	// Refusals: unknown handle, invalid role, the repo's owner, and a grant
	// the user already holds.
	for _, tc := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"handle": {"ghost"}, "role": {"read"}}, "/rowan/widgets/settings?err=user_not_found"},
		{url.Values{"handle": {"drew"}, "role": {"sudo"}}, "/rowan/widgets/settings?err=bad_role"},
		{url.Values{"handle": {"rowan"}, "role": {"read"}}, "/rowan/widgets/settings?err=repo_owner"},
		{url.Values{"handle": {"drew"}, "role": {"read"}}, "/rowan/widgets/settings?err=no_change"},
	} {
		if got := f.post(t, "rowan", "/rowan/widgets/settings/collaborators", tc.form); got != tc.want {
			t.Errorf("add %v redirect = %q; want %q", tc.form, got, tc.want)
		}
	}

	// Role change of an existing collaborator: remy read -> write.
	target = f.post(t, "rowan", "/rowan/widgets/settings/collaborators/remy/role", url.Values{"role": {"write"}})
	if target != "/rowan/widgets/settings?granted=remy" || f.role(t, "remy") != registry.RoleWrite {
		t.Fatalf("role change redirect = %q, remy = %q; want granted and write", target, f.role(t, "remy"))
	}

	// A role change must not silently grant access to a non-collaborator,
	// and an invalid role on an existing grant still bounces.
	target = f.post(t, "rowan", "/rowan/widgets/settings/collaborators/root/role", url.Values{"role": {"write"}})
	if target != "/rowan/widgets/settings?collaborator=root&err=collab_not_found" {
		t.Fatalf("non-collab set-role redirect = %q", target)
	}
	target = f.post(t, "rowan", "/rowan/widgets/settings/collaborators/remy/role", url.Values{"role": {"sudo"}})
	if target != "/rowan/widgets/settings?collaborator=remy&err=bad_role" {
		t.Fatalf("bad-role set-role redirect = %q", target)
	}

	// Remove casey; she loses access at once, and a second remove finds no
	// grant.
	target = f.post(t, "rowan", "/rowan/widgets/settings/collaborators/casey/remove", nil)
	if target != "/rowan/widgets/settings?removed=casey" || f.role(t, "casey") != "" {
		t.Fatalf("remove redirect = %q, casey = %q; want removed and no role", target, f.role(t, "casey"))
	}
	if html := f.page(t, "rowan", target); !strings.Contains(html, "@casey no longer has access.") {
		t.Error("confirmation missing after the remove")
	}
	target = f.post(t, "rowan", "/rowan/widgets/settings/collaborators/casey/remove", nil)
	if target != "/rowan/widgets/settings?collaborator=casey&err=collab_not_found" {
		t.Fatalf("re-remove redirect = %q", target)
	}
}

// TestRepoSettings_PlanGateRefusal proves the SSR add path consults the same
// plan gate the JSON API enforces and surfaces the refusal as a banner.
func TestRepoSettings_PlanGateRefusal(t *testing.T) {
	t.Parallel()
	var gateCalls int
	f := newRepoSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.CollabQuotaExceeded = func(_ context.Context, rec *registry.Repo, ulid string) bool {
			gateCalls++
			return rec.Visibility == registry.VisibilityPrivate
		}
	})

	target := f.post(t, "rowan", "/rowan/widgets/settings/collaborators", url.Values{"handle": {"drew"}, "role": {"read"}})
	if target != "/rowan/widgets/settings?err=plan_limit" {
		t.Fatalf("gated add redirect = %q; want plan_limit", target)
	}
	if gateCalls == 0 {
		t.Fatal("plan gate was never consulted")
	}
	if got := f.role(t, "drew"); got != "" {
		t.Fatalf("gated add still granted drew %q", got)
	}

	// The refusal renders as a banner with an upgrade link.
	resp := f.get(t, "rowan", "/rowan/widgets/settings?err=plan_limit")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	if !strings.Contains(html, "member limit") {
		t.Error("plan_limit banner missing from page")
	}
	if !strings.Contains(html, `data-repo-settings-upgrade`) {
		t.Error("plan_limit banner missing the upgrade link")
	}
	// The link carries the namespace and the gate that fired, so /buy can lead
	// with the Enterprise path when rowan is already on a paid tier (#224).
	if want := `href="/buy?ns=rowan&amp;reason=private_collaborators"`; !strings.Contains(html, want) {
		t.Errorf("upgrade link missing %s", want)
	}

	// A role change of an existing collaborator is not an add and stays
	// available at the cap, matching the API (the SSR path never consults the
	// gate for role changes).
	target = f.post(t, "rowan", "/rowan/widgets/settings/collaborators/remy/role", url.Values{"role": {"write"}})
	if target != "/rowan/widgets/settings?granted=remy" {
		t.Fatalf("role change at the cap redirect = %q", target)
	}
}

// TestRepoSettings_MutationsAudited proves every SSR access change lands in
// the audit hook, and refused mutations do not.
func TestRepoSettings_MutationsAudited(t *testing.T) {
	t.Parallel()
	type row struct {
		actor, action, target string
	}
	var rows []row
	f := newRepoSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.Audit = func(_ context.Context, actorULID, action, targetType, targetID string, _ map[string]any) {
			rows = append(rows, row{actorULID, action, targetType + "/" + targetID})
		}
	})

	f.post(t, "rowan", "/rowan/widgets/settings/collaborators", url.Values{"handle": {"drew"}, "role": {"read"}})
	f.post(t, "rowan", "/rowan/widgets/settings/collaborators/remy/role", url.Values{"role": {"write"}})
	f.post(t, "rowan", "/rowan/widgets/settings/collaborators/casey/remove", nil)
	// A refused mutation must not audit: unknown user bounces before the op.
	f.post(t, "rowan", "/rowan/widgets/settings/collaborators", url.Values{"handle": {"ghost"}, "role": {"read"}})

	want := []string{"repo.grant", "repo.grant", "repo.revoke"}
	if len(rows) != len(want) {
		t.Fatalf("audit rows = %d (%v); want %d", len(rows), rows, len(want))
	}
	for i, action := range want {
		if rows[i].action != action || rows[i].target != "repo/rowan/widgets" || rows[i].actor != f.uids["rowan"] {
			t.Errorf("audit[%d] = %+v; want action=%s target=repo/rowan/widgets actor=rowan", i, rows[i], action)
		}
	}
}

// Management POSTs are gated exactly like the page: non-admins get a 404 and
// nothing changes.
func TestRepoSettings_PostsRequireAdmin(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)

	for _, handle := range []string{"remy", "drew"} {
		req, _ := http.NewRequest(http.MethodPost, f.base+"/rowan/widgets/settings/collaborators",
			strings.NewReader(url.Values{"handle": {"drew"}, "role": {"read"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST as %s: %v", handle, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s POST add = %d; want 404", handle, resp.StatusCode)
		}
	}
	if got := f.role(t, "drew"); got != "" {
		t.Fatalf("non-admin POST granted drew %q", got)
	}
}

// TestRepoSettings_HtmxLoginBounce pins the expired-session htmx behavior:
// an unauthenticated POST carrying HX-Request must get 204 + HX-Redirect to
// the login page (a 302 would swap the login page into the form target).
func TestRepoSettings_HtmxLoginBounce(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)

	wantTarget := "/login?next=" + url.QueryEscape("/rowan/widgets/settings")
	req, _ := http.NewRequest(http.MethodPost, f.base+"/rowan/widgets/settings/collaborators",
		strings.NewReader(url.Values{"handle": {"drew"}, "role": {"read"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("anonymous htmx POST: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("anonymous htmx POST = %d; want 204", resp.StatusCode)
	}
	if got := resp.Header.Get("HX-Redirect"); got != wantTarget {
		t.Errorf("HX-Redirect = %q; want %q", got, wantTarget)
	}

	// Non-htmx GETs keep the plain 302 to login.
	resp = f.get(t, "", "/rowan/widgets/settings")
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != wantTarget {
		t.Errorf("plain GET = %d %q; want 302 %q", resp.StatusCode, resp.Header.Get("Location"), wantTarget)
	}
}

// TestRepoHome_SettingsLinkVisibility proves the repo home page shows the
// "Manage access" link to admins only.
func TestRepoHome_SettingsLinkVisibility(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)

	fetch := func(handle string) string {
		t.Helper()
		resp := f.get(t, handle, "/rowan/widgets")
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s GET /rowan/widgets = %d; want 200", handle, resp.StatusCode)
		}
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}

	if html := fetch("rowan"); !strings.Contains(html, `data-testid="repo-settings-link"`) {
		t.Error("owner's repo home is missing the settings link")
	}
	if html := fetch("remy"); strings.Contains(html, `data-testid="repo-settings-link"`) {
		t.Error("read collaborator's repo home shows the settings link")
	}
}

// TestRepoSettings_OrgRepoAccess pins the org arm of the settings-page authz:
// org owners and admins reach the page via CanAdmin's isOrgAdmin arm (dana
// holds no repo grants at all), while a plain org member — who has read+write
// on the repo purely via membership — gets 404 on the page and on every
// mutation POST, with nothing granted.
func TestRepoSettings_OrgRepoAccess(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	uids := map[string]string{}
	addUser := func(handle string) string {
		t.Helper()
		uid, _ := ulid.New()
		if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: handle, CreatedAt: "2026-07-16T00:00:00Z"}); err != nil {
			t.Fatalf("Users.Add(%s): %v", handle, err)
		}
		opts.Sessions.Put(context.Background(), "sid-"+handle, sessions.Session{
			UserULID: uid, CSRFToken: "csrf-" + handle, ExpiresAt: time.Now().Add(time.Hour),
		})
		uids[handle] = uid
		return uid
	}

	alice := addUser("alice") // org owner; also the repo's OwnerULID
	addUser("dana")           // org admin; no repo rows of any kind
	addUser("bob")            // plain org member

	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", CreatedByULID: alice, CreatedAt: "2026-07-16T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	for handle, role := range map[string]string{
		"alice": registry.OrgRoleOwner,
		"dana":  registry.OrgRoleAdmin,
		"bob":   registry.OrgRoleMember,
	} {
		if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{
			OrgHandle: "acme", UserULID: uids[handle], Role: role, CreatedAt: "2026-07-16T00:00:00Z",
		}); err != nil {
			t.Fatalf("OrgMembers.Upsert(%s): %v", handle, err)
		}
	}
	testutil.MustRegisterRepo(t, opts, "acme", "site", alice)

	get := func(handle string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+"/acme/site/settings", nil)
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "sid-" + handle})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET settings as %s: %v", handle, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	// Org owner and org admin reach the page; dana proves the isOrgAdmin arm
	// alone suffices (she is neither OwnerULID nor a collaborator).
	for _, handle := range []string{"alice", "dana"} {
		if got := get(handle); got != http.StatusOK {
			t.Errorf("%s GET settings = %d; want 200", handle, got)
		}
	}

	// A plain org member has repo read+write via membership but must not see
	// the admin page.
	if got := get("bob"); got != http.StatusNotFound {
		t.Errorf("bob GET settings = %d; want 404", got)
	}

	// All three mutation POSTs 404 for bob (raw form posts, same shape as
	// TestRepoSettings_PostsRequireAdmin).
	post := func(path string, form url.Values) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, hs.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "sid-bob"})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s as bob: %v", path, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for path, form := range map[string]url.Values{
		"/acme/site/settings/collaborators":              {"handle": {"dana"}, "role": {"read"}},
		"/acme/site/settings/collaborators/alice/role":   {"role": {"read"}},
		"/acme/site/settings/collaborators/alice/remove": nil,
	} {
		if got := post(path, form); got != http.StatusNotFound {
			t.Errorf("bob POST %s = %d; want 404", path, got)
		}
	}

	// Nothing was written.
	rec, found := opts.Repos.Get(context.Background(), "acme", "site")
	if !found {
		t.Fatal("acme/site vanished")
	}
	if len(rec.OwnerCollabs)+len(rec.WriteCollabs)+len(rec.ReadCollabs) != 0 {
		t.Errorf("collaborator rows appeared: owner=%v write=%v read=%v",
			rec.OwnerCollabs, rec.WriteCollabs, rec.ReadCollabs)
	}
}
