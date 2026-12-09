package server_test

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/views"
)

// fixtureAuthor is who the branch stack fixture's reviews are by
// (fixtures.SeedBranchStackWithUncoveredTip), so a viewer with this id
// sees them as their own stack.
const fixtureAuthor = "01HX0000000000000000000000"

// rowsFixture is alice (the stack fixture's author) with her repos
// alice/repo00 and alice/repo01, each a two-review stack on "stack",
// served with a checks store, and charlie's private charlie/secret with
// the same stack. It returns the base URL, alice's session, the options
// and the checks store.
func rowsFixture(t *testing.T) (string, string, uiserver.Options, *checks.Store) {
	t.Helper()
	var store *checks.Store
	_, hs, opts := testutil.NewTestServerWithDB(t, func(o *uiserver.Options, db *sql.DB) {
		store = checks.NewStore(db)
		o.Checks = store
	})
	ctx := context.Background()
	for _, u := range []users.User{
		{ULID: fixtureAuthor, Handle: "alice", DisplayName: "Alice", CreatedAt: "2026-05-22T00:00:00Z"},
		{ULID: "01HX0000000000000000000CHR", Handle: "charlie", CreatedAt: "2026-05-22T00:00:00Z"},
	} {
		if err := opts.Users.Add(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"repo00", "repo01"} {
		bare := testutil.MustRegisterRepo(t, opts, "alice", name, fixtureAuthor)
		fixtures.SeedBranchStackWithUncoveredTip(t, bare)
		storetest.MarkReady(t, bare, "stack", "R2")
		commitOnMain(t, bare, map[string]string{".gitstack/policy.star": "def review(r):\n    return [lgtms(1)]\n"})
	}
	secret := testutil.MustRegisterRepo(t, opts, "charlie", "secret", "01HX0000000000000000000CHR")
	fixtures.SeedBranchStackWithUncoveredTip(t, secret)
	storetest.MarkReady(t, secret, "stack", "R2")
	sid := randID(t)
	opts.Sessions.Put(ctx, sid, sessions.Session{UserULID: fixtureAuthor, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
	return hs.URL, sid, opts, store
}

// The Reviews region tells dashboard-live.js where the viewer's stream and
// the row fragment are, and each row names its stack, reviews, tips and
// filters, which the fragment's rows repeat.
func TestDashboard_ReviewRowsAreLive(t *testing.T) {
	t.Parallel()
	base, sid, _, _ := rowsFixture(t)
	_, html := dashboardGet(t, base+"/alice?view=reviews&filter=open", sid, nil)
	doc := htmltest.Parse(t, html)
	region := doc.One("#" + views.DashboardReviewsTarget)
	if got := region.Attr("data-dashboard-live"); got != views.DashboardEventsURL {
		t.Errorf("data-dashboard-live = %q; want %q", got, views.DashboardEventsURL)
	}
	if got := region.Attr("data-dashboard-rows-url"); got != views.DashboardReviewRowsPath {
		t.Errorf("data-dashboard-rows-url = %q", got)
	}
	if got, first := region.Attr("data-dashboard-lead"), region.All("[data-dashboard-review]")[0].Attr("data-dashboard-review"); got != first {
		t.Errorf("data-dashboard-lead = %q sorted by priority; want the first row, %q", got, first)
	}
	if !strings.Contains(html, `src="/static/dashboard-live.js`) {
		t.Error("the dashboard does not load dashboard-live.js")
	}
	row := doc.One(`[data-dashboard-review="alice/repo00:stack"]`)
	if got, want := row.Attr("id"), views.DashboardReviewRowID("alice", "repo00", "stack"); got != want {
		t.Errorf("row id = %q; want %q", got, want)
	}
	if got := row.Attr("data-dashboard-review-ids"); got != "R1 R2" {
		t.Errorf("row ids = %q; want R1 R2", got)
	}
	if tips := strings.Fields(row.Attr("data-dashboard-review-tips")); len(tips) != 2 || len(tips[1]) != 40 {
		t.Errorf("row tips = %v; want R1's and R2's", tips)
	}
	if got := row.Attr("data-dashboard-review-in"); !strings.Contains(" "+got+" ", " open ") || !strings.Contains(" "+got+" ", " mine ") {
		t.Errorf("row filters = %q; want mine and open among them", got)
	}
	if row.Has("[hx-swap-oob]") || row.Attr("hx-swap-oob") != "" {
		t.Error("a page's row carries hx-swap-oob")
	}
}

// The Repositories region follows the same stream: it names the stream
// and its row fragment, and each row names its repo and the commits whose
// checks it shows, its base branch's tip first, then its chips' tips.
func TestDashboard_RepoRowsAreLive(t *testing.T) {
	t.Parallel()
	base, sid, _, _ := rowsFixture(t)
	_, html := dashboardGet(t, base+"/alice?view=repos", sid, nil)
	doc := htmltest.Parse(t, html)
	region := doc.One("#dashboard-repos")
	if got := region.Attr("data-dashboard-live"); got != views.DashboardEventsURL {
		t.Errorf("data-dashboard-live = %q; want %q", got, views.DashboardEventsURL)
	}
	if got := region.Attr("data-dashboard-live-kind"); got != "repo" {
		t.Errorf("data-dashboard-live-kind = %q; want repo", got)
	}
	if got := region.Attr("data-dashboard-rows-url"); got != views.DashboardRepoRowsPath {
		t.Errorf("data-dashboard-rows-url = %q", got)
	}
	if !strings.Contains(html, `src="/static/dashboard-live.js`) {
		t.Error("the dashboard does not load dashboard-live.js")
	}
	row := doc.One(`[data-dashboard-repo="alice/repo00"]`)
	if got, want := row.Attr("id"), views.DashboardRepoRowID("alice", "repo00"); got != want {
		t.Errorf("row id = %q; want %q", got, want)
	}
	// The base tip and the stack's two review tips.
	tips := strings.Fields(row.Attr("data-dashboard-repo-tips"))
	if len(tips) != 3 {
		t.Fatalf("row tips = %v; want the base tip and R1's and R2's", tips)
	}
	for _, sha := range tips {
		if len(sha) != 40 {
			t.Errorf("row tip %q is not a commit id", sha)
		}
	}
	if row.Attr("hx-swap-oob") != "" {
		t.Error("a page's row carries hx-swap-oob")
	}
	// A table navigation's region keeps them.
	_, frag := dashboardGet(t, base+"/alice?view=repos&page=1", sid, map[string]string{"HX-Request": "true", "HX-Target": "dashboard-repos"})
	if got := htmltest.Parse(t, frag).One("#dashboard-repos").Attr("data-dashboard-live"); got != views.DashboardEventsURL {
		t.Errorf("a table page's region has data-dashboard-live = %q", got)
	}
}

// The row fragment answers each named row the viewer may read with the
// whole row as the page draws it now, swapped out of band by id, card
// filled in: a check that failed since moves the chip, line two and the
// action.
func TestDashboard_ReviewRowsFragment(t *testing.T) {
	t.Parallel()
	base, sid, opts, store := rowsFixture(t)
	rowsURL := base + views.DashboardReviewRowsPath + "?s=alice/repo00:stack&s=alice/repo01:stack&s=charlie/secret:stack&s=bogus&s=alice/repo00:&filter=open&lead=alice/repo00:stack"

	resp, frag := dashboardGet(t, rowsURL, sid, nil)
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", resp.Header.Get("Cache-Control"))
	}
	if n := strings.Count(frag, `hx-swap-oob="true"`); n != 2 {
		t.Fatalf("rows = %d; want 2 (the unreadable repo and malformed keys get none)\n%s", n, frag)
	}
	if strings.Contains(frag, "charlie") {
		t.Error("a row leaked from a repo alice can't read")
	}
	doc := htmltest.Parse(t, frag)
	id := views.DashboardReviewRowID("alice", "repo00", "stack")
	before := doc.One("#" + id)
	if before.Attr("hx-swap-oob") != "true" || before.Attr("data-dashboard-review") != "alice/repo00:stack" {
		t.Errorf("row = %s", before.HTML())
	}
	if !before.Has(`[data-testid="dashboard-stack-card"] [data-stack-card="stack"]`) {
		t.Error("the row's card slot is empty; a redrawn row carries its card")
	}
	chip := before.One(`[data-testid="dashboard-stack-status"]`)
	if chip.Attr("data-ci") == "failing" {
		t.Fatalf("chip failing before any check")
	}
	detailBefore := before.One("[data-dashboard-review-detail]").Text()
	actionBefore := before.One("[data-dashboard-review-action]")

	rec, _ := opts.Repos.Get(context.Background(), "alice", "repo00")
	tip := strings.Fields(before.Attr("data-dashboard-review-tips"))[1]
	if err := store.Upsert(context.Background(), checks.Check{RepoID: rec.ID, CommitSHA: tip, Integration: checks.KindGitHub, Kind: checks.KindGitHub,
		CheckName: "build", Outcome: checks.OutcomeFail, UpdatedAt: checks.Stamp(time.Now())}); err != nil {
		t.Fatal(err)
	}

	_, frag = dashboardGet(t, rowsURL, sid, nil)
	doc = htmltest.Parse(t, frag)
	after := doc.One("#" + id)
	if got := after.One(`[data-testid="dashboard-stack-status"]`).Attr("data-ci"); got != "failing" {
		t.Errorf("chip data-ci = %q after a failing check; want failing", got)
	}
	// Its commits not in a review needed alice already; the failing
	// checks come first now.
	if !strings.Contains(" "+after.Attr("data-dashboard-review-in")+" ", " needs ") {
		t.Errorf("row filters = %q after its checks failed; want needs among them", after.Attr("data-dashboard-review-in"))
	}
	if got := after.One("[data-dashboard-review-detail]").Text(); got == detailBefore {
		t.Errorf("line two unchanged after a failing check: %q", got)
	}
	actionAfter := after.One("[data-dashboard-review-action]")
	if actionAfter.Text() == actionBefore.Text() && actionAfter.Attr("data-dashboard-review-action") == actionBefore.Attr("data-dashboard-review-action") {
		t.Errorf("action unchanged after a failing check: %q", actionAfter.Text())
	}
	// It now needs alice and was named the lead: the page's one primary.
	if got := actionAfter.Attr("data-dashboard-review-action"); got != views.DashboardActionPrimary {
		t.Errorf("lead row's action tone = %q; want %q", got, views.DashboardActionPrimary)
	}
	// The other repo's row is untouched by repo00's check.
	other := doc.One("#" + views.DashboardReviewRowID("alice", "repo01", "stack"))
	if got := other.One(`[data-testid="dashboard-stack-status"]`).Attr("data-ci"); got == "failing" {
		t.Error("repo01's row picked up repo00's check")
	}
	if got := other.One("[data-dashboard-review-action]").Attr("data-dashboard-review-action"); got == views.DashboardActionPrimary {
		t.Error("a row not named the lead got the primary action")
	}
}

// Signed out, the fragment answers nothing.
func TestDashboard_ReviewRowsNeedSignIn(t *testing.T) {
	t.Parallel()
	base, _, _, _ := rowsFixture(t)
	resp, err := http.Get(base + views.DashboardReviewRowsPath + "?s=alice/repo00:stack")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous rows = %d; want 401", resp.StatusCode)
	}
}

// repoRowsTips reads row's tips from a fragment or page.
func repoRowsTips(t *testing.T, doc htmltest.Node, ns, name string) []string {
	t.Helper()
	return strings.Fields(doc.One("#" + views.DashboardRepoRowID(ns, name)).Attr("data-dashboard-repo-tips"))
}

// The repo row fragment answers each named repo of the viewer's repo
// table with its whole row as the table draws it now, swapped out of band
// by id: a check on the base branch's tip moves its badge, running, then
// passed, then failed, and a check on a chip's tip moves the chip. A repo
// the viewer cannot read, one readable but not on their table, and a
// malformed name get nothing.
func TestDashboard_RepoRowsFragment(t *testing.T) {
	t.Parallel()
	base, sid, opts, store := rowsFixture(t)
	ctx := context.Background()
	// Public, so alice can read it, but in no namespace of hers.
	public := testutil.MustRegisterRepo(t, opts, "charlie", "public", "01HX0000000000000000000CHR")
	fixtures.SeedBranchStackWithUncoveredTip(t, public)
	if err := opts.Repos.SetVisibility(ctx, "charlie", "public", registry.VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	rowsURL := base + views.DashboardRepoRowsPath + "?r=alice/repo00&r=alice/repo01&r=charlie/secret&r=charlie/public&r=bogus&r=alice/&r=alice/repo00/x"

	resp, frag := dashboardGet(t, rowsURL, sid, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("status %d, Cache-Control = %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	if n := strings.Count(frag, `hx-swap-oob="true"`); n != 2 {
		t.Fatalf("rows = %d; want 2 (alice's two repos only)\n%s", n, frag)
	}
	if strings.Contains(frag, "charlie") {
		t.Error("a row leaked from a repo not on alice's table")
	}
	doc := htmltest.Parse(t, frag)
	id := views.DashboardRepoRowID("alice", "repo00")
	before := doc.One("#" + id)
	if before.Attr("data-dashboard-repo") != "alice/repo00" {
		t.Errorf("row = %s", before.HTML())
	}
	if before.Has("[data-dashboard-checks]") {
		t.Fatal("a checks badge before any check")
	}
	tips := repoRowsTips(t, doc, "alice", "repo00")
	if len(tips) != 3 {
		t.Fatalf("tips = %v", tips)
	}
	_, page := dashboardGet(t, base+"/alice?view=repos", sid, nil)
	if got := repoRowsTips(t, htmltest.Parse(t, page), "alice", "repo00"); strings.Join(got, " ") != strings.Join(tips, " ") {
		t.Errorf("fragment tips %v; the page's %v", tips, got)
	}
	chipBefore := before.One("[data-dashboard-stack]").Attr("data-dashboard-stack")

	rec, _ := opts.Repos.Get(ctx, "alice", "repo00")
	report := func(sha string, outcome checks.Outcome) {
		t.Helper()
		if err := store.Upsert(ctx, checks.Check{RepoID: rec.ID, CommitSHA: sha, Integration: checks.KindGitHub, Kind: checks.KindGitHub,
			CheckName: "build", Outcome: outcome, UpdatedAt: checks.Stamp(time.Now())}); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		outcome checks.Outcome
		state   string
	}{{checks.OutcomeRunning, "pending"}, {checks.OutcomePass, "success"}, {checks.OutcomeFail, "failure"}} {
		report(tips[0], step.outcome)
		_, frag = dashboardGet(t, rowsURL, sid, nil)
		doc = htmltest.Parse(t, frag)
		if got := doc.One("#" + id).One("[data-dashboard-checks]").Attr("data-dashboard-checks"); got != step.state {
			t.Errorf("badge after a %s check = %q; want %q", step.outcome, got, step.state)
		}
		if doc.One("#" + views.DashboardRepoRowID("alice", "repo01")).Has("[data-dashboard-checks]") {
			t.Error("repo01's row picked up repo00's base check")
		}
	}

	report(tips[2], checks.OutcomeFail)
	_, frag = dashboardGet(t, rowsURL, sid, nil)
	if got := htmltest.Parse(t, frag).One("#" + id).One("[data-dashboard-stack]").Attr("data-dashboard-stack"); got == chipBefore {
		t.Errorf("chip stayed %q after its stack's tip failed", got)
	}
}

// A repo in someone else's namespace that grants the viewer a role is on
// their table, live like their own: the page's row and the fragment's
// redraw of it carry the Collaborator tag and the same tips.
func TestDashboard_RepoRowsIncludeGrantedRepos(t *testing.T) {
	t.Parallel()
	base, sid, opts, _ := rowsFixture(t)
	if err := opts.Repos.SetGrant(context.Background(), "charlie", "secret", fixtureAuthor, registry.RoleWrite, "01HX0000000000000000000CHR"); err != nil {
		t.Fatalf("SetGrant: %v", err)
	}
	_, page := dashboardGet(t, base+"/alice?view=repos", sid, nil)
	row := htmltest.Parse(t, page).One(`[data-dashboard-repo="charlie/secret"]`)
	row.AssertText(`[data-dashboard-collaborator]`, "Collaborator")

	_, frag := dashboardGet(t, base+views.DashboardRepoRowsPath+"?r=charlie/secret", sid, nil)
	doc := htmltest.Parse(t, frag)
	live := doc.One("#" + views.DashboardRepoRowID("charlie", "secret"))
	live.AssertText(`[data-dashboard-collaborator]`, "Collaborator")
	if got, want := strings.Join(repoRowsTips(t, doc, "charlie", "secret"), " "), row.Attr("data-dashboard-repo-tips"); got != want || got == "" {
		t.Errorf("fragment tips %q; the page's %q", got, want)
	}
}

// Signed out, the repo row fragment answers nothing.
func TestDashboard_RepoRowsNeedSignIn(t *testing.T) {
	t.Parallel()
	base, _, _, _ := rowsFixture(t)
	resp, err := http.Get(base + views.DashboardRepoRowsPath + "?r=alice/repo00")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous rows = %d; want 401", resp.StatusCode)
	}
}
