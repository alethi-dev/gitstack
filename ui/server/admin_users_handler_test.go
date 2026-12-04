package server_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/views"
)

// fakeAdminUsers is the provider fixture: four accounts spread across the
// segments, timed relative to now so the 7d/30d windows hold.
//
//	alice  admin, joined 3d ago, seen 10 min ago, 2 devices, Pro, 3 repos,
//	       GitHub and a passkey, signed in 2 hours ago
//	bob    joined 60d ago, seen 3d ago, 1 device, Enterprise, 1 repo,
//	       disabled, GitHub, signed in 5 days ago
//	carol  joined 90d ago, seen 40d ago, 1 device, Free, single sign-on
//	dave   joined 2d ago, never seen, no devices, Free, no sign-in method
func fakeAdminUsers(o *server.Options) {
	now := time.Now().UTC()
	ts := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	day := 24 * time.Hour
	o.AdminUsers = func(ctx context.Context) ([]adminstate.UserSummary, error) {
		return []adminstate.UserSummary{
			{Handle: "alice", Email: "alice@corp.io", IsAdmin: true, CreatedAt: ts(3 * day), Devices: 2, LastSeenAt: ts(10 * time.Minute), GSVersion: "0.7.1",
				Methods: []string{"github", "passkey"}, LastSignInAt: ts(2 * time.Hour)},
			{Handle: "bob", Email: "bob@example.com", CreatedAt: ts(60 * day), Devices: 1, LastSeenAt: ts(3 * day),
				Disabled: true, Methods: []string{"github"}, LastSignInAt: ts(5 * day)},
			{Handle: "carol", Email: "carol@example.com", CreatedAt: ts(90 * day), Devices: 1, LastSeenAt: ts(40 * day), Methods: []string{"oidc"}},
			{Handle: "dave", Email: "dave@corp.io", CreatedAt: ts(2 * day)},
		}, nil
	}
	o.AdminNamespaces = func(ctx context.Context) (map[string]adminstate.NamespaceFacts, error) {
		return map[string]adminstate.NamespaceFacts{
			"alice": {Tier: "pro", Repos: 3},
			"bob":   {Tier: "max", Repos: 1},
			"acme":  {Tier: "free", Repos: 4, Org: true},
		}, nil
	}
	o.AdminUserDetail = func(ctx context.Context, handle string) (*adminstate.UserReport, error) {
		if handle != "newbie" {
			return nil, adminstate.ErrUserNotFound
		}
		return &adminstate.UserReport{
			UserSummary: adminstate.UserSummary{
				Handle: "newbie", ULID: "01JUSERNEWBIE", Email: "new@corp.io",
				IsAdmin: true, CreatedAt: "2026-07-01T00:00:00Z", Devices: 1,
				Sessions: 1, LastSeenAt: "2026-07-08T00:00:00Z",
			},
			Tier: "pro",
			DeviceList: []adminstate.DeviceLine{
				{Name: "laptop", LastSeenAt: "2026-07-08T00:00:00Z", LastSeenIP: "10.0.0.9", ClientVersion: "0.6.2"},
			},
			Repos: []adminstate.UserRepo{
				{Namespace: "acme", Name: "api", Visibility: "private", Role: "write"},
				{Namespace: "newbie", Name: "dotfiles", Visibility: "private", Role: "owner"},
				{Namespace: "octo", Name: "tools", Visibility: "public", Role: "read"},
			},
		}, nil
	}
	o.AdminUserInvites = func(ctx context.Context, handle string) (*views.AdminUserInvites, error) {
		return &views.AdminUserInvites{
			Quota: 10, Remaining: 8, Sent: 2, Accepted: 1, TransitiveAccepted: 3,
			Rows: []views.AdminInviteRow{
				{ULID: "01JINV1", Email: "friend@example.com", Status: "redeemed", CreatedAt: "2026-07-02T00:00:00Z", ExpiresAt: "2026-08-02T00:00:00Z", RedeemedAt: "2026-07-03T00:00:00Z", RedeemedByULID: "01JFRIEND", RedeemedByHandle: "friend"},
			},
		}, nil
	}
}

func TestAdminUsersPagesRequireAdmin(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminUsers)
	_, memberCookie := seedFeedbackUser(t, opts)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	for _, path := range []string{"/admin/users", "/admin/users/newbie"} {
		anon, err := http.Get(hs.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		anon.Body.Close()
		if anon.StatusCode != http.StatusNotFound {
			t.Fatalf("anonymous %s status = %d; want 404", path, anon.StatusCode)
		}

		member := getWithCookie(t, hs.URL+path, memberCookie)
		member.Body.Close()
		if member.StatusCode != http.StatusNotFound {
			t.Fatalf("non-admin %s status = %d; want 404", path, member.StatusCode)
		}

		admin := getWithCookie(t, hs.URL+path, adminCookie)
		body, _ := io.ReadAll(admin.Body)
		admin.Body.Close()
		if admin.StatusCode != http.StatusOK {
			t.Fatalf("admin %s status = %d; body=%s", path, admin.StatusCode, body)
		}
		if !strings.Contains(string(body), `aria-label="Admin sections"`) {
			t.Fatalf("admin %s missing admin chrome; body=%s", path, body)
		}
	}
}

// adminGetHTML fetches path as the given admin and returns the body.
func adminGetHTML(t *testing.T, url string, cookie *http.Cookie) string {
	t.Helper()
	resp := getWithCookie(t, url, cookie)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d; body=%s", url, resp.StatusCode, body)
	}
	return string(body)
}

// adminRowOrder returns the values of attr (data-admin-user,
// data-admin-repo) in document order.
func adminRowOrder(html, attr string) []string {
	var out []string
	for _, part := range strings.Split(html, attr+`="`)[1:] {
		out = append(out, part[:strings.IndexByte(part, '"')])
	}
	return out
}

// adminSegmentTile returns the markup of one segment tile.
func adminSegmentTile(t *testing.T, html, key string) string {
	t.Helper()
	i := strings.Index(html, `data-admin-segment="`+key+`"`)
	if i < 0 {
		t.Fatalf("no %s segment tile; body=%s", key, html)
	}
	tile := html[strings.LastIndex(html[:i], "<a "):]
	return tile[:strings.Index(tile, "</a>")]
}

func TestAdminUsersListRendersRows(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminUsers)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	html := adminGetHTML(t, hs.URL+"/admin/users", adminCookie)
	for _, want := range []string{
		`href="/admin/users/alice"`, `title="alice@corp.io"`, `data-admin-admin>Admin<`,
		`data-admin-plan="pro"`, ">Pro<", ">Enterprise<", ">Free<",
		"10 min ago", "3 days ago", "never",
		`data-admin-activity="day"`, `data-admin-activity="month"`, `data-admin-activity="old"`, `data-admin-activity="never"`,
		"4 users", "Showing 1 to 4 of 4",
		`aria-sort="descending"`, `data-admin-sort="seen"`,
		`placeholder="Handle or email"`, `aria-keyshortcuts="/"`,
		"/static/admin-lists.js",
		`data-admin-cli="gs 0.7.1"`, `data-admin-cli="-"`, `data-admin-cli="never"`,
		`data-admin-method="github"`, `data-admin-method="passkey"`, `data-admin-method="oidc"`,
		">Passkey<", "data-admin-method-none>none<",
		`data-admin-disabled>Disabled<`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("users list missing %q; body=%s", want, html)
		}
	}
	// Default order is most recently seen first; never-seen sorts last.
	if got, want := strings.Join(adminRowOrder(html, "data-admin-user"), ","), "alice,bob,carol,dave"; got != want {
		t.Fatalf("default order = %s; want %s", got, want)
	}
	// Sessions, devices and the last sign-in moved off the list: the last
	// sign-in folds into Last seen, the devices into CLI.
	for _, gone := range []string{">Sessions<", ">Last sign-in<", `data-admin-sort="signin"`} {
		if strings.Contains(html, gone) {
			t.Fatalf("users list still shows %s; body=%s", gone, html)
		}
	}
	// Without a release check no version reads as old.
	if strings.Contains(html, "data-admin-cli-old") {
		t.Fatalf("a gs version reads old with no release known; body=%s", html)
	}
	// Joined renders as a human date with the full timestamp in the title.
	joined := time.Now().UTC().Add(-3 * 24 * time.Hour).Format("Jan 2, 2006")
	if !strings.Contains(html, ">"+joined+"<") {
		t.Fatalf("users list missing joined date %q; body=%s", joined, html)
	}
}

func TestAdminUsersSegments(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminUsers)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	counts := map[string]string{"all": "4", "active": "2", "new": "2", "dormant": "2", "admins": "1", "disabled": "1"}
	for _, tc := range []struct {
		segment string
		rows    string
	}{
		{"all", "alice,bob,carol,dave"},
		{"active", "alice,bob"},
		{"new", "alice,dave"},
		{"dormant", "carol,dave"},
		{"admins", "alice"},
		{"disabled", "bob"},
	} {
		t.Run(tc.segment, func(t *testing.T) {
			html := adminGetHTML(t, hs.URL+"/admin/users?segment="+tc.segment, adminCookie)
			if got := strings.Join(adminRowOrder(html, "data-admin-user"), ","); got != tc.rows {
				t.Fatalf("rows = %s; want %s", got, tc.rows)
			}
			// Tile counts span every account, whichever segment is selected.
			for key, n := range counts {
				tile := adminSegmentTile(t, html, key)
				if !strings.Contains(tile, ">"+n+"<") {
					t.Errorf("%s tile count: want %s in %s", key, n, tile)
				}
				if selected := strings.Contains(tile, `aria-current="page"`); selected != (key == tc.segment) {
					t.Errorf("%s tile selected = %v with segment %s", key, selected, tc.segment)
				}
			}
		})
	}
}

func TestAdminUsersPlanFilter(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminUsers)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	for plan, want := range map[string]string{"free": "carol,dave", "pro": "alice", "max": "bob", "bogus": "alice,bob,carol,dave"} {
		html := adminGetHTML(t, hs.URL+"/admin/users?plan="+plan, adminCookie)
		if got := strings.Join(adminRowOrder(html, "data-admin-user"), ","); got != want {
			t.Errorf("plan=%s rows = %s; want %s", plan, got, want)
		}
	}
	html := adminGetHTML(t, hs.URL+"/admin/users?plan=max&segment=active", adminCookie)
	if !strings.Contains(html, `<option value="max" selected>Enterprise</option>`) {
		t.Fatalf("plan select does not show Enterprise selected; body=%s", html)
	}
	if !strings.Contains(html, "1 of 4 users") {
		t.Fatalf("filtered count missing; body=%s", html)
	}
	// The segment rides along in the search form; the plan is its own control.
	if !strings.Contains(html, `<input type="hidden" name="segment" value="active">`) {
		t.Fatalf("search form drops the segment; body=%s", html)
	}
	// Segment tiles keep the plan filter.
	if !strings.Contains(adminSegmentTile(t, html, "dormant"), `href="/admin/users?plan=max&amp;segment=dormant"`) {
		t.Fatalf("segment tile drops the plan; body=%s", html)
	}
}

func TestAdminUsersSort(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminUsers)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	for _, tc := range []struct {
		query, rows, activeSort, ariaSort string
	}{
		{"", "alice,bob,carol,dave", "seen", "descending"},
		{"?sort=seen&dir=asc", "dave,carol,bob,alice", "seen", "ascending"},
		{"?sort=joined", "dave,alice,bob,carol", "joined", "descending"},
		{"?sort=handle", "alice,bob,carol,dave", "handle", "ascending"},
		{"?sort=handle&dir=desc", "dave,carol,bob,alice", "handle", "descending"},
		{"?sort=repos", "alice,bob,carol,dave", "repos", "descending"},
		// signin has no column any more; its links still sort.
		{"?sort=signin", "alice,bob,carol,dave", "", ""},
		{"?sort=signin&dir=asc", "carol,dave,bob,alice", "", ""},
		{"?sort=bogus", "alice,bob,carol,dave", "seen", "descending"},
	} {
		html := adminGetHTML(t, hs.URL+"/admin/users"+tc.query, adminCookie)
		if got := strings.Join(adminRowOrder(html, "data-admin-user"), ","); got != tc.rows {
			t.Errorf("%q rows = %s; want %s", tc.query, got, tc.rows)
		}
		if tc.activeSort == "" {
			if strings.Contains(html, "aria-sort=") {
				t.Errorf("%q: a header claims the sort", tc.query)
			}
			continue
		}
		if strings.Count(html, "aria-sort=") != 1 {
			t.Errorf("%q: want exactly one aria-sort header", tc.query)
		}
		th := html[strings.Index(html, "aria-sort="):]
		th = th[:strings.Index(th, "</th>")]
		if !strings.Contains(th, `aria-sort="`+tc.ariaSort+`"`) || !strings.Contains(th, `data-admin-sort="`+tc.activeSort+`"`) {
			t.Errorf("%q active header = %s; want %s %s", tc.query, th, tc.activeSort, tc.ariaSort)
		}
	}

	// Clicking the active header flips it; another header starts at its
	// own default, and the filters ride along.
	html := adminGetHTML(t, hs.URL+"/admin/users?q=o&segment=active", adminCookie)
	for _, want := range []string{
		`href="/admin/users?dir=asc&amp;q=o&amp;segment=active&amp;sort=seen"`,
		`href="/admin/users?q=o&amp;segment=active&amp;sort=handle"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("sort header link %s missing; body=%s", want, html)
		}
	}
}

func TestAdminUsersListFilter(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminUsers)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	// Case-insensitive email substring.
	html := adminGetHTML(t, hs.URL+"/admin/users?q=CORP.IO", adminCookie)
	if got := strings.Join(adminRowOrder(html, "data-admin-user"), ","); got != "alice,dave" {
		t.Fatalf("email filter rows = %s; want alice,dave", got)
	}
	if !strings.Contains(html, "2 of 4 users") {
		t.Fatalf("filter count missing; body=%s", html)
	}
	// A handle substring matches too, and combines with the segment.
	html = adminGetHTML(t, hs.URL+"/admin/users?q=DAV&segment=new", adminCookie)
	if got := strings.Join(adminRowOrder(html, "data-admin-user"), ","); got != "dave" {
		t.Fatalf("handle+segment filter rows = %s; want dave", got)
	}
	// No match renders the empty state, not an error.
	html = adminGetHTML(t, hs.URL+"/admin/users?q=nosuch", adminCookie)
	if !strings.Contains(html, "No matching users.") {
		t.Fatalf("empty filter state missing; body=%s", html)
	}
}

// TestAdminUsersWithoutNamespaceFacts pins the best-effort posture: with no
// namespace provider every account reads Free with no repos.
func TestAdminUsersWithoutNamespaceFacts(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		fakeAdminUsers(o)
		o.AdminNamespaces = nil
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)

	html := adminGetHTML(t, hs.URL+"/admin/users", adminCookie)
	if strings.Count(html, `data-admin-plan="free"`) != 4 {
		t.Fatalf("want every account Free without namespace facts; body=%s", html)
	}
}

// The CLI column reads amber for a gs older than the newest release the
// server supports; a current or unparseable version does not.
func TestAdminUsersCLIOld(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		fakeAdminUsers(o)
		inner := o.AdminUsers
		o.AdminUsers = func(ctx context.Context) ([]adminstate.UserSummary, error) {
			list, err := inner(ctx)
			list[1].GSVersion, list[2].GSVersion = "0.8.0", "dev"
			return list, err
		}
		o.Releases = stubReleases{newest: "0.9.0", latest: "0.8.0"}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)

	doc := htmltest.Parse(t, adminGetHTML(t, hs.URL+"/admin/users", adminCookie))
	doc.Assert(`[data-admin-user="alice"] [data-admin-cli="gs 0.7.1"][data-admin-cli-old]`)
	doc.AssertNone(`[data-admin-user="bob"] [data-admin-cli-old]`, `[data-admin-user="carol"] [data-admin-cli-old]`)
	doc.AssertText(`[data-admin-user="carol"] [data-admin-cli]`, "gs dev")
}

// Last seen is the later of the devices' last call and the last browser
// sign-in, and Active and Dormant judge by it: an account that only signs
// in on the web is active.
func TestAdminUsersLastSeenFoldsSignIn(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		fakeAdminUsers(o)
		inner := o.AdminUsers
		o.AdminUsers = func(ctx context.Context) ([]adminstate.UserSummary, error) {
			list, err := inner(ctx)
			list[3].LastSignInAt = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
			return list, err
		}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)

	html := adminGetHTML(t, hs.URL+"/admin/users?segment=active", adminCookie)
	if got := strings.Join(adminRowOrder(html, "data-admin-user"), ","); got != "alice,dave,bob" {
		t.Fatalf("active rows = %s; want alice,dave,bob", got)
	}
	htmltest.Parse(t, html).AssertText(`[data-admin-user="dave"] [data-admin-activity="day"]`, "1 hour ago")
}

func TestAdminUserDetailRendersReport(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		fakeAdminUsers(o)
		o.Releases = stubReleases{newest: "0.7.0", latest: "0.7.0"}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)
	ctx := context.Background()
	for _, in := range []feedback.CreateInput{
		{Kind: feedback.KindBug, Title: "Stack view loses scroll", AuthorULID: "01JUSERNEWBIE"},
		{Kind: feedback.KindFeature, Title: "Dark diff gutter", AuthorULID: "01JUSERNEWBIE"},
		{Kind: feedback.KindBug, Title: "Someone else's", AuthorULID: "01JSOMEONEELSE"},
	} {
		if _, err := opts.Feedback.Create(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range opts.Feedback.List(ctx) {
		if item.Title == "Dark diff gutter" {
			if _, err := opts.Feedback.Respond(ctx, item.ID, feedback.RespondInput{Response: "Soon.", ResponderULID: "01JSOMEONEELSE"}); err != nil {
				t.Fatal(err)
			}
		}
	}

	html := adminGetHTML(t, hs.URL+"/admin/users/newbie", adminCookie)
	doc := htmltest.Parse(t, html)
	doc.Assert(`[data-admin-user-head] a[href="/admin/users"]`, `[data-admin-user-head] [data-admin-admin]`,
		`[data-admin-user-head] [data-admin-plan="pro"]`)
	doc.AssertText(`[data-admin-user-head] h2`, "newbie")
	doc.AssertText(`[data-admin-user-when]`, "joined Jul 1, 2026 · last seen Jul 8, 2026")
	doc.AssertText(`[data-admin-ulid]`, "01JUSERNEWBIE")
	doc.AssertText(`[data-admin-email] [data-admin-row-sub]`, "new@corp.io")
	doc.AssertText(`[data-admin-fact="plan"] [data-admin-row-sub]`, "Pro")
	// Without contact emails wired the address is not judged.
	doc.AssertNone(`[data-admin-email-confirmed]`, `[data-admin-email-unconfirmed]`)

	// The device, its gs older than the newest release.
	doc.AssertText(`[data-admin-device="laptop"] [data-admin-row-sub]`, "last seen Jul 8, 2026 · 10.0.0.9")
	doc.AssertText(`[data-admin-device="laptop"] [data-admin-device-gs="0.6.2"][data-admin-cli-old]`, "gs 0.6.2")

	// Invites: the sum, and each invite under it.
	doc.AssertText(`[data-admin-invites] summary [data-admin-row-sub]`, "2 sent, 1 accepted, 8 of 10 left")
	doc.Assert(`[data-admin-invite="01JINV1"] a[href="/admin/users/friend"]`)
	doc.AssertText(`[data-admin-invites-tree]`, "3")

	// Every repo newbie reaches, in the report's order, with its role;
	// open reviews are unknown without the repos listing.
	doc.AssertText(`#user-repos [data-admin-aside]`, "3")
	for _, want := range []struct{ repo, role string }{
		{"acme/api", "write"}, {"newbie/dotfiles", "owner"}, {"octo/tools", "read"},
	} {
		row := `[data-admin-user-repo="` + want.repo + `"]`
		doc.Assert(row + ` a[href="/admin/repos/` + want.repo + `"]`)
		doc.AssertText(row+` [data-admin-user-repo-role]`, want.role)
		doc.AssertText(row+` [data-admin-open-reviews]`, "-")
	}
	var got []string
	for _, n := range doc.All(`[data-admin-user-repo]`) {
		got = append(got, n.Attr("data-admin-user-repo"))
	}
	if !slices.Equal(got, []string{"acme/api", "newbie/dotfiles", "octo/tools"}) {
		t.Fatalf("repo rows = %v; want the report's order", got)
	}

	// The feedback newbie sent, newest first, the unanswered one marked;
	// each links to the feedback board.
	if n := doc.Count(`[data-admin-user-feedback]`); n != 2 {
		t.Fatalf("feedback rows = %d; want 2", n)
	}
	if !strings.Contains(html, "Stack view loses scroll") || strings.Contains(html, "Someone else") {
		t.Fatalf("feedback rows are not newbie's; body=%s", html)
	}
	doc.Assert(`[data-admin-feedback-respond][href="/admin/feedback"]`)
	if n := doc.Count(`[data-admin-user-feedback] [data-tone="blue"]`); n != 1 {
		t.Fatalf("awaiting feedback = %d; want 1", n)
	}
}

// Empty sections hide: an account with no device, session, repo or
// feedback shows Account and Access only.
func TestAdminUserDetailHidesEmptySections(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		fakeAdminUsers(o)
		inner := o.AdminUserDetail
		o.AdminUserDetail = func(ctx context.Context, handle string) (*adminstate.UserReport, error) {
			rep, err := inner(ctx, handle)
			if rep != nil {
				rep.DeviceList, rep.Repos = nil, nil
			}
			return rep, err
		}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)

	doc := htmltest.Parse(t, adminGetHTML(t, hs.URL+"/admin/users/newbie", adminCookie))
	doc.Assert(`#user-account`, `#user-access`)
	doc.AssertNone(`#user-devices`, `#user-repos`, `#user-feedback`)
}

// The user page's open reviews come from the repos page's cached listing
// and never load it: cold, every count is "-"; once the repos page has
// measured, a listed repo shows its count.
func TestAdminUserDetailReposOpenReviews(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		fakeAdminUsers(o)
		fakeAdminRepos(o)
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)
	page := hs.URL + "/admin/users/newbie"
	api := `[data-admin-user-repo="acme/api"] [data-admin-open-reviews]`

	for range 2 {
		doc := htmltest.Parse(t, adminGetHTML(t, page, adminCookie))
		doc.AssertText(api, "-")
	}
	adminGetHTML(t, hs.URL+"/admin/repos", adminCookie)
	doc := htmltest.Parse(t, adminGetHTML(t, page, adminCookie))
	doc.AssertText(api, "3")
	doc.AssertText(`[data-admin-user-repo="newbie/dotfiles"] [data-admin-open-reviews]`, "-")
}

func TestAdminUserDetailUnknownHandle404s(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminUsers)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	resp := getWithCookie(t, hs.URL+"/admin/users/nobody", adminCookie)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown handle status = %d; want 404", resp.StatusCode)
	}
}

// TestAdminUsersPagesWithoutProviders pins the nil-provider posture (server
// wired without the admin DB): both pages render the unavailable empty state
// rather than crashing.
func TestAdminUsersPagesWithoutProviders(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	for _, path := range []string{"/admin/users", "/admin/users/anyone"} {
		resp := getWithCookie(t, hs.URL+path, adminCookie)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d; want 200", path, resp.StatusCode)
		}
		if !strings.Contains(string(body), "Admin data is unavailable on this server.") {
			t.Fatalf("%s missing unavailable state; body=%s", path, body)
		}
	}
}

// fakeManyAdminUsers wires 60 device-less accounts (user00..user59, joined
// in ascending order, never seen) so the 50-row page cut is observable.
func fakeManyAdminUsers(o *server.Options) {
	o.AdminUsers = func(ctx context.Context) ([]adminstate.UserSummary, error) {
		users := make([]adminstate.UserSummary, 0, 60)
		for i := 0; i < 60; i++ {
			users = append(users, adminstate.UserSummary{
				Handle:    fmt.Sprintf("user%02d", i),
				Email:     fmt.Sprintf("user%02d@example.com", i),
				CreatedAt: fmt.Sprintf("2026-01-01T00:00:%02dZ", i),
			})
		}
		return users, nil
	}
}

func TestAdminUsersListPaginates(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeManyAdminUsers)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	// Page 1 sorted by join date: the 50 newest accounts (user59 down to
	// user10), a next link, a disabled prev.
	html := adminGetHTML(t, hs.URL+"/admin/users?sort=joined", adminCookie)
	if got := strings.Count(html, "data-admin-user="); got != 50 {
		t.Fatalf("page 1 rows = %d; want 50; body=%s", got, html)
	}
	for _, want := range []string{`data-admin-user="user59"`, `data-admin-user="user10"`, "page 1 of 2", "Showing 1 to 50 of 60", `href="/admin/users?page=2&amp;sort=joined"`, "60 users"} {
		if !strings.Contains(html, want) {
			t.Fatalf("page 1 missing %q; body=%s", want, html)
		}
	}
	if strings.Contains(html, `data-admin-user="user09"`) || strings.Contains(html, `data-admin-page="prev"`) {
		t.Fatalf("page 1 leaked page-2 rows or a prev link; body=%s", html)
	}

	// Page 2: the remaining 10, a prev link back to page 1, no next link.
	html = adminGetHTML(t, hs.URL+"/admin/users?sort=joined&page=2", adminCookie)
	if got := strings.Count(html, "data-admin-user="); got != 10 {
		t.Fatalf("page 2 rows = %d; want 10; body=%s", got, html)
	}
	for _, want := range []string{`data-admin-user="user09"`, `data-admin-user="user00"`, "page 2 of 2", "Showing 51 to 60 of 60", `href="/admin/users?sort=joined"`} {
		if !strings.Contains(html, want) {
			t.Fatalf("page 2 missing %q; body=%s", want, html)
		}
	}
	if strings.Contains(html, `data-admin-page="next"`) {
		t.Fatalf("page 2 has a next link; body=%s", html)
	}

	// An out-of-range page clamps to the last page instead of erroring.
	html = adminGetHTML(t, hs.URL+"/admin/users?page=99", adminCookie)
	if !strings.Contains(html, "page 2 of 2") {
		t.Fatalf("out-of-range page did not clamp; body=%s", html)
	}

	// Every filter and the sort ride along in the pager links.
	html = adminGetHTML(t, hs.URL+"/admin/users?q=user&segment=dormant&plan=free&sort=handle&dir=desc", adminCookie)
	next := `href="/admin/users?dir=desc&amp;page=2&amp;plan=free&amp;q=user&amp;segment=dormant&amp;sort=handle"`
	if !strings.Contains(html, next) {
		t.Fatalf("pager next link %s missing; body=%s", next, html)
	}
	html = adminGetHTML(t, hs.URL+"/admin/users?q=user&segment=dormant&plan=free&sort=handle&dir=desc&page=2", adminCookie)
	prev := `href="/admin/users?dir=desc&amp;plan=free&amp;q=user&amp;segment=dormant&amp;sort=handle"`
	if !strings.Contains(html, prev) {
		t.Fatalf("pager prev link %s missing; body=%s", prev, html)
	}
}

func TestAdminListsScriptServed(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	resp, err := http.Get(hs.URL + "/static/admin-lists.js")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "data-admin-row-link") {
		t.Fatalf("admin-lists.js status = %d; body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
		t.Errorf("content type = %q", ct)
	}
}
