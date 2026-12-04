package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/views"
)

type contribFixture struct {
	base               string
	aliceSID, bobSID   string
	aliceULID, bobULID string
	db                 *sql.DB
	rec                *activity.Recorder
}

// contribFixture boots a server whose island resolves (the vite dev URL
// stands in for a built manifest entry) with alice, bob, alice's public
// and private repos, and an org. Alice pushed twice today in her public
// repo, five times in her private one, and once in a repo since deleted.
func newContribFixture(t *testing.T) contribFixture {
	t.Helper()
	var rec *activity.Recorder
	var db *sql.DB
	_, hs, opts := testutil.NewTestServerWithDB(t, func(o *uiserver.Options, sqlDB *sql.DB) {
		rec = activity.New(sqlDB, sqlDB)
		db = sqlDB
		o.Activity = rec
		o.DevDistURL = "http://127.0.0.1:1"
	})
	f := contribFixture{base: hs.URL, db: db, rec: rec}
	f.aliceULID, _ = ulid.New()
	f.bobULID, _ = ulid.New()
	for _, u := range []users.User{
		{ULID: f.aliceULID, Handle: "alice", CreatedAt: "2026-05-22T00:00:00Z"},
		{ULID: f.bobULID, Handle: "bob", CreatedAt: "2026-06-01T00:00:00Z"},
	} {
		if err := opts.Users.Add(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	testutil.MustRegisterRepo(t, opts, "alice", "pub", f.aliceULID)
	testutil.MustRegisterRepo(t, opts, "alice", "priv", f.aliceULID)
	if err := opts.Repos.SetVisibility(context.Background(), "alice", "pub", registry.VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{Handle: "acme", GitHubOwner: "acme", CreatedByULID: f.aliceULID, CreatedAt: "2026-06-17T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()
	for repo, n := range map[string]int{repotest.ID("alice", "pub"): 2, repotest.ID("alice", "priv"): 5, "01DELETEDREPO0000000000000": 1} {
		if err := rec.Add(ctx, f.aliceULID, repo, now, activity.Counts{Pushes: n}); err != nil {
			t.Fatal(err)
		}
	}
	f.aliceSID, f.bobSID = randID(t), randID(t)
	opts.Sessions.Put(ctx, f.aliceSID, sessions.Session{UserULID: f.aliceULID, CSRFToken: "csrf-a", ExpiresAt: now.Add(time.Hour)})
	opts.Sessions.Put(ctx, f.bobSID, sessions.Session{UserULID: f.bobULID, CSRFToken: "csrf-b", ExpiresAt: now.Add(time.Hour)})
	return f
}

func contribGet(t *testing.T, url, sid string, cookies ...*http.Cookie) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if sid != "" {
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d\n%s", url, resp.StatusCode, body)
	}
	return string(body)
}

var contribPropsRe = regexp.MustCompile(`(?s)<script[^>]*id="props-contribution-chart"[^>]*>(.*?)</script>`)

// contribProps parses the chart's props from a page; ok is false when the
// page has no chart.
func contribProps(t *testing.T, page string) (views.ContributionChartProps, bool) {
	t.Helper()
	m := contribPropsRe.FindStringSubmatch(page)
	if m == nil {
		if strings.Contains(page, `data-widget="contribution-chart"`) {
			t.Fatal("chart mount without its props script")
		}
		return views.ContributionChartProps{}, false
	}
	var p views.ContributionChartProps
	if err := json.Unmarshal([]byte(m[1]), &p); err != nil {
		t.Fatalf("props: %v\n%s", err, m[1])
	}
	return p, true
}

func contribTotal(p views.ContributionChartProps) (pushes int) {
	for _, d := range p.Days {
		pushes += d[0]
	}
	return pushes
}

func TestContributionChartOnOwnDashboard(t *testing.T) {
	t.Parallel()
	f := newContribFixture(t)
	page := contribGet(t, f.base+"/alice", f.aliceSID)
	p, ok := contribProps(t, page)
	if !ok {
		t.Fatal("own dashboard has no contribution chart")
	}
	if !p.Self || p.Handle != "alice" || p.TimeZoneURL != activity.TimeZoneURL || p.TimeZone != "" {
		t.Errorf("props = handle %q self %v zone %q url %q; want alice's own chart with the zone endpoint", p.Handle, p.Self, p.TimeZone, p.TimeZoneURL)
	}
	if p.Joined != "2026-05-22" {
		t.Errorf("joined = %q, want 2026-05-22", p.Joined)
	}
	start, _ := time.Parse(time.DateOnly, p.Start)
	today, _ := time.Parse(time.DateOnly, p.Today)
	if start.Weekday() != time.Sunday || len(p.Days) != int(today.Sub(start).Hours()/24)+1 {
		t.Errorf("start %s (%s), today %s, %d days; want a Sunday start and one entry per day", p.Start, start.Weekday(), p.Today, len(p.Days))
	}
	// Her public and private repos count; the deleted repo does not.
	if got := contribTotal(p); got != 7 || p.Days[len(p.Days)-1][0] != 7 {
		t.Errorf("pushes = %d (today %v), want 7, all today", got, p.Days[len(p.Days)-1])
	}
	// The mount sits above the Repositories | Reviews grid, with a skeleton.
	mount, table := strings.Index(page, `data-widget="contribution-chart"`), strings.Index(page, `id="dashboard-table"`)
	if table < 0 || mount > table {
		t.Errorf("chart mount at %d, table at %d; want the chart above the table", mount, table)
	}
	if !strings.Contains(page, "data-contribution-skeleton") {
		t.Error("chart mount has no skeleton")
	}
	assertNoInlineScripts(t, chartFragment(t, page))
}

func TestContributionChartOnAnotherUsersHomeShowsOnlyReadableRepos(t *testing.T) {
	t.Parallel()
	f := newContribFixture(t)
	for _, tc := range []struct {
		viewer, sid string
		want        int
	}{
		{"bob", f.bobSID, 2},
		{"anonymous", "", 2},
	} {
		page := contribGet(t, f.base+"/alice", tc.sid)
		p, ok := contribProps(t, page)
		if !ok {
			t.Fatalf("%s: alice's home has no contribution chart", tc.viewer)
		}
		if p.Self || p.TimeZoneURL != "" || p.Handle != "alice" {
			t.Errorf("%s: self %v url %q handle %q; want a visitor's view", tc.viewer, p.Self, p.TimeZoneURL, p.Handle)
		}
		if got := contribTotal(p); got != tc.want {
			t.Errorf("%s: pushes = %d, want %d (the private repo hidden)", tc.viewer, got, tc.want)
		}
		if strings.Index(page, `data-widget="contribution-chart"`) > strings.Index(page, "namespace-about-repo-count") {
			t.Errorf("%s: chart mount below the repo list", tc.viewer)
		}
		assertNoInlineScripts(t, chartFragment(t, page))
	}
}

// The chart starts folded; the island records the viewer's choice both ways
// in gs_contrib_collapsed, and both homes render that state (prop and
// skeleton) so nothing jumps on mount.
func TestContributionChartCollapsedCookie(t *testing.T) {
	t.Parallel()
	f := newContribFixture(t)
	for _, tc := range []struct {
		name, sid string
		cookie    *http.Cookie
		want      bool
	}{
		{"own, no cookie", f.aliceSID, nil, true},
		{"own, collapsed", f.aliceSID, &http.Cookie{Name: "gs_contrib_collapsed", Value: "1"}, true},
		{"own, expanded", f.aliceSID, &http.Cookie{Name: "gs_contrib_collapsed", Value: "0"}, false},
		{"own, other value", f.aliceSID, &http.Cookie{Name: "gs_contrib_collapsed", Value: "x"}, true},
		{"visitor, no cookie", f.bobSID, nil, true},
		{"visitor, expanded", f.bobSID, &http.Cookie{Name: "gs_contrib_collapsed", Value: "0"}, false},
		{"anonymous, no cookie", "", nil, true},
		{"anonymous, expanded", "", &http.Cookie{Name: "gs_contrib_collapsed", Value: "0"}, false},
	} {
		var cookies []*http.Cookie
		if tc.cookie != nil {
			cookies = append(cookies, tc.cookie)
		}
		page := contribGet(t, f.base+"/alice", tc.sid, cookies...)
		p, ok := contribProps(t, page)
		if !ok {
			t.Fatalf("%s: no chart", tc.name)
		}
		if p.Collapsed != tc.want {
			t.Errorf("%s: collapsed = %v, want %v", tc.name, p.Collapsed, tc.want)
		}
		state := map[bool]string{false: "expanded", true: "collapsed"}[tc.want]
		if !strings.Contains(page, `data-contribution-skeleton="`+state+`"`) {
			t.Errorf("%s: skeleton is not %s", tc.name, state)
		}
	}
}

// Each day's sixth entry is its commits, from the repos the viewer can
// read, and the window reaches back to the first of them.
func TestContributionChartCommits(t *testing.T) {
	t.Parallel()
	f := newContribFixture(t)
	now := time.Now().UTC()
	old := now.AddDate(-3, 0, 0).Format(time.DateOnly)
	for _, row := range []struct {
		day, repo string
		n         int
	}{
		{old, repotest.ID("alice", "priv"), 4},
		{now.Format(time.DateOnly), repotest.ID("alice", "pub"), 3},
		{now.Format(time.DateOnly), "01DELETEDREPO0000000000000", 9},
	} {
		if _, err := f.db.Exec(`INSERT INTO user_activity_days (user_ulid, day, repo_id, commits) VALUES ($1, $2, $3, $4)
			ON CONFLICT (user_ulid, day, repo_id) DO UPDATE SET commits = excluded.commits`, f.aliceULID, row.day, row.repo, row.n); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		viewer, sid  string
		commits      int
		startsBefore bool
	}{
		{"alice", f.aliceSID, 7, true},
		{"bob", f.bobSID, 3, false},
	} {
		p, ok := contribProps(t, contribGet(t, f.base+"/alice", tc.sid))
		if !ok {
			t.Fatalf("%s: no chart", tc.viewer)
		}
		commits := 0
		for _, d := range p.Days {
			commits += d[5]
		}
		if commits != tc.commits || p.Days[len(p.Days)-1][5] != 3 {
			t.Errorf("%s: commits = %d (today %v), want %d, 3 today", tc.viewer, commits, p.Days[len(p.Days)-1], tc.commits)
		}
		if got := p.Start <= old; got != tc.startsBefore {
			t.Errorf("%s: start %s, first commit %s: reaches back = %v, want %v", tc.viewer, p.Start, old, got, tc.startsBefore)
		}
		if got := contribTotal(p); tc.viewer == "alice" && got != 7 {
			t.Errorf("%s: pushes = %d, want 7 (commits do not add in)", tc.viewer, got)
		}
	}
}

// The owner's chosen mode is what every viewer's chart opens on.
func TestContributionChartMode(t *testing.T) {
	t.Parallel()
	f := newContribFixture(t)
	if p, _ := contribProps(t, contribGet(t, f.base+"/alice", f.bobSID)); p.Mode != activity.ModeActivity {
		t.Errorf("default mode = %q, want activity", p.Mode)
	}
	if err := f.rec.SetChartMode(context.Background(), f.aliceULID, activity.ModeCommits); err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{f.aliceSID, f.bobSID, ""} {
		page := contribGet(t, f.base+"/alice", sid, &http.Cookie{Name: "gs_contrib_collapsed", Value: "0"})
		if p, _ := contribProps(t, page); p.Mode != activity.ModeCommits {
			t.Errorf("viewer %q: mode = %q, want commits", sid, p.Mode)
		}
		// On phones the open skeleton is one pattern row shorter: Deep
		// stacks folds away in Commits mode.
		if !strings.Contains(page, "@max-[600px]:h-[221px]") {
			t.Errorf("viewer %q: the skeleton keeps the Deep stacks row", sid)
		}
	}
}

func TestContributionChartNotOnOrgHomes(t *testing.T) {
	t.Parallel()
	f := newContribFixture(t)
	if _, ok := contribProps(t, contribGet(t, f.base+"/acme", f.aliceSID)); ok {
		t.Error("org home renders a contribution chart")
	}
}

// chartFragment is the page from the chart's preloads through its
// bootstrap script.
func chartFragment(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `data-testid="contribution-chart"`)
	if i < 0 {
		t.Fatal("no chart on the page")
	}
	rest := page[i:]
	end := strings.Index(rest, `type="module"`)
	if end < 0 {
		t.Fatal("chart has no bootstrap script")
	}
	return rest[:end+200]
}

var scriptTagRe = regexp.MustCompile(`<script[^>]*>`)

// assertNoInlineScripts fails on any script in frag that is neither the
// JSON props script nor loaded from a src: the CSP blocks inline scripts.
func assertNoInlineScripts(t *testing.T, frag string) {
	t.Helper()
	for _, tag := range scriptTagRe.FindAllString(frag, -1) {
		if strings.Contains(tag, `type="application/json"`) || strings.Contains(tag, " src=") {
			continue
		}
		t.Errorf("inline script in the chart fragment: %s", tag)
	}
}
