package server_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// dashboardFixture boots a server with alice (GitHub App enabled), a
// personal namespace holding personal repos, and an "acme" org she owns
// holding org repos. It returns the base URL and alice's session id.
func dashboardFixture(t *testing.T, personal, org int) (string, string, uiserver.Options) {
	t.Helper()
	return dashboardFixtureWith(t, personal, org, nil)
}

// dashboardFixtureWith is dashboardFixture with more options set.
func dashboardFixtureWith(t *testing.T, personal, org int, more func(*uiserver.Options)) (string, string, uiserver.Options) {
	t.Helper()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppProvider = provider
		if more != nil {
			more(opts)
		}
	})
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", DisplayName: "Alice Liddell", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{Handle: "acme", GitHubOwner: "acme", CreatedByULID: uid, CreatedAt: "2026-06-17T00:00:00Z"}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{OrgHandle: "acme", UserULID: uid, Role: registry.OrgRoleOwner, CreatedAt: "2026-06-17T00:00:00Z"}); err != nil {
		t.Fatalf("OrgMembers.Upsert: %v", err)
	}
	for i := range personal {
		testutil.MustRegisterRepo(t, opts, "alice", fmt.Sprintf("repo%02d", i), uid)
	}
	for i := range org {
		testutil.MustRegisterRepo(t, opts, "acme", fmt.Sprintf("org%02d", i), uid)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	return hs.URL, sid, opts
}

func dashboardGet(t *testing.T, url, sid string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d\n%s", url, resp.StatusCode, body)
	}
	return resp, string(body)
}

func TestDashboard_FullPageRendersTableTabsAndOrgs(t *testing.T) {
	t.Parallel()
	base, sid, _ := dashboardFixture(t, 12, 3)
	_, html := dashboardGet(t, base+"/alice?view=repos", sid, nil)
	for _, want := range []string{
		`Alice Liddell`,
		`@alice`,
		`15 repositories`,
		`1 organization`,
		// Import from GitHub links to the import page; New repository
		// opens its flow in a popover.
		`id="github-import-link"`,
		`href="/-/import/github"`,
		`id="github-create-card"`,
		`data-popover`,
		`Import from GitHub`,
		`New repository`,
		// Scope tabs are real links that swap only the table.
		`data-dashboard-scope="all"`,
		`data-dashboard-scope="mine"`,
		`data-dashboard-scope="acme"`,
		`href="/alice?scope=acme&amp;view=repos"`,
		`hx-target="#dashboard-repos"`,
		`hx-push-url="true"`,
		// Filter and sort ride a GET form that replaces the URL, so typing
		// adds no Back entries.
		`hx-replace-url="true"`,
		`id="dashboard-repo-filter"`,
		`id="dashboard-repo-sort"`,
		// Pager: 15 repos, 10 per page.
		`data-dashboard-range>1-10 of 15</span>`,
		`href="/alice?page=2&amp;view=repos"`,
		// The heading is the view switch, Repositories selected.
		`data-dashboard-view="repos"`,
		`role="tablist" aria-label="Dashboard view"`,
		`role="tab" aria-selected="true"`,
		`name="view" value="repos"`,
		// Organizations card.
		`id="organizations-card"`,
		`data-org-membership="acme"`,
		`data-org-membership-role>owner</span>`,
		`3 repos`,
		`data-org-create-open`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
	if strings.Count(html, `data-dashboard-repo=`) != 10 {
		t.Errorf("first page rows = %d; want 10", strings.Count(html, `data-dashboard-repo=`))
	}
	if strings.Contains(html, `>About<`) {
		t.Error("dashboard renders the removed About section")
	}
	if strings.Contains(html, "—") {
		t.Error("dashboard renders an em-dash")
	}
}

// TestDashboard_PrivateReposShowALock pins the visibility marker: a private
// repo gets a muted lock after its name, a public one nothing, and neither a
// PRIVATE/PUBLIC text tag.
func TestDashboard_PrivateReposShowALock(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 2, 0)
	if err := opts.Repos.SetVisibility(context.Background(), "alice", "repo01", registry.VisibilityPublic); err != nil {
		t.Fatalf("SetVisibility: %v", err)
	}
	_, html := dashboardGet(t, base+"/alice?view=repos", sid, nil)
	row := func(repo string) string {
		start := strings.Index(html, `data-dashboard-repo="`+repo+`"`)
		if start < 0 {
			t.Fatalf("no row for %s", repo)
		}
		end := strings.Index(html[start:], `data-dashboard-stacks`)
		return html[start : start+end]
	}
	if priv := row("alice/repo00"); !strings.Contains(priv, `role="img" data-tip="Private" aria-label="Private" data-dashboard-private>`) {
		t.Errorf("private row has no lock:\n%s", priv)
	}
	if pub := row("alice/repo01"); strings.Contains(pub, `data-dashboard-private`) {
		t.Errorf("public row has a lock:\n%s", pub)
	}
	for _, tag := range []string{`>private</span>`, `>public</span>`} {
		if strings.Contains(html, tag) {
			t.Errorf("dashboard still renders the %s visibility tag", tag)
		}
	}
}

func TestDashboard_TableFragmentForHtmxNavigation(t *testing.T) {
	t.Parallel()
	base, sid, _ := dashboardFixture(t, 12, 3)
	resp, frag := dashboardGet(t, base+"/alice?scope=mine&page=2&view=repos", sid, map[string]string{
		"HX-Request": "true",
		"HX-Target":  "dashboard-repos",
	})
	if !strings.Contains(resp.Header.Get("Vary"), "HX-Target") {
		t.Errorf("Vary = %q; want HX-Target so caches never mix page and fragment", resp.Header.Get("Vary"))
	}
	if strings.Contains(frag, "<html") || strings.Contains(frag, "<script") {
		t.Fatalf("fragment carries page chrome or a script:\n%s", frag)
	}
	for _, want := range []string{
		`id="dashboard-repos"`,
		`data-page="2"`,
		`data-dashboard-range>11-12 of 12</span>`,
		`data-dashboard-repo="alice/repo10"`,
		// Tabs follow out-of-band, with Yours active and the hidden scope set.
		`id="dashboard-repo-tabs"`,
		`hx-swap-oob="true"`,
		`name="scope" value="mine"`,
		`aria-current="page" data-dashboard-scope="mine"`,
	} {
		if !strings.Contains(frag, want) {
			t.Errorf("fragment missing %q\n%s", want, frag)
		}
	}
	if strings.Contains(frag, `acme/org`) {
		t.Error("mine scope leaked org repos")
	}

	// The same URL without the htmx target is the full page at that state, so
	// a reload or a Back navigation lands where the viewer was. shell.js keeps
	// no htmx history snapshots, so Back is always this restore request (htmx
	// sends HX-Request on it, but no HX-Target).
	_, full := dashboardGet(t, base+"/alice?scope=mine&page=2&view=repos", sid, map[string]string{
		"HX-Request":                 "true",
		"HX-History-Restore-Request": "true",
	})
	if !strings.Contains(full, "<html") || !strings.Contains(full, `data-dashboard-range>11-12 of 12</span>`) {
		t.Errorf("full page at ?scope=mine&page=2&view=repos did not render page 2")
	}

	// Out-of-range pages clamp to the last page.
	_, clamped := dashboardGet(t, base+"/alice?page=40", sid, map[string]string{"HX-Request": "true", "HX-Target": "dashboard-repos"})
	if !strings.Contains(clamped, `data-page="2"`) {
		t.Errorf("page 40 did not clamp to page 2:\n%s", clamped)
	}
}

func TestDashboard_FilterAndSort(t *testing.T) {
	t.Parallel()
	base, sid, _ := dashboardFixture(t, 3, 2)
	_, frag := dashboardGet(t, base+"/alice?q=ORG0&sort=name", sid, map[string]string{"HX-Request": "true", "HX-Target": "dashboard-repos"})
	if n := strings.Count(frag, `data-dashboard-repo=`); n != 2 {
		t.Errorf("filter ORG0 rows = %d; want 2\n%s", n, frag)
	}
	if strings.Index(frag, `acme/org00`) > strings.Index(frag, `acme/org01`) {
		t.Error("sort=name did not order rows by name")
	}
	if !strings.Contains(frag, `href="/alice?q=ORG0&amp;scope=acme&amp;sort=name&amp;view=repos"`) {
		t.Errorf("tab links drop the filter or sort:\n%s", frag)
	}
	_, none := dashboardGet(t, base+"/alice?q=nothing-matches", sid, map[string]string{"HX-Request": "true", "HX-Target": "dashboard-repos"})
	if !strings.Contains(none, `No repositories match &#34;nothing-matches&#34;.`) {
		t.Errorf("empty filter message missing:\n%s", none)
	}
}

// TestDashboard_StackChipsInTable seeds a two-review stack authored by
// someone else into one of alice's repos. It has waited days without an LGTM
// in a repo she owns, so its chip needs her; the other repos show "none".
func TestDashboard_StackChipsInTable(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 2, 0)
	bare := testutil.RepoPath(t, opts, "alice", "repo00")
	fixtures.SeedBranchStackWithUncoveredTip(t, bare)
	storetest.MarkReady(t, bare, "stack", "R2") // out for review

	_, html := dashboardGet(t, base+"/alice?view=repos", sid, nil)
	for _, want := range []string{
		`>Open stacks</span>`,
		`href="/alice/repo00/reviews/R1"`, // the chip opens the first review needing her
		// R2 meets the default policy but nobody approved it, so it is not
		// counted; R1 records no base on an unborn main, so it reads as
		// touching a policy file (needs an owner).
		`title="wire greeting package · needs your review · 0 of 2 approved · stack"`,
		`data-dashboard-stack="you"`,
		`whitespace-nowrap">stack</span></a>`, // the chip names the branch, the title stays in the tooltip
		`>none</span>`,
		`aria-label="Stack legend"`,
		`needs your review`,
		`</span> approved</span>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
	if strings.Contains(html, `>Needs you</span>`) {
		t.Error("the repo table still has a Needs you column")
	}
	if strings.Contains(html, `whitespace-nowrap">wire greeting package</span>`) {
		t.Error("stack chip shows the stack title instead of the branch")
	}
	if strings.Contains(html, `/branches/stack"`) {
		t.Error("a stack link opens the branch page instead of a review")
	}
}

// TestDashboard_ViewSwitch pins how the page picks its view: a bare URL
// opens Repositories, even for a viewer still carrying the old
// remembered-view cookie, which is never set; a named view wins; a tour
// link with no view opens Reviews. The switch's links swap only the table
// section.
func TestDashboard_ViewSwitch(t *testing.T) {
	t.Parallel()
	base, sid, _ := dashboardFixture(t, 2, 1)
	get := func(url string, headers map[string]string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		// The cookie an earlier build set to remember Reviews: ignored.
		req.AddCookie(&http.Cookie{Name: "gs_dashboard_view", Value: "reviews"})
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}

	resp, html := get(base+"/alice", nil)
	if !strings.Contains(html, `data-dashboard-view="repos"`) || !strings.Contains(html, `id="dashboard-repos"`) || strings.Contains(html, `id="dashboard-reviews"`) {
		t.Errorf("a bare URL should open Repositories whatever the old cookie says")
	}
	if strings.Contains(resp.Header.Get("Vary"), "Cookie") || !strings.Contains(resp.Header.Get("Vary"), "HX-Target") {
		t.Errorf("Vary = %q; want HX-Target and no Cookie, which no longer picks the view", resp.Header.Get("Vary"))
	}

	for _, u := range []string{base + "/alice", base + "/alice?view=repos", base + "/alice?view=reviews"} {
		if resp, _ := get(u, nil); len(resp.Cookies()) != 0 {
			t.Errorf("GET %s set cookies %v", u, resp.Cookies())
		}
	}

	_, html = get(base+"/alice?view=reviews", nil)
	for _, want := range []string{
		`data-dashboard-view="reviews"`,
		`role="tablist" aria-label="Dashboard view"`,
		`href="/alice?view=repos" hx-get="/alice?view=repos" hx-target="#dashboard-table" hx-swap="outerHTML" hx-push-url="true"`,
		`role="tab" aria-selected="true"`,
		`href="/alice?view=reviews" hx-get="/alice?view=reviews" hx-target="#dashboard-table"`,
		`name="view" value="reviews"`,
		`placeholder="Title, branch, or R-id"`,
		`data-dashboard-review-filter="needs"`,
		`data-dashboard-review-filter="mine"`,
		`data-dashboard-review-filter="waiting"`,
		`data-dashboard-review-filter="open"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("reviews view missing %q", want)
		}
	}
	// The stack cards' positioning is an external script on the page, never
	// inline in the swapped region.
	if !strings.Contains(html, `src="/static/dashboard-cards.js`) {
		t.Error("the dashboard does not load dashboard-cards.js")
	}
	if !strings.Contains(html, `src="/static/dashboard-fit.js`) {
		t.Error("the dashboard does not load dashboard-fit.js")
	}
	if _, repos := get(base+"/alice?view=repos", nil); !strings.Contains(repos, `data-dashboard-view="repos"`) {
		t.Error("view=repos did not render the repo table")
	}
	if _, tour := get(base+"/alice?tour=onboarding", nil); !strings.Contains(tour, `data-dashboard-view="reviews"`) {
		t.Error("a tour link should open Reviews, where its first steps point")
	}
	if _, tour := get(base+"/alice?tour=onboarding&view=repos", nil); !strings.Contains(tour, `data-dashboard-view="repos"`) {
		t.Error("a tour link naming a view should open that view")
	}
	_, frag := get(base+"/alice?view=reviews", map[string]string{"HX-Request": "true", "HX-Target": "dashboard-table"})
	if strings.Contains(frag, "<html") || !strings.HasPrefix(strings.TrimSpace(frag), `<section id="dashboard-table"`) || !strings.Contains(frag, `id="dashboard-reviews"`) {
		t.Errorf("switch fragment is not just the table section:\n%s", frag)
	}
}

func TestDashboard_EmptyReviews(t *testing.T) {
	t.Parallel()
	base, sid, _ := dashboardFixture(t, 2, 1)
	_, html := dashboardGet(t, base+"/alice?view=reviews", sid, nil)
	for _, want := range []string{
		`data-dashboard-reviews-empty>Nothing needs you right now.</p>`,
		`id="dashboard-side-view"`,
		`<span>Reviews</span> <span class="inline-flex items-center justify-center min-w-5 h-5 px-[5px] rounded-[3px] font-console-mono text-[11px] font-semibold bg-console-bg-3 text-console-ink-80">0</span>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
	for _, gone := range []string{`id="dashboard-queue"`, `data-queue-reason=`, `data-dashboard-review=`, `bg-console-blue text-console-bg-0">0<`} {
		if strings.Contains(html, gone) {
			t.Errorf("empty reviews render %q", gone)
		}
	}
	// Repositories leaves the side view's slot hidden and empty.
	if _, repos := dashboardGet(t, base+"/alice", sid, nil); !strings.Contains(repos, `id="dashboard-side-view" class="flex flex-col gap-[18px] min-w-0 max-console:hidden" hidden></div>`) {
		t.Error("Repositories should leave the side view hidden and empty")
	}
}

// TestDashboard_ReviewRequested is a review in someone else's repo that
// names the viewer as reviewer, reachable through a read grant: one row in
// Needs you, with the header and the switch counting it.
func TestDashboard_ReviewRequested(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 1, 0)
	alice, _ := opts.Users.ByHandle(context.Background(), "alice")
	charlieID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: charlieID, Handle: "charlie", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "charlie", "queue", charlieID)
	seedMain(t, bare, nil)
	if err := opts.Repos.SetGrant(context.Background(), "charlie", "queue", alice.ULID, registry.RoleRead, charlieID); err != nil {
		t.Fatalf("SetGrant: %v", err)
	}
	pushed := time.Now().Add(-3 * time.Hour).UTC().Format(time.RFC3339)
	for i, id := range []string{"R9", "R10"} {
		rv := &store.Review{
			ReviewID: id, Repo: "charlie/queue", BranchName: "feature-login", BaseBranch: "main",
			PositionInStack: i + 1, AuthorULID: charlieID, Title: "login edge case " + id,
			Status: store.StatusOpen, CreatedAt: pushed,
			Patchsets: []store.Patchset{{
				Num: 2, Kind: store.PatchsetKindFastForward,
				TipSHA: strings.Repeat(fmt.Sprint(i+2), 40), TipTreeSHA: strings.Repeat("3", 40),
				BaseSHA: strings.Repeat("4", 40), BaseTreeSHA: strings.Repeat("5", 40),
				CommitSHAs: []string{strings.Repeat(fmt.Sprint(i+2), 40)}, BranchPushID: "p2",
				CreatedAt: pushed, PushedByULID: charlieID,
			}},
		}
		if id == "R9" {
			rv.ReviewerULIDs = []string{alice.ULID}
		}
		if _, err := storetest.SaveReview(context.Background(), bare, rv, ""); err != nil {
			t.Fatalf("SaveReview %s: %v", id, err)
		}
	}
	storetest.MarkReady(t, bare, "feature-login", "R10") // out for review

	// The bare URL opens Repositories; the request shows in the Reviews
	// tab's count (the queue itself lives in the top bar), and the side
	// view stays hidden.
	_, home := dashboardGet(t, base+"/alice", sid, nil)
	for _, want := range []string{
		`data-dashboard-view="repos"`,
		`<span>Reviews</span> <span class="inline-flex items-center justify-center min-w-5 h-5 px-[5px] rounded-[3px] font-console-mono text-[11px] font-semibold bg-console-blue text-console-bg-0">1</span>`,
		`id="dashboard-side-view" class="flex flex-col gap-[18px] min-w-0 max-console:hidden" hidden></div>`,
	} {
		if !strings.Contains(home, want) {
			t.Errorf("repositories view missing %q", want)
		}
	}
	// Switching to Reviews swaps the side column too: the chip legend.
	_, sw := dashboardGet(t, base+"/alice?view=reviews", sid, map[string]string{"HX-Request": "true", "HX-Target": "dashboard-table"})
	if !strings.Contains(sw, `id="dashboard-side-view" class="flex flex-col gap-[18px] min-w-0 max-console:hidden" hx-swap-oob="true"`) || !strings.Contains(sw, `data-dashboard-chip-legend`) {
		t.Errorf("view switch fragment should refresh the side column out of band:\n%s", sw)
	}
	_, html := dashboardGet(t, base+"/alice?view=reviews", sid, nil)
	for _, want := range []string{
		`data-dashboard-review="charlie/queue:feature-login"`,
		// The chip is the stack's top review; the title opens the review
		// waiting on her.
		`data-testid="dashboard-stack-status" data-ci="none" data-lgtm="needed"`,
		`href="/charlie/queue/reviews/R9" data-dashboard-review-title`,
		`>login edge case R10</span>`,
		`feature-login</span>`,
		`from charlie · 0 of 2 approved`,
		`href="/charlie/queue" title="charlie/queue" data-dashboard-review-repo`,
		`data-dashboard-review-age>3h</span>`,
		`href="/charlie/queue/reviews/R9" data-dashboard-review-action="primary">Review R9</a>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("reviews missing %q", want)
		}
	}
	// charlie's repo is in no namespace of alice's, but her grant puts it
	// on her repo table too.
	if _, repos := dashboardGet(t, base+"/alice?view=repos", sid, nil); !strings.Contains(repos, `data-dashboard-repo="charlie/queue"`) {
		t.Error("the granted repo is missing from the repo table")
	}
}

// TestDashboard_ReviewsFragment filters the Reviews view through its own
// fragment: four stale stacks by someone else, one per acme repo, two
// reviews each. They need alice as the owner, one row per stack.
func TestDashboard_ReviewsFragment(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 0, 4)
	for i := range 4 {
		bare := repotest.Path(opts.RepoRoot, "acme", fmt.Sprintf("org%02d", i))
		fixtures.SeedBranchStackWithUncoveredTip(t, bare)
		storetest.MarkReady(t, bare, "stack", "R2") // out for review
		commitOnMain(t, bare, map[string]string{".gitstack/policy.star": "def review(r):\n    return [lgtms(1)]\n"})
	}
	_, html := dashboardGet(t, base+"/alice?view=reviews", sid, nil)
	for _, want := range []string{`data-org-membership-role>owner</span> · 4 repos</span>`, `data-dashboard-reviews-range>1-4 of 4</span>`, `bg-console-blue text-console-bg-0">4</span>`} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
	if n := strings.Count(html, `data-dashboard-review="acme/`); n != 4 {
		t.Errorf("unreviewed rows = %d; want 4 (one per stack)", n)
	}
	if strings.Contains(html, `data-why`) || strings.Contains(html, `data-dashboard-why`) {
		t.Error("reviews rows still carry a why chip")
	}

	frag := map[string]string{"HX-Request": "true", "HX-Target": "dashboard-reviews"}
	resp, mine := dashboardGet(t, base+"/alice?view=reviews&filter=mine", sid, frag)
	if !strings.Contains(resp.Header.Get("Vary"), "HX-Target") || resp.Header.Get("HX-Replace-Url") != "" {
		t.Errorf("Vary = %q, HX-Replace-Url = %q", resp.Header.Get("Vary"), resp.Header.Get("HX-Replace-Url"))
	}
	if strings.Contains(mine, "<html") || strings.Contains(mine, "<script") || strings.Contains(mine, `id="dashboard-repos"`) {
		t.Fatalf("reviews fragment carries more than the region:\n%s", mine)
	}
	for _, want := range []string{
		`data-dashboard-filter="mine"`,
		`data-dashboard-reviews-empty>You have no open stacks.</p>`,
		// The chips follow out of band, Mine active, the hidden filter set.
		`id="dashboard-review-filters" class="inline-flex gap-0.5 p-0.5 min-w-0 border border-console-line-strong rounded-[4px] bg-console-bg-0 max-console:order-last max-console:w-full max-console:overflow-x-auto" role="group" aria-label="Show" hx-swap-oob="true"`,
		`name="filter" value="mine"`,
		`aria-current="page" data-dashboard-review-filter="mine"`,
	} {
		if !strings.Contains(mine, want) {
			t.Errorf("mine fragment missing %q", want)
		}
	}

	// The toolbar form submits every field; the address bar gets the short
	// URL back.
	resp, open := dashboardGet(t, base+"/alice?view=reviews&q=org02&sort=priority&filter=open", sid, frag)
	if got := resp.Header.Get("HX-Replace-Url"); got != "/alice?filter=open&q=org02&view=reviews" {
		t.Errorf("HX-Replace-Url = %q", got)
	}
	if n := strings.Count(open, `data-dashboard-review="`); n != 1 || !strings.Contains(open, `data-dashboard-review="acme/org02:stack"`) {
		t.Errorf("q=org02 rows = %d\n%s", n, open)
	}

	// A full page at a Reviews URL renders that state, so reload and Back
	// land where the viewer was.
	_, full := dashboardGet(t, base+"/alice?view=reviews&filter=open", sid, map[string]string{"HX-Request": "true", "HX-History-Restore-Request": "true"})
	if !strings.Contains(full, "<html") || !strings.Contains(full, `data-dashboard-filter="open"`) {
		t.Error("full page at ?view=reviews&filter=open did not render that filter")
	}
}

// TestDashboard_StackCardsAcrossRepos loads the Reviews view's cards in one
// request for stacks in two repos that share a branch name: each card
// fills its own repo's slot, and a repo the viewer can't read gets none.
func TestDashboard_StackCardsAcrossRepos(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 1, 1)
	for _, repo := range [][2]string{{"alice", "repo00"}, {"acme", "org00"}} {
		bare := testutil.RepoPath(t, opts, repo[0], repo[1])
		fixtures.SeedBranchStackWithUncoveredTip(t, bare)
		storetest.MarkReady(t, bare, "stack", "R2") // out for review
		commitOnMain(t, bare, map[string]string{".gitstack/policy.star": "def review(r):\n    return [lgtms(1)]\n"})
	}
	charlieID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: charlieID, Handle: "charlie", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	secret := testutil.MustRegisterRepo(t, opts, "charlie", "secret", charlieID)
	fixtures.SeedBranchStackWithUncoveredTip(t, secret)
	storetest.MarkReady(t, secret, "stack", "R2") // out for review

	_, html := dashboardGet(t, base+"/alice?view=reviews&filter=open", sid, nil)
	for _, want := range []string{
		`hx-get="/-/dashboard/stack-cards?s=`,
		`id="stack-card-616c6963652f7265706f30303a737461636b"`, // hex("alice/repo00:stack")
		`id="stack-card-61636d652f6f726730303a737461636b"`,     // hex("acme/org00:stack")
	} {
		if !strings.Contains(html, want) {
			t.Errorf("reviews view missing %q", want)
		}
	}

	resp, cards := dashboardGet(t, base+"/-/dashboard/stack-cards?s=alice/repo00:stack&s=acme/org00:stack&s=charlie/secret:stack&s=bogus&s=alice/repo00:", sid, nil)
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", resp.Header.Get("Cache-Control"))
	}
	for _, want := range []string{
		`<div id="stack-card-616c6963652f7265706f30303a737461636b" hx-swap-oob="innerHTML">`,
		`<div id="stack-card-61636d652f6f726730303a737461636b" hx-swap-oob="innerHTML">`,
		`data-stack-card="stack"`,
		`>wire greeting package</span>`,
	} {
		if !strings.Contains(cards, want) {
			t.Errorf("cards missing %q\n%s", want, cards)
		}
	}
	if n := strings.Count(cards, `hx-swap-oob=`); n != 2 {
		t.Errorf("cards = %d; want 2 (the unreadable repo and malformed keys get none)\n%s", n, cards)
	}
	if strings.Contains(cards, charlieSecretCardID) {
		t.Error("a card leaked from a repo alice can't read")
	}
}

// charlieSecretCardID is hex("charlie/secret:stack").
const charlieSecretCardID = "stack-card-636861726c69652f7365637265743a737461636b"

// TestDashboard_LandedFilter lists stacks that landed in the last two
// weeks, from the repos' review index: a recent landing shows, an old one
// does not.
func TestDashboard_LandedFilter(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 1, 0)
	alice, _ := opts.Users.ByHandle(context.Background(), "alice")
	bare := testutil.RepoPath(t, opts, "alice", "repo00")
	seedMain(t, bare, nil)
	for i, l := range []struct {
		id, branch string
		ago        time.Duration
	}{{"R1", "done", 50 * time.Hour}, {"R2", "done", 49 * time.Hour}, {"R3", "ancient", 20 * 24 * time.Hour}} {
		at := time.Now().Add(-l.ago).UTC().Format(time.RFC3339)
		rv := &store.Review{
			ReviewID: l.id, Repo: "alice/repo00", BranchName: l.branch, BaseBranch: "main",
			PositionInStack: i + 1, AuthorULID: alice.ULID, Title: "landed " + l.id,
			Status: store.StatusLanded, CreatedAt: at, LandedAt: at, LandedByULID: alice.ULID,
			Patchsets: []store.Patchset{{
				Num: 1, Kind: store.PatchsetKindInitial,
				TipSHA: strings.Repeat(fmt.Sprint(i+2), 40), TipTreeSHA: strings.Repeat("3", 40),
				BaseSHA: strings.Repeat("4", 40), BaseTreeSHA: strings.Repeat("5", 40),
				CommitSHAs: []string{strings.Repeat(fmt.Sprint(i+2), 40)}, BranchPushID: "p1",
				CreatedAt: at, PushedByULID: alice.ULID,
			}},
		}
		if _, err := storetest.SaveReview(context.Background(), bare, rv, ""); err != nil {
			t.Fatalf("SaveReview %s: %v", l.id, err)
		}
	}
	_, html := dashboardGet(t, base+"/alice?view=reviews&filter=landed", sid, nil)
	for _, want := range []string{
		`data-dashboard-filter="landed"`,
		`aria-current="page" data-dashboard-review-filter="landed"><span>Landed</span> <span class="text-console-blue">1</span>`,
		`data-dashboard-review="alice/repo00:done"`,
		`data-testid="dashboard-stack-status" data-landed`,
		`href="/alice/repo00/reviews/R2" data-dashboard-review-title`,
		`>landed R2</span>`,
		`yours · 2 reviews landed`,
		`data-dashboard-review-age>2d</span>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("landed view missing %q", want)
		}
	}
	if strings.Contains(html, `alice/repo00:ancient`) {
		t.Error("a landing older than two weeks is listed")
	}
	if !strings.Contains(html, `hx-get="/-/dashboard/stack-cards?s=alice%2Frepo00%3Adone"`) {
		t.Error("landed rows load no stack cards")
	}

	// The landed card: outcome, when, branch, both reviews top-down marked
	// landed, and where the stack landed.
	_, cards := dashboardGet(t, base+"/-/dashboard/stack-cards?s=alice/repo00:done", sid, nil)
	card := htmltest.Parse(t, cards).One(`#stack-card-616c6963652f7265706f30303a646f6e65 [data-stack-card="done"][data-stack-card-closed="landed"]`) // hex("alice/repo00:done")
	card.AssertText(`[data-stack-card-status]`, "Landed")
	card.AssertText(`[data-stack-card-closed-at]`, "landed 2d ago")
	card.AssertText(`[data-stack-card-branch]`, "done")
	card.AssertText(`[data-stack-card-review="R2"] .sr-only`, "landed")
	card.AssertText(`[data-stack-card-review="R1"] .sr-only`, "landed")
	card.AssertText(`[data-stack-card-outcome]`, "Landed into main.")
}

// A contributor finds the public repos they contribute to through a lane
// (the review data's ContributedRepos) among their repositories, marked
// Contributor; repos they have no lane review on stay out (a lane with
// refs and no review included), and so does a listed repo that is
// private.
func TestDashboard_ContributedReposAreListed(t *testing.T) {
	t.Parallel()
	var contributed []string
	base, sid, opts := dashboardFixtureWith(t, 1, 0, func(o *uiserver.Options) {
		o.ContributedRepos = func(context.Context, string) ([]string, error) { return contributed, nil }
	})
	alice, _ := opts.Users.ByHandle(t.Context(), "alice")
	bobID, _ := ulid.New()
	if err := opts.Users.Add(t.Context(), users.User{ULID: bobID, Handle: "bob", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"oss", "other"} {
		testutil.MustRegisterRepo(t, opts, "bob", name, bobID)
		if err := opts.Repos.SetVisibility(t.Context(), "bob", name, registry.VisibilityPublic); err != nil {
			t.Fatal(err)
		}
	}
	testutil.MustRegisterRepo(t, opts, "bob", "secret", bobID)
	for _, name := range []string{"oss", "secret"} {
		rec, _ := opts.Repos.Get(t.Context(), "bob", name)
		contributed = append(contributed, rec.ID)
	}
	bare := testutil.RepoPath(t, opts, "bob", "oss")
	fixtures.SeedBranchStackWithUncoveredTip(t, bare)
	tip := gitCap(t, "", "--git-dir", bare, "rev-parse", "refs/heads/stack")
	gitRunBare(t, bare, "update-ref", "refs/lanes/"+alice.ULID+"/fix", tip)
	// A lane with refs but no review yet is not a contribution the review
	// data knows of.
	other := testutil.RepoPath(t, opts, "bob", "other")
	fixtures.SeedBranchStackWithUncoveredTip(t, other)
	gitRunBare(t, other, "update-ref", "refs/lanes/"+alice.ULID+"/wip", gitCap(t, "", "--git-dir", other, "rev-parse", "refs/heads/stack"))

	_, html := dashboardGet(t, base+"/alice?view=repos", sid, nil)
	page := htmltest.Parse(t, html)
	row := page.One(`[data-dashboard-repo="bob/oss"]`)
	row.AssertText(`[data-dashboard-contributor]`, "Contributor")
	page.AssertNone(`[data-dashboard-repo="bob/other"]`, `[data-dashboard-repo="bob/secret"]`)
	if page.One(`[data-dashboard-repo="alice/repo00"]`).Count(`[data-dashboard-contributor]`) != 0 {
		t.Error("her own repo is marked Contributor")
	}

	// Her open lane review is among her reviews (the Mine filter).
	pushed := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	rv := &store.Review{
		ReviewID: "R7", Repo: "bob/oss", BranchName: "@" + alice.ULID + "/fix", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: alice.ULID, Title: "fix the docs", Status: store.StatusOpen, CreatedAt: pushed,
		Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: tip, CommitSHAs: []string{tip},
			BranchPushID: "p1", CreatedAt: pushed, PushedByULID: alice.ULID}},
	}
	if _, err := storetest.SaveReview(context.Background(), bare, rv, ""); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}
	if _, html := dashboardGet(t, base+"/alice?view=reviews&filter=mine", sid, nil); !strings.Contains(html, `/bob/oss/reviews/R7`) {
		t.Error("her Reviews tab (Mine) lacks her lane review R7")
	}
}

// A collaborator finds the repos in other people's namespaces that grant
// them access among their repositories, marked Collaborator, with the
// header counting them; someone without the grant does not, and a private
// repo with no grant stays out.
func TestDashboard_GrantedReposAreListed(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 1, 0)
	ctx := t.Context()
	alice, _ := opts.Users.ByHandle(ctx, "alice")
	bobID, _ := ulid.New()
	daveID, _ := ulid.New()
	for _, u := range []users.User{
		{ULID: bobID, Handle: "bob", CreatedAt: "2026-05-22T00:00:00Z"},
		{ULID: daveID, Handle: "dave", CreatedAt: "2026-05-22T00:00:00Z"},
	} {
		if err := opts.Users.Add(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"shared", "secret"} {
		testutil.MustRegisterRepo(t, opts, "bob", name, bobID)
	}
	if err := opts.Repos.SetGrant(ctx, "bob", "shared", alice.ULID, registry.RoleWrite, bobID); err != nil {
		t.Fatalf("SetGrant: %v", err)
	}

	_, html := dashboardGet(t, base+"/alice?view=repos", sid, nil)
	page := htmltest.Parse(t, html)
	row := page.One(`[data-dashboard-repo="bob/shared"]`)
	row.AssertText(`[data-dashboard-collaborator]`, "Collaborator")
	if row.Count(`[data-dashboard-contributor]`) != 0 {
		t.Error("a granted repo is marked Contributor")
	}
	page.AssertNone(`[data-dashboard-repo="bob/secret"]`)
	if page.One(`[data-dashboard-repo="alice/repo00"]`).Count(`[data-dashboard-collaborator]`) != 0 {
		t.Error("her own repo is marked Collaborator")
	}
	if !strings.Contains(html, `2 repositories`) {
		t.Error("the header does not count the granted repo")
	}
	// She may pin it, and its tile names it in full.
	status, frag := postPins(t, base, "alice", sid, repoID(t, opts, "bob", "shared"))
	if status != http.StatusOK {
		t.Fatalf("POST pins = %d\n%s", status, frag)
	}
	if got := pinnedNames(frag); strings.Join(got, ",") != "bob/shared" {
		t.Errorf("pinned tiles = %v; want bob/shared", got)
	}

	daveSID := randID(t)
	opts.Sessions.Put(ctx, daveSID, sessions.Session{UserULID: daveID, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
	_, html = dashboardGet(t, base+"/dave?view=repos", daveSID, nil)
	htmltest.Parse(t, html).AssertNone(`[data-dashboard-repo="bob/shared"]`, `[data-dashboard-repo="bob/secret"]`)
}
