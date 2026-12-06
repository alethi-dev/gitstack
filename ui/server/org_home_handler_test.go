package server_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// orgHomeUser adds a user with a session, optionally as an acme member with
// role, and returns the session id.
func orgHomeUser(t *testing.T, opts uiserver.Options, handle, role string) (string, string) {
	t.Helper()
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: handle, CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add(%s): %v", handle, err)
	}
	if role != "" {
		if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{OrgHandle: "acme", UserULID: uid, Role: role, CreatedAt: "2026-06-17T00:00:00Z"}); err != nil {
			t.Fatalf("OrgMembers.Upsert(%s): %v", handle, err)
		}
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-" + handle, ExpiresAt: time.Now().Add(time.Hour)})
	return uid, sid
}

// orgHomeGetAnon fetches url without a session.
func orgHomeGetAnon(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d\n%s", url, resp.StatusCode, body)
	}
	return string(body)
}

// TestOrgHome_OwnerGetsDashboardLayout pins the org home's shape for an org
// owner: compact header with role and settings, the GitHub popovers posting
// to the org, the org-only repo table with filter, sort, and pager but no
// scope tabs, and the stack legend without an Organizations card.
func TestOrgHome_OwnerGetsDashboardLayout(t *testing.T) {
	t.Parallel()
	base, sid, _ := dashboardFixture(t, 2, 12)
	_, html := dashboardGet(t, base+"/acme?view=repos", sid, nil)
	for _, want := range []string{
		`data-org-badge>Organization</span>`,
		`>@acme</span>`,
		`id="dashboard-repo-count">12 repositories</span>`,
		`data-org-role="owner"`,
		`href="/acme/-/settings" data-org-settings-link>`,
		`href="/acme/-/members" data-org-members-stat>`,
		`id="github-import-card"`,
		`id="github-create-card"`,
		`data-popover`,
		`hx-post="/acme/import/github"`,
		`hx-post="/acme/create/github"`,
		`id="dashboard-repo-filter"`,
		`id="dashboard-repo-sort"`,
		`hx-get="/acme"`,
		`data-dashboard-range>1-10 of 12</span>`,
		`href="/acme?page=2&amp;view=repos"`,
		`data-dashboard-switch`, // an owner is a member: the view switch
		`data-dashboard-repo="acme/org00"`,
		`data-dashboard-private>`,
		`aria-label="Stack legend"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("org home missing %q", want)
		}
	}
	for _, gone := range []string{
		`data-dashboard-scope=`,   // no scope tabs on a one-namespace page
		`id="organizations-card"`, // no Organizations card
		`data-dashboard-repo="alice/`,
		`>About<`,
		`Owned repositories`,
	} {
		if strings.Contains(html, gone) {
			t.Errorf("org home renders %q", gone)
		}
	}
	if strings.Contains(html, "—") {
		t.Error("org home renders an em-dash")
	}
}

// TestOrgHome_TableNavigation pages and filters the org table through its
// fragment, and a plain GET of the same URL renders the full page there.
func TestOrgHome_TableNavigation(t *testing.T) {
	t.Parallel()
	base, sid, _ := dashboardFixture(t, 1, 12)
	frag := map[string]string{"HX-Request": "true", "HX-Target": "dashboard-repos"}
	resp, page2 := dashboardGet(t, base+"/acme?page=2&sort=name", sid, frag)
	if !strings.Contains(resp.Header.Get("Vary"), "HX-Target") {
		t.Errorf("Vary = %q", resp.Header.Get("Vary"))
	}
	if strings.Contains(page2, "<html") || strings.Contains(page2, "<script") {
		t.Fatalf("fragment carries page chrome or a script:\n%s", page2)
	}
	for _, want := range []string{`data-page="2"`, `data-dashboard-range>11-12 of 12</span>`, `data-dashboard-repo="acme/org11"`, `href="/acme?sort=name&amp;view=repos"`} {
		if !strings.Contains(page2, want) {
			t.Errorf("page 2 fragment missing %q\n%s", want, page2)
		}
	}
	if strings.Contains(page2, `dashboard-repo-tabs`) || strings.Contains(page2, `scope=`) {
		t.Errorf("org fragment carries scope tabs or scope state:\n%s", page2)
	}
	_, filtered := dashboardGet(t, base+"/acme?q=org01", sid, frag)
	if n := strings.Count(filtered, `data-dashboard-repo=`); n != 1 {
		t.Errorf("filter org01 rows = %d; want 1\n%s", n, filtered)
	}
	_, full := dashboardGet(t, base+"/acme?page=2&view=repos", sid, map[string]string{"HX-Request": "true"})
	if !strings.Contains(full, "<html") || !strings.Contains(full, `data-dashboard-range>11-12 of 12</span>`) {
		t.Error("full page at ?page=2&view=repos did not render page 2")
	}
}

// TestOrgHome_QueueIsTheOrgsSlice seeds stale stacks by someone else in one
// acme repo and one of alice's personal repos: the org home queue shows only
// the acme items, while her dashboard shows both.
func TestOrgHome_QueueIsTheOrgsSlice(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 1, 2)
	for _, repo := range [][2]string{{"acme", "org00"}, {"alice", "repo00"}} {
		bare := testutil.RepoPath(t, opts, repo[0], repo[1])
		fixtures.SeedBranchStackWithUncoveredTip(t, bare)
		storetest.MarkReady(t, bare, "stack", "R2") // out for review
		// The default policy needs no LGTM, which never nudges an owner.
		commitOnMain(t, bare, map[string]string{".gitstack/policy.star": "def review(r):\n    return [lgtms(1)]\n"})
	}
	// A bare org home opens Repositories.
	if _, bare := dashboardGet(t, base+"/acme", sid, nil); !strings.Contains(bare, `data-dashboard-view="repos"`) {
		t.Error("a bare org home should open Repositories")
	}
	_, org := dashboardGet(t, base+"/acme?view=reviews", sid, nil)
	for _, want := range []string{`data-dashboard-view="reviews"`, `data-dashboard-review="acme/org00:stack"`, `href="/acme/org00/reviews/R1"`} {
		if !strings.Contains(org, want) {
			t.Errorf("org home missing %q", want)
		}
	}
	if strings.Contains(org, `/alice/repo00/reviews/`) {
		t.Error("org home Reviews view lists a personal repo's reviews")
	}
	_, dash := dashboardGet(t, base+"/alice?view=reviews", sid, nil)
	if !strings.Contains(dash, `bg-console-blue text-console-bg-0">2</span>`) || !strings.Contains(dash, `data-dashboard-review="alice/repo00:stack"`) {
		t.Error("dashboard Reviews view should still span every namespace")
	}
	_, rfrag := dashboardGet(t, base+"/acme?view=reviews&filter=open", sid, map[string]string{"HX-Request": "true", "HX-Target": "dashboard-reviews"})
	if !strings.Contains(rfrag, `id="dashboard-reviews"`) || strings.Contains(rfrag, `id="dashboard-repos"`) || strings.Contains(rfrag, `alice/repo00`) {
		t.Errorf("reviews fragment wrong:\n%s", rfrag)
	}
	_, repos := dashboardGet(t, base+"/acme?view=repos", sid, nil)
	if !strings.Contains(repos, `data-dashboard-stack="you"`) {
		t.Error("org repo table lost the stack chip needing her")
	}
}

// TestOrgHome_AccessByRole keeps the classic page's access rules: members
// read private repos and see their role and queue, but no import buttons or
// settings; outsiders and logged-out visitors see public repos only, with no
// role or queue. Stack chips still render for a logged-out visitor.
func TestOrgHome_AccessByRole(t *testing.T) {
	t.Parallel()
	base, _, opts := dashboardFixture(t, 0, 2)
	if err := opts.Repos.SetVisibility(context.Background(), "acme", "org01", registry.VisibilityPublic); err != nil {
		t.Fatalf("SetVisibility: %v", err)
	}
	bare := testutil.RepoPath(t, opts, "acme", "org01")
	fixtures.SeedBranchStackWithUncoveredTip(t, bare)
	storetest.MarkReady(t, bare, "stack", "R2") // out for review
	memberID, memberSID := orgHomeUser(t, opts, "mia", registry.OrgRoleMember)
	_, outsiderSID := orgHomeUser(t, opts, "otto", "")

	// A review in the private repo asks mia to review it.
	priv := testutil.RepoPath(t, opts, "acme", "org00")
	seedMain(t, priv, nil) // a stack needs a live branch to show
	pushed := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	rv := &store.Review{
		ReviewID: "R40", Repo: "acme/org00", BranchName: "feature", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: "01HX0000000000000000000000", Title: "tidy the api",
		Status: store.StatusOpen, CreatedAt: pushed, ReviewerULIDs: []string{memberID},
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial,
			TipSHA: strings.Repeat("6", 40), TipTreeSHA: strings.Repeat("7", 40),
			BaseSHA: strings.Repeat("8", 40), BaseTreeSHA: strings.Repeat("9", 40),
			CommitSHAs: []string{strings.Repeat("6", 40)}, BranchPushID: "p1",
			CreatedAt: pushed, PushedByULID: "01HX0000000000000000000000",
		}},
	}
	if _, err := storetest.SaveReview(context.Background(), priv, rv, ""); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}
	storetest.MarkReady(t, priv, "feature", "R40") // out for review

	_, member := dashboardGet(t, base+"/acme?view=reviews", memberSID, nil)
	for _, want := range []string{`data-org-role="member"`, `data-dashboard-switch`, `data-dashboard-review="acme/org00:feature"`, `>Review R40</a>`, `href="/acme/org00/reviews/R40"`} {
		if !strings.Contains(member, want) {
			t.Errorf("member view missing %q", want)
		}
	}
	if _, repos := dashboardGet(t, base+"/acme?view=repos", memberSID, nil); !strings.Contains(repos, `data-dashboard-repo="acme/org00"`) {
		t.Error("member repo table missing the private repo")
	}
	for _, gone := range []string{`id="github-import-card"`, `id="github-create-card"`, `data-org-settings-link`, `data-org-connect-github`} {
		if strings.Contains(member, gone) {
			t.Errorf("member view renders %q", gone)
		}
	}

	_, outsider := dashboardGet(t, base+"/acme", outsiderSID, nil)
	anon := orgHomeGetAnon(t, base+"/acme")
	for name, html := range map[string]string{"outsider": outsider, "anonymous": anon} {
		if !strings.Contains(html, `data-dashboard-repo="acme/org01"`) || !strings.Contains(html, `aria-label="Stack legend"`) {
			t.Errorf("%s view missing the public repo or the new layout", name)
		}
		// A logged-out visitor's chip opens the first unapproved review.
		if !strings.Contains(html, `data-dashboard-stack="review"`) || !strings.Contains(html, `href="/acme/org01/reviews/R1"`) {
			t.Errorf("%s view missing the public repo's stack chip", name)
		}
		for _, gone := range []string{`data-dashboard-repo="acme/org00"`, `data-org-role`, `data-org-members-stat`, `data-dashboard-switch`, `id="dashboard-reviews"`, `id="github-import-card"`, `data-org-settings-link`, `data-dashboard-stack="you"`} {
			if strings.Contains(html, gone) {
				t.Errorf("%s view renders %q", name, gone)
			}
		}
	}
	if !strings.Contains(outsider, "/github/app/user/start?next=") {
		t.Error("signed-in outsider lost the Connect GitHub link")
	}
	if !strings.Contains(outsider, ">Connect GitHub<") {
		t.Error("signed-in outsider's link does not read plain Connect GitHub")
	}
	if strings.Contains(outsider, "see this org's private repos") {
		t.Error("Connect GitHub link still promises the org's private repos")
	}
	assertOffsiteLinksSkipBoost(t, outsider, 1)
	if strings.Contains(anon, "/github/app/user/start?next=") {
		t.Error("logged-out visitor got the Connect GitHub link")
	}

	// Once connected, the link has nothing left to offer.
	otto, _ := opts.Users.ByHandle(context.Background(), "otto")
	if err := opts.Users.SetGitHubAppTokens(context.Background(), otto.ULID, users.GitHubAppTokens{AccessToken: "ghu_test"}); err != nil {
		t.Fatalf("Users.SetGitHubAppTokens(otto): %v", err)
	}
	if _, connected := dashboardGet(t, base+"/acme", outsiderSID, nil); strings.Contains(connected, "data-org-connect-github") {
		t.Error("viewer with GitHub connected still gets the Connect GitHub link")
	}
}

// TestOrgHome_AskOwnerToAdd tells a signed-in non-member whose GitHub
// account sees the org's App installation (a member of the GitHub org who
// connected GitHub and was not joined, since only GitHub org admins join on
// their own) that an org owner must add them. Nobody else gets the line.
func TestOrgHome_AskOwnerToAdd(t *testing.T) {
	t.Parallel()
	base, _, opts := dashboardFixture(t, 0, 0)
	ctx := context.Background()
	if err := opts.OrgNamespaces.Add(ctx, registry.OrgNamespace{Handle: "beta", GitHubOwner: "beta", InstallationID: 77, CreatedAt: "2026-06-17T00:00:00Z"}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	connect := func(handle string, installs []int64) string {
		t.Helper()
		uid, sid := orgHomeUser(t, opts, handle, "")
		if err := opts.Users.SetGitHubAppTokens(ctx, uid, users.GitHubAppTokens{AccessToken: "ghu_test"}); err != nil {
			t.Fatalf("SetGitHubAppTokens(%s): %v", handle, err)
		}
		if err := opts.Users.SetGitHubInstallations(ctx, uid, installs); err != nil {
			t.Fatalf("SetGitHubInstallations(%s): %v", handle, err)
		}
		return sid
	}
	const line = "An org owner must add you to see private repos."

	_, ghMember := dashboardGet(t, base+"/beta", connect("gina", []int64{77}), nil)
	if !strings.Contains(ghMember, "data-org-ask-owner") || !strings.Contains(ghMember, line) {
		t.Error("GitHub org member who is not a GitStack member lost the ask-an-owner line")
	}

	_, stranger := dashboardGet(t, base+"/beta", connect("sam", []int64{5}), nil)
	memberUID, memberSID := orgHomeUser(t, opts, "mo", "")
	if err := opts.OrgMembers.Upsert(ctx, registry.OrgMember{OrgHandle: "beta", UserULID: memberUID, Role: registry.OrgRoleMember, CreatedAt: "2026-06-17T00:00:00Z"}); err != nil {
		t.Fatalf("OrgMembers.Upsert: %v", err)
	}
	if err := opts.Users.SetGitHubInstallations(ctx, memberUID, []int64{77}); err != nil {
		t.Fatalf("SetGitHubInstallations(mo): %v", err)
	}
	_, member := dashboardGet(t, base+"/beta", memberSID, nil)
	for name, html := range map[string]string{"stranger": stranger, "member": member, "anonymous": orgHomeGetAnon(t, base+"/beta")} {
		if strings.Contains(html, "data-org-ask-owner") {
			t.Errorf("%s view renders the ask-an-owner line", name)
		}
	}
}

// TestOrgHome_MembersPanel lists the org's first members, owners first,
// linking to their pages and to the members page, for members and site
// admins only.
func TestOrgHome_MembersPanel(t *testing.T) {
	t.Parallel()
	base, ownerSID, opts := dashboardFixture(t, 0, 1)
	_, memberSID := orgHomeUser(t, opts, "mia", registry.OrgRoleMember)
	orgHomeUser(t, opts, "ada", registry.OrgRoleAdmin)
	_, outsiderSID := orgHomeUser(t, opts, "otto", "")
	adminID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: adminID, Handle: "root", IsAdmin: true, CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add(root): %v", err)
	}
	adminSID := randID(t)
	opts.Sessions.Put(context.Background(), adminSID, sessions.Session{UserULID: adminID, CSRFToken: "csrf-root", ExpiresAt: time.Now().Add(time.Hour)})

	for name, sid := range map[string]string{"owner": ownerSID, "member": memberSID, "site admin": adminSID} {
		_, html := dashboardGet(t, base+"/acme", sid, nil)
		for _, want := range []string{
			`aria-label="Members"`,
			`data-org-member-count>3</span>`,
			`href="/alice"`,
			`href="/ada"`,
			`href="/mia"`,
			`href="/acme/-/members" data-org-members-all>See all 3 members`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("%s view missing %q", name, want)
			}
		}
		// Owners, then admins, then members.
		if a, b, c := strings.Index(html, `data-org-member="alice"`), strings.Index(html, `data-org-member="ada"`), strings.Index(html, `data-org-member="mia"`); !(a < b && b < c) {
			t.Errorf("%s view member order alice=%d ada=%d mia=%d, want owner, admin, member", name, a, b, c)
		}
		if strings.Contains(html, `data-org-member="otto"`) || strings.Contains(html, `data-org-member="root"`) {
			t.Errorf("%s view lists a non-member", name)
		}
	}
	_, member := dashboardGet(t, base+"/acme?view=reviews", memberSID, nil)
	if got := htmltest.Parse(t, member).One(`[data-org-member="mia"]`).Text(); !strings.Contains(got, "@mia (you)") {
		t.Errorf("member view does not mark the viewer's own row: %q", got)
	}

	// A big org shows only the first ten; the members page has the rest.
	for i := range 12 {
		orgHomeUser(t, opts, fmt.Sprintf("m%02d", i), registry.OrgRoleMember)
	}
	_, big := dashboardGet(t, base+"/acme", memberSID, nil)
	if n := strings.Count(big, `data-org-member="`); n != 10 {
		t.Errorf("big org panel lists %d members, want 10", n)
	}
	if !strings.Contains(big, `data-org-member-count>15</span>`) || !strings.Contains(big, `See all 15 members`) {
		t.Error("big org panel lost the full count")
	}

	_, outsider := dashboardGet(t, base+"/acme", outsiderSID, nil)
	anon := orgHomeGetAnon(t, base+"/acme")
	for name, html := range map[string]string{"outsider": outsider, "anonymous": anon} {
		if strings.Contains(html, `aria-label="Members"`) || strings.Contains(html, `data-org-member=`) {
			t.Errorf("%s view renders the members panel", name)
		}
	}
}

// TestOrgHome_ImportRefreshesTheOrgTable imports a GitHub repo from an org
// home's header popover: the response keeps the popover variant posting to
// the org and swaps the org's own table (no scope tabs) out-of-band.
func TestOrgHome_ImportRefreshesTheOrgTable(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	upstream := filepath.Join(upstreamRoot, "acme", "widget.git")
	if err := os.MkdirAll(filepath.Dir(upstream), 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "git", "init", "--bare", "--initial-branch=trunk", upstream)
	seedBareGitRepo(t, upstream)
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: upstreamRoot})
	if err != nil {
		t.Fatal(err)
	}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppProvider = provider
	})
	uid, _ := ulid.New()
	// GitHub-connected: the import checks her admin access with her token.
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", CreatedAt: "2026-05-22T00:00:00Z", GitHubInstallations: []int64{1}, GitHubID: 1, GitHubLogin: "alice"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{Handle: "acme", GitHubOwner: "acme", InstallationID: 1, CreatedByULID: uid, CreatedAt: "2026-06-17T00:00:00Z"}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{OrgHandle: "acme", UserULID: uid, Role: registry.OrgRoleOwner, CreatedAt: "2026-06-17T00:00:00Z"}); err != nil {
		t.Fatalf("OrgMembers.Upsert: %v", err)
	}
	testutil.MustRegisterRepo(t, opts, "alice", "personal", uid)
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})

	form := url.Values{"github_repo": {"acme/widget"}}
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/acme/import/github", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /acme/import/github: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, html)
	}
	for _, want := range []string{
		`data-popover`,
		`data-imported="true"`,
		`hx-post="/acme/import/github"`,
		`id="dashboard-repos"`,
		`data-dashboard-repo="acme/widget"`,
		`id="dashboard-repo-count" hx-swap-oob="true">1 repository</span>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("response missing %q\nbody:\n%s", want, html)
		}
	}
	for _, gone := range []string{`dashboard-repo-tabs`, `data-dashboard-repo="alice/personal"`, `namespace-about-repo-count`} {
		if strings.Contains(html, gone) {
			t.Errorf("response renders %q\nbody:\n%s", gone, html)
		}
	}
}
