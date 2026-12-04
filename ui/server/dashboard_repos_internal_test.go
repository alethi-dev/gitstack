package server

import (
	"context"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestParseDashboardRepoQuery(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		raw  string
		want dashboardRepoQuery
	}{
		{"", dashboardRepoQuery{Scope: "all", Page: 1, Sort: "push"}},
		{"scope=mine&page=3&q=+site+&sort=name&view=repos", dashboardRepoQuery{Scope: "mine", Page: 3, Query: "site", Sort: "name"}},
		{"page=abc&sort=bogus", dashboardRepoQuery{Scope: "all", Page: 1, Sort: "push"}},
		{"scope=acme&page=-4", dashboardRepoQuery{Scope: "acme", Page: -4, Sort: "push"}},
	} {
		v, _ := url.ParseQuery(tt.raw)
		if got := parseDashboardRepoQuery(v); got != tt.want {
			t.Errorf("parse(%q) = %+v; want %+v", tt.raw, got, tt.want)
		}
	}
	long, _ := url.ParseQuery("q=" + strings.Repeat("x", 300))
	if got := parseDashboardRepoQuery(long); len(got.Query) != dashboardFilterMaxLen {
		t.Errorf("filter len = %d; want capped at %d", len(got.Query), dashboardFilterMaxLen)
	}
}

func TestDashboardListURLOmitsDefaults(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		q    dashboardRepoQuery
		want string
	}{
		{dashboardRepoQuery{Scope: "all", Page: 1, Sort: "push"}, "/alice"},
		{dashboardRepoQuery{Scope: "mine", Page: 2, Sort: "push"}, "/alice?page=2&scope=mine"},
		{dashboardRepoQuery{Scope: "all", Page: 1, Query: "a b", Sort: "name"}, "/alice?q=a+b&sort=name"},
		// On a page with the view switch every link names its view.
		{dashboardRepoQuery{Scope: "all", Page: 1, Sort: "push", View: "repos"}, "/alice?view=repos"},
		{dashboardRepoQuery{Scope: "mine", Page: 2, Sort: "push", View: "repos"}, "/alice?page=2&scope=mine&view=repos"},
	} {
		if got := dashboardListURL("/alice", tt.q); got != tt.want {
			t.Errorf("dashboardListURL(%+v) = %q; want %q", tt.q, got, tt.want)
		}
	}
}

// dashboardFixture is a viewer with a personal namespace holding personal
// repos and one org (acme) holding org repos. Repo i was last pushed i hours
// before now, so push order is repo index order.
func dashboardFixture(personal, org int, now time.Time) ([]dashboardNamespace, []dashboardRepoEntry) {
	namespaces := []dashboardNamespace{
		{Handle: "alice", Scope: views.DashboardScopeMine, Label: "Yours", Role: "personal"},
		{Handle: "acme", Scope: "acme", Label: "acme", Role: "owner", Tint: 1},
	}
	var entries []dashboardRepoEntry
	for i := range personal + org {
		ns := namespaces[0]
		if i >= personal {
			ns = namespaces[1]
		}
		entries = append(entries, dashboardRepoEntry{
			Rec:      registry.Repo{ID: repotest.ID(ns.Handle, fmt.Sprintf("repo%02d", i)), Namespace: ns.Handle, Name: fmt.Sprintf("repo%02d", i), Visibility: registry.VisibilityPrivate},
			NS:       ns,
			LastPush: now.Add(-time.Duration(i+1) * time.Hour),
		})
	}
	return namespaces, entries
}

func rowNames(l views.DashboardRepoList) []string {
	var out []string
	for _, r := range l.Rows {
		out = append(out, r.Namespace+"/"+r.Name)
	}
	return out
}

func TestDashboardPageSizeFitsTheWindow(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		cookie string
		want   int
	}{
		{"", views.DashboardMinPageSize},
		{"junk", views.DashboardMinPageSize},
		{"-500", views.DashboardMinPageSize},
		{"300", views.DashboardMinPageSize},
		{"923", 17},
		{"99999", views.DashboardMaxPageSize},
	} {
		r := httptest.NewRequest("GET", "/alice", nil)
		if tt.cookie != "" {
			r.Header.Set("Cookie", views.DashboardFitCookie+"="+tt.cookie)
		}
		if got := dashboardPageSize(r, views.DashboardRepoRowPx); got != tt.want {
			t.Errorf("cookie %q: page size %d, want %d", tt.cookie, got, tt.want)
		}
	}
}

func TestBuildDashboardRepoListPerPage(t *testing.T) {
	t.Parallel()
	now := time.Now()
	namespaces, entries := dashboardFixture(15, 10, now)
	l := buildDashboardRepoList("/alice", namespaces, entries, dashboardRepoQuery{Scope: "all", Page: 2, Sort: "push", PerPage: 17}, now)
	if l.PageSize != 17 || l.TotalPages != 2 || l.From != 18 || l.To != 25 || len(l.Rows) != 8 {
		t.Fatalf("17 per page, page 2 = size %d pages %d from %d to %d rows %d", l.PageSize, l.TotalPages, l.From, l.To, len(l.Rows))
	}
	if l.PrevURL != "/alice" {
		t.Errorf("prev = %q; the page size stays out of URLs", l.PrevURL)
	}
}

func TestBuildDashboardRepoListScopesAndPages(t *testing.T) {
	t.Parallel()
	now := time.Now()
	namespaces, entries := dashboardFixture(15, 10, now)

	all := buildDashboardRepoList("/alice", namespaces, entries, dashboardRepoQuery{Scope: "all", Page: 3, Sort: "push"}, now)
	if all.Total != 25 || all.TotalPages != 3 || all.Page != 3 || all.From != 21 || all.To != 25 {
		t.Fatalf("all page 3 = total %d pages %d page %d from %d to %d", all.Total, all.TotalPages, all.Page, all.From, all.To)
	}
	if got := rowNames(all); len(got) != 5 || got[0] != "acme/repo20" || got[4] != "acme/repo24" {
		t.Fatalf("all page 3 rows = %v", got)
	}
	if all.PrevURL != "/alice?page=2" || all.NextURL != "" {
		t.Errorf("prev/next = %q / %q", all.PrevURL, all.NextURL)
	}
	if len(all.Tabs) != 3 || all.Tabs[0].Count != 25 || all.Tabs[1].Count != 15 || all.Tabs[2].Count != 10 || !all.Tabs[0].Active {
		t.Errorf("tabs = %+v", all.Tabs)
	}
	if all.Tabs[1].URL != "/alice?scope=mine" || all.Tabs[2].URL != "/alice?scope=acme" {
		t.Errorf("tab URLs = %q, %q (tabs reset to page 1)", all.Tabs[1].URL, all.Tabs[2].URL)
	}

	clamped := buildDashboardRepoList("/alice", namespaces, entries, dashboardRepoQuery{Scope: "all", Page: 99, Sort: "push"}, now)
	if clamped.Page != 3 || len(clamped.Rows) != 5 {
		t.Errorf("page 99 clamps to %d with %d rows; want 3 with 5", clamped.Page, len(clamped.Rows))
	}
	low := buildDashboardRepoList("/alice", namespaces, entries, dashboardRepoQuery{Scope: "all", Page: -2, Sort: "push"}, now)
	if low.Page != 1 || low.PrevURL != "" || low.NextURL != "/alice?page=2" {
		t.Errorf("page -2 = page %d prev %q next %q", low.Page, low.PrevURL, low.NextURL)
	}

	org := buildDashboardRepoList("/alice", namespaces, entries, dashboardRepoQuery{Scope: "acme", Page: 1, Sort: "push"}, now)
	if org.Total != 10 || org.TotalPages != 1 || !org.Tabs[2].Active || org.Pages != nil {
		t.Errorf("acme scope = total %d pages %d tabs %+v pager %+v", org.Total, org.TotalPages, org.Tabs, org.Pages)
	}
	for _, r := range org.Rows {
		if r.Namespace != "acme" || r.Tint != 1 {
			t.Errorf("acme scope row %+v", r)
		}
	}

	mine := buildDashboardRepoList("/alice", namespaces, entries, dashboardRepoQuery{Scope: "alice", Page: 2, Sort: "push"}, now)
	if mine.Scope != views.DashboardScopeMine || mine.Total != 15 || len(mine.Rows) != 5 {
		t.Errorf("handle scope = scope %q total %d rows %d; want mine/15/5", mine.Scope, mine.Total, len(mine.Rows))
	}

	bogus := buildDashboardRepoList("/alice", namespaces, entries, dashboardRepoQuery{Scope: "bob", Page: 1, Sort: "push"}, now)
	if bogus.Scope != views.DashboardScopeAll || bogus.Total != 25 {
		t.Errorf("unknown scope = %q/%d; want all/25", bogus.Scope, bogus.Total)
	}
}

func TestBuildDashboardRepoListSortFilterAndEmpty(t *testing.T) {
	t.Parallel()
	now := time.Now()
	namespaces, entries := dashboardFixture(3, 2, now)
	// Make the oldest repo the most recently pushed one.
	entries[4].LastPush = now.Add(-time.Minute)
	entries[1].LastPush = time.Time{}

	byPush := buildDashboardRepoList("/alice", namespaces, entries, dashboardRepoQuery{Scope: "all", Page: 1, Sort: "push"}, now)
	if got := rowNames(byPush); strings.Join(got, ",") != "acme/repo04,alice/repo00,alice/repo02,acme/repo03,alice/repo01" {
		t.Errorf("push order = %v (never-pushed repo sorts last)", got)
	}
	if byPush.Rows[0].LastPush != "1m ago" || byPush.Rows[4].LastPush != "" {
		t.Errorf("last push labels = %q / %q", byPush.Rows[0].LastPush, byPush.Rows[4].LastPush)
	}

	byName := buildDashboardRepoList("/alice", namespaces, entries, dashboardRepoQuery{Scope: "all", Page: 1, Sort: "name"}, now)
	if got := rowNames(byName); strings.Join(got, ",") != "acme/repo03,acme/repo04,alice/repo00,alice/repo01,alice/repo02" {
		t.Errorf("name order = %v", got)
	}
	if byName.Tabs[1].URL != "/alice?scope=mine&sort=name" {
		t.Errorf("tab URL keeps sort: %q", byName.Tabs[1].URL)
	}

	entries[2].Stars, entries[3].Stars = 4, 9
	byStars := buildDashboardRepoList("/alice", namespaces, entries, dashboardRepoQuery{Scope: "all", Page: 1, Sort: "stars"}, now)
	if got := rowNames(byStars); strings.Join(got, ",") != "acme/repo03,alice/repo02,acme/repo04,alice/repo00,alice/repo01" {
		t.Errorf("stars order = %v (unstarred repos follow by last push)", got)
	}
	if byStars.Sort != views.DashboardSortStars || byStars.Rows[0].GitHubStars != 9 {
		t.Errorf("stars sort = %q, top row stars %d", byStars.Sort, byStars.Rows[0].GitHubStars)
	}
	if q := parseDashboardRepoQuery(url.Values{"sort": {"stars"}}); dashboardListURL("/alice", q) != "/alice?sort=stars" {
		t.Errorf("stars sort URL = %q", dashboardListURL("/alice", q))
	}

	filtered := buildDashboardRepoList("/alice", namespaces, entries, dashboardRepoQuery{Scope: "all", Page: 1, Query: "ACME/", Sort: "push"}, now)
	if filtered.Total != 2 || filtered.Tabs[0].Count != 5 {
		t.Errorf("filter total %d, all-tab count %d; want 2 and unfiltered 5", filtered.Total, filtered.Tabs[0].Count)
	}

	none := buildDashboardRepoList("/alice", namespaces, entries, dashboardRepoQuery{Scope: "all", Page: 1, Query: "zzz", Sort: "push"}, now)
	if none.Total != 0 || none.From != 0 || none.TotalPages != 1 || none.EmptyMessage != `No repositories match "zzz".` {
		t.Errorf("no match = %+v", none)
	}
	empty := buildDashboardRepoList("/alice", namespaces, nil, dashboardRepoQuery{Scope: "all", Page: 1, Sort: "push"}, now)
	if empty.EmptyMessage == "" || len(empty.Rows) != 0 {
		t.Errorf("no repos = %+v", empty)
	}
}

func TestDashboardPageLinksCollapseWithGaps(t *testing.T) {
	t.Parallel()
	q := dashboardRepoQuery{Scope: "all", Page: 6, Sort: "push"}
	var got []string
	for _, l := range dashboardPageLinks("/alice", q, 12) {
		switch {
		case l.Gap:
			got = append(got, "...")
		case l.Current:
			got = append(got, fmt.Sprintf("[%d]", l.Num))
		default:
			got = append(got, fmt.Sprint(l.Num))
		}
	}
	if strings.Join(got, " ") != "1 ... 5 [6] 7 ... 12" {
		t.Errorf("pager = %v", got)
	}
	if links := dashboardPageLinks("/alice", dashboardRepoQuery{Page: 1}, 4); len(links) != 4 {
		t.Errorf("4 pages render every number, got %d links", len(links))
	}
	if links := dashboardPageLinks("/alice", dashboardRepoQuery{Page: 1}, 1); links != nil {
		t.Errorf("single page renders no pager, got %+v", links)
	}
}

func TestAgoLabel(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		d    time.Duration
		want string
	}{
		{10 * time.Second, "just now"},
		{12 * time.Minute, "12m ago"},
		{3 * time.Hour, "3h ago"},
		{50 * time.Hour, "2d ago"},
		{15 * 24 * time.Hour, "2w ago"},
		{70 * 24 * time.Hour, "2mo ago"},
		{800 * 24 * time.Hour, "2y ago"},
	} {
		if got := agoLabel(now.Add(-tt.d), now); got != tt.want {
			t.Errorf("agoLabel(-%v) = %q; want %q", tt.d, got, tt.want)
		}
	}
}

// commitAt writes an empty-tree commit dated at to the bare repo and points
// refs/heads/<branch> at it.
func commitAt(t *testing.T, bare, branch string, at time.Time) string {
	t.Helper()
	tree := gitOutput(t, bare, nil, "mktree")
	stamp := at.UTC().Format(time.RFC3339)
	sha := gitOutput(t, bare, []string{
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_AUTHOR_DATE=" + stamp,
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com", "GIT_COMMITTER_DATE=" + stamp,
	}, "commit-tree", tree, "-m", branch)
	gitOutput(t, bare, nil, "update-ref", "refs/heads/"+branch, sha)
	return sha
}

func gitOutput(t *testing.T, bare string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func TestLoadRepoFactsLastPushTracksRefMoves(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	bare := repotest.Path(root, "lastpush", "repo")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	ctx := context.Background()
	s := &Server{opts: Options{RepoRoot: root}}
	rec := &registry.Repo{ID: repotest.ID("lastpush", "repo"), Namespace: "lastpush", Name: "repo"}

	empty, err := s.loadRepoFacts(ctx, rec)
	if err != nil || !empty.LastPush.IsZero() {
		t.Fatalf("empty repo facts = %+v, %v; want zero last push", empty, err)
	}

	base := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	commitAt(t, bare, "main", base)
	commitAt(t, bare, "feature", base.Add(2*time.Hour))
	facts, err := s.loadRepoFacts(ctx, rec)
	if err != nil || !facts.LastPush.Equal(base.Add(2*time.Hour)) {
		t.Fatalf("facts = %+v, %v; want newest branch tip time", facts, err)
	}
	again, err := s.loadRepoFacts(ctx, rec)
	if err != nil || again != facts {
		t.Fatalf("unchanged refs should hit the cache (same pointer), got %p vs %p", again, facts)
	}

	commitAt(t, bare, "main", base.Add(5*time.Hour))
	moved, err := s.loadRepoFacts(ctx, rec)
	if err != nil || moved == facts || !moved.LastPush.Equal(base.Add(5*time.Hour)) {
		t.Fatalf("moved ref facts = %+v, %v; want recomputed last push", moved, err)
	}
}

// TestDashboardRepoListAssemblesViewerNamespaces covers the handler-side
// assembly: the personal namespace plus member orgs, readability as the
// viewer (a site admin's powers dropped), and last push read from disk.
func TestDashboardRepoListAssemblesViewerNamespaces(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	mkRepo := func(ns, name string, pushed time.Time) registry.Repo {
		bare := repotest.Path(root, ns, name)
		if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
		if !pushed.IsZero() {
			commitAt(t, bare, "main", pushed)
		}
		return registry.Repo{ID: repotest.ID(ns, name), Namespace: ns, Name: name, OwnerULID: "owner-" + ns, Visibility: registry.VisibilityPrivate}
	}
	now := time.Now().UTC().Truncate(time.Second)
	all := []registry.Repo{
		mkRepo("acme", "api", now.Add(-time.Hour)),
		mkRepo("alice", "site", now.Add(-2*time.Hour)),
		mkRepo("alice", "empty", time.Time{}),
		mkRepo("bob", "infra", now),
		mkRepo("globex", "secret", now),
	}
	all[1].OwnerULID, all[2].OwnerULID = "alice-ulid", "alice-ulid"
	viewer := &users.User{ULID: "alice-ulid", Handle: "alice", IsAdmin: true, OrgMemberships: map[string]string{"acme": registry.OrgRoleAdmin}}

	s := &Server{opts: Options{RepoRoot: root}}
	list := s.dashboardRepoList(context.Background(), viewer, all, dashboardRepoQuery{Scope: "all", Page: 1, Sort: "push"})
	if got := strings.Join(rowNames(list), ","); got != "acme/api,alice/site,alice/empty" {
		t.Fatalf("rows = %s; want own + member-org repos by push, no admin-only reads", got)
	}
	if list.Rows[0].LastPush != "1h ago" || list.Rows[2].LastPush != "" {
		t.Errorf("last push = %q / %q", list.Rows[0].LastPush, list.Rows[2].LastPush)
	}
	if len(list.Tabs) != 3 || list.Tabs[1].Label != "Yours" || list.Tabs[2].Label != "acme" || list.Tabs[2].Count != 1 {
		t.Errorf("tabs = %+v", list.Tabs)
	}
	if !viewer.IsAdmin {
		t.Error("dashboardViewer must not mutate the caller's user")
	}
}
