package server_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// fakeAdminRepos is the provider fixture for the repos pages:
//
//	acme/api    org, private, 5 MiB, 3 open (1 needs rebase), mirror failing
//	bob/site    user, public, 1 MiB, no open reviews, synced 2 min ago
//	bob/notes   user, private, 10 MiB, review scan failed, mirror off
func fakeAdminRepos(o *server.Options) {
	synced := time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339)
	o.AdminRepoListings = func(ctx context.Context) ([]adminstate.RepoListing, error) {
		return []adminstate.RepoListing{
			{
				RepoSummary:   adminstate.RepoSummary{Namespace: "acme", Name: "api", Owner: "alice", Visibility: "private", Collaborators: 2, GHMirror: "error", CreatedAt: "2026-06-10T00:00:00Z"},
				MirrorEnabled: true, LastMirrorAt: "2026-07-01T10:00:00Z",
				LastMirrorErr: "push rejected: protected branch hook declined the update to main\nremote: details follow",
				DiskBytes:     5 << 20, OpenReviews: 3, NeedsRebase: 1, ReviewsKnown: true,
			},
			{
				RepoSummary: adminstate.RepoSummary{Namespace: "bob", Name: "notes", Owner: "bob", Visibility: "private", GHMirror: "off", CreatedAt: "2026-06-11T00:00:00Z"},
				DiskBytes:   10 << 20,
			},
			{
				RepoSummary:   adminstate.RepoSummary{Namespace: "bob", Name: "site", Owner: "bob", Visibility: "public", GHMirror: "ok", CreatedAt: "2026-06-12T00:00:00Z"},
				MirrorEnabled: true, LastMirrorAt: synced,
				DiskBytes: 1 << 20, ReviewsKnown: true,
			},
		}, nil
	}
	o.AdminNamespaces = func(ctx context.Context) (map[string]adminstate.NamespaceFacts, error) {
		return map[string]adminstate.NamespaceFacts{
			"acme": {Tier: "pro", Repos: 1, Org: true},
			"bob":  {Tier: "free", Repos: 2},
		}, nil
	}
	o.AdminRepoDetail = func(ctx context.Context, ns, name string) (*adminstate.RepoReport, error) {
		if ns != "acme" || name != "api" {
			return nil, adminstate.ErrRepoNotFound
		}
		return &adminstate.RepoReport{
			RepoSummary: adminstate.RepoSummary{
				Namespace: "acme", Name: "api", Owner: "alice",
				Visibility: "private", DefaultBranch: "main",
				Collaborators: 2, GHMirror: "error", CreatedAt: "2026-06-10T00:00:00Z",
			},
			CollaboratorList: []adminstate.Collaborator{
				{Handle: "alice", Role: "owner"},
				{Handle: "bob", Role: "write"},
			},
			Reviews: adminstate.ReviewStats{
				Open: 2, Landed: 5, Abandoned: 1,
				OpenList: []adminstate.ReviewLine{
					{ReviewID: "R12", Title: "api: rate limiter", Author: "bob", Branch: "rate-limit", NeedsRebase: true},
					{ReviewID: "R13", Title: "api: pagination", Author: "alice", Branch: "pages"},
				},
			},
			GitHub: adminstate.GitHubInfo{
				MirrorEnabled: true, Slug: "acme/api",
				LastMirrorAt:  "2026-07-01T10:00:00Z",
				LastMirrorErr: "push rejected", OpenIssueCount: 4,
			},
			DiskBytes: 4 * 1024 * 1024,
		}, nil
	}
}

func TestAdminReposPagesRequireAdmin(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminRepos)
	_, memberCookie := seedFeedbackUser(t, opts)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	for _, path := range []string{"/admin/repos", "/admin/repos/acme/api"} {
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

func TestAdminReposListRenders(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminRepos)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	html := adminGetHTML(t, hs.URL+"/admin/repos", adminCookie)
	for _, want := range []string{
		`href="/admin/repos/acme/api"`, `aria-label="Private"`, `aria-label="Public"`,
		`href="/admin/users/bob"`, `href="/admin/repos?q=acme%2F"`, ">Org<", ">User<",
		"(1 need rebase)", `data-admin-mirror="fail"`, "failing: push rejected: protected branch hook dec...",
		`title="push rejected: protected branch hook declined the update to main`,
		"synced 2m ago", `data-admin-mirror="off"`,
		"10.0 MiB", "5.0 MiB", "1.0 MiB",
		"Jun 10, 2026", "Showing 1 to 3 of 3",
		`placeholder="Repo or owner"`, "/static/admin-lists.js",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("repos list missing %q; body=%s", want, html)
		}
	}
	// Default order is biggest on disk first.
	if got, want := strings.Join(adminRowOrder(html, "data-admin-repo"), ","), "bob/notes,acme/api,bob/site"; got != want {
		t.Fatalf("default order = %s; want %s", got, want)
	}
	// The failing mirror flags its row, and only its row.
	doc := htmltest.Parse(t, html)
	doc.Assert(`tr[data-admin-repo="acme/api"][data-admin-alert]`, `#repos [data-admin-filter]`)
	if n := doc.Count(`#repos [data-admin-segment]`); n != 6 {
		t.Fatalf("segments = %d; want 6", n)
	}
	// The totals ride in the section head's aside.
	var aside []string
	for _, n := range doc.All(`#repos [data-admin-page-meta]`) {
		aside = append(aside, n.Text())
	}
	if got, want := strings.Join(aside, "|"), "3 repos|16.0 MiB on disk|2 mirrored to GitHub|measured just now"; got != want {
		t.Fatalf("section aside = %q; want %q", got, want)
	}
	if n := doc.Count(`tr[data-admin-alert]`); n != 1 {
		t.Fatalf("flagged rows = %d; want 1 (the failing mirror)", n)
	}
}

func TestAdminReposSegments(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminRepos)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	counts := map[string]string{"all": "3", "private": "2", "public": "1", "mirrored": "2", "failing": "1", "rebase": "1"}
	for _, tc := range []struct {
		segment string
		rows    string
	}{
		{"all", "bob/notes,acme/api,bob/site"},
		{"private", "bob/notes,acme/api"},
		{"public", "bob/site"},
		{"mirrored", "acme/api,bob/site"},
		{"failing", "acme/api"},
		{"rebase", "acme/api"},
	} {
		t.Run(tc.segment, func(t *testing.T) {
			html := adminGetHTML(t, hs.URL+"/admin/repos?segment="+tc.segment, adminCookie)
			if got := strings.Join(adminRowOrder(html, "data-admin-repo"), ","); got != tc.rows {
				t.Fatalf("rows = %s; want %s", got, tc.rows)
			}
			for key, n := range counts {
				tile := adminSegmentTile(t, html, key)
				if !strings.Contains(tile, ">"+n+"<") {
					t.Errorf("%s tile count: want %s in %s", key, n, tile)
				}
				if selected := strings.Contains(tile, `aria-current="page"`); selected != (key == tc.segment) {
					t.Errorf("%s tile selected = %v with segment %s", key, selected, tc.segment)
				}
			}
			// The segments that need a look carry a dot while they hold a
			// repo; the rest carry none.
			for key, dot := range map[string]string{"failing": "bg-console-del", "rebase": "bg-console-amber", "mirrored": "", "all": ""} {
				tile := adminSegmentTile(t, html, key)
				if got := strings.Contains(tile, "rounded-full"); got != (dot != "") || dot != "" && !strings.Contains(tile, dot) {
					t.Errorf("%s segment dot: want %q in %s", key, dot, tile)
				}
			}
		})
	}
}

func TestAdminReposFilters(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminRepos)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	for _, tc := range []struct{ query, rows string }{
		{"?visibility=public", "bob/site"},
		{"?visibility=private&segment=mirrored", "acme/api"},
		{"?visibility=bogus", "bob/notes,acme/api,bob/site"},
		{"?q=NOTES", "bob/notes"},
		{"?q=acme/", "acme/api"},
		{"?q=alice", "acme/api"}, // the owner handle matches too
		{"?q=bob&segment=public", "bob/site"},
	} {
		html := adminGetHTML(t, hs.URL+"/admin/repos"+tc.query, adminCookie)
		if got := strings.Join(adminRowOrder(html, "data-admin-repo"), ","); got != tc.rows {
			t.Errorf("%s rows = %s; want %s", tc.query, got, tc.rows)
		}
	}
	html := adminGetHTML(t, hs.URL+"/admin/repos?q=nosuch", adminCookie)
	if !strings.Contains(html, "No matching repos.") || !strings.Contains(html, ">3 repos<") {
		t.Fatalf("empty filter state missing; body=%s", html)
	}
}

func TestAdminReposSort(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminRepos)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	for _, tc := range []struct{ query, rows string }{
		{"", "bob/notes,acme/api,bob/site"},
		{"?sort=disk&dir=asc", "bob/site,acme/api,bob/notes"},
		{"?sort=name", "acme/api,bob/notes,bob/site"},
		{"?sort=reviews", "acme/api,bob/notes,bob/site"},
		{"?sort=created", "bob/site,bob/notes,acme/api"},
	} {
		html := adminGetHTML(t, hs.URL+"/admin/repos"+tc.query, adminCookie)
		if got := strings.Join(adminRowOrder(html, "data-admin-repo"), ","); got != tc.rows {
			t.Errorf("%q rows = %s; want %s", tc.query, got, tc.rows)
		}
	}
}

func TestAdminRepoDetailRendersReport(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminRepos)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	html := adminGetHTML(t, hs.URL+"/admin/repos/acme/api", adminCookie)
	doc := htmltest.Parse(t, html)
	doc.Assert(
		`[data-admin-detail-head] a[href="/admin/repos"]`,
		`[data-admin-detail-head] [data-admin-chip="private"]`,
		`#repository [data-admin-repo-fact="owner"] a[href="/admin/users/alice"]`,
		`#github [data-admin-repo-fact="mirror"] [data-admin-mirror="fail"] svg`,
		`#github [data-admin-repo-fact="mirror-error"]`,
		`#collaborators tr[data-admin-collaborator="bob"] a[href="/admin/users/bob"]`,
		`#open-reviews tr[data-admin-open-review="R12"] [data-admin-needs-rebase] svg`,
	)
	if n := doc.Count(`tr[data-admin-open-review="R13"] [data-admin-needs-rebase]`); n != 0 {
		t.Fatal("R13 is marked as needing a rebase")
	}
	doc.AssertText(`[data-admin-detail-sub]`, "created Jun 10, 2026 · 4.0 MiB on disk")
	doc.AssertText(`[data-admin-repo-fact="branch"] [data-admin-row-sub]`, "main")
	doc.AssertText(`[data-admin-repo-fact="reviews"] [data-admin-row-sub]`, "2 open, 5 landed, 1 abandoned")
	doc.AssertText(`[data-admin-repo-fact="mirror"] [data-admin-row-sub]`, "acme/api")
	doc.AssertText(`[data-admin-repo-fact="issues"]`, "Open issues 4")
	for _, want := range []string{
		"Admin: Repo: acme/api", ">owner<", ">write<", "api: rate limiter", "api: pagination",
		"push rejected", `title="2026-07-01`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("repo detail missing %q; body=%s", want, html)
		}
	}
	// Without a registry row, the storage view or a CI service, those
	// rows are left out.
	for _, fact := range []string{"policy", "ci", "storage"} {
		if n := doc.Count(`[data-admin-repo-fact="` + fact + `"]`); n != 0 {
			t.Errorf("the %s row shows with nothing to read", fact)
		}
	}
}

// The repo page reads the landing policy, the CI connector and the
// storage's word on the repo: a broken connector and a mismatched repo
// carry their marks.
func TestAdminRepoDetailPolicyCIAndStorage(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ci := &fakeBuilders{list: []server.Builder{{Name: "bk", Kind: "buildkite", Label: "Buildkite", Broken: true}}}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		fakeAdminRepos(o)
		o.Builders = ci
		o.AdminStorageExplain = func(_ context.Context, ns, name string, verbose bool) (*gitserver.StorageExplain, error) {
			if verbose {
				return nil, fmt.Errorf("the repo page asked for the verbose explanation")
			}
			return &gitserver.StorageExplain{Mode: "core", Ready: true, Stored: true,
				Status: gitserver.StorageRepo{Repo: gitserver.RepoIDFor("01A", ns, name), State: gitserver.StorageMismatched},
				Checks: gitserver.StorageCheckRecord{HasPassed: true, PassedAt: now.Add(-2 * time.Minute)},
			}, nil
		}
	})
	testutil.MustRegisterRepo(t, opts, "acme", "api", "")
	_, adminCookie := seedFeedbackAdmin(t, opts)

	doc := htmltest.Parse(t, adminGetHTML(t, hs.URL+"/admin/repos/acme/api", adminCookie))
	doc.AssertText(`[data-admin-repo-fact="policy"] [data-admin-row-sub]`, "Defaults")
	doc.AssertText(`[data-admin-repo-fact="ci"] [data-admin-row-sub]`, "bk broken")
	doc.AssertText(`[data-admin-repo-fact="storage"] [data-admin-row-sub]`, "checked 2m ago, no full check yet")
	doc.Assert(
		`[data-admin-repo-fact="ci"] [data-tone="red"]`,
		`[data-admin-repo-fact="storage"] [data-admin-storage-state="mismatched"] svg`,
		`[data-admin-repo-fact="storage"] a[href="/admin/storage/acme/api"]`,
	)
	if n := doc.Count(`[data-admin-repo-fact="policy"] [data-tone]`); n != 0 {
		t.Fatal("a default policy carries a dot")
	}
}

// A storage that cannot answer leaves the row up with no state, saying so.
func TestAdminRepoDetailStorageNoAnswer(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		fakeAdminRepos(o)
		o.AdminStorageExplain = func(context.Context, string, string, bool) (*gitserver.StorageExplain, error) {
			return nil, fmt.Errorf("%w: explain stopped after 30s", gitserver.ErrStorageTimedOut)
		}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)

	doc := htmltest.Parse(t, adminGetHTML(t, hs.URL+"/admin/repos/acme/api", adminCookie))
	doc.AssertText(`[data-admin-repo-fact="storage"] [data-admin-row-sub]`, "The storage did not answer")
	if n := doc.Count(`[data-admin-repo-fact="storage"] [data-admin-storage-state]`); n != 0 {
		t.Fatal("a storage that did not answer shows a state")
	}
}

func TestAdminRepoDetailUnknownRepo404s(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminRepos)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	resp := getWithCookie(t, hs.URL+"/admin/repos/acme/missing", adminCookie)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown repo status = %d; want 404", resp.StatusCode)
	}
}

// TestAdminReposPagesWithoutProviders pins the nil-provider posture: both
// pages render the unavailable empty state rather than crashing.
func TestAdminReposPagesWithoutProviders(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	for _, path := range []string{"/admin/repos", "/admin/repos/any/thing"} {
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

// fakeManyAdminRepos wires 55 repos, repoNN at NN KiB, so the 50-row page
// cut is observable.
func fakeManyAdminRepos(o *server.Options) {
	o.AdminRepoListings = func(ctx context.Context) ([]adminstate.RepoListing, error) {
		repos := make([]adminstate.RepoListing, 0, 55)
		for i := 0; i < 55; i++ {
			repos = append(repos, adminstate.RepoListing{
				RepoSummary: adminstate.RepoSummary{
					Namespace:  "acme",
					Name:       fmt.Sprintf("repo%02d", i),
					Owner:      "alice",
					Visibility: "private",
					GHMirror:   "off",
					CreatedAt:  "2026-06-10T00:00:00Z",
				},
				DiskBytes: int64(i) << 10,
			})
		}
		return repos, nil
	}
}

func TestAdminReposListPaginates(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeManyAdminRepos)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	// Page 1 by name: 50 rows, the full count, a next link, no prev link.
	html := adminGetHTML(t, hs.URL+"/admin/repos?sort=name", adminCookie)
	if got := strings.Count(html, "data-admin-repo="); got != 50 {
		t.Fatalf("page 1 rows = %d; want 50; body=%s", got, html)
	}
	for _, want := range []string{"55 repos", "page 1 of 2", "Showing 1 to 50 of 55", `href="/admin/repos?page=2&amp;sort=name"`} {
		if !strings.Contains(html, want) {
			t.Fatalf("page 1 missing %q; body=%s", want, html)
		}
	}
	if strings.Contains(html, `data-admin-page="prev"`) {
		t.Fatalf("page 1 has a prev link; body=%s", html)
	}

	// Page 2: the remaining 5 with a prev link back to page 1.
	html = adminGetHTML(t, hs.URL+"/admin/repos?sort=name&page=2", adminCookie)
	if got := strings.Count(html, "data-admin-repo="); got != 5 {
		t.Fatalf("page 2 rows = %d; want 5; body=%s", got, html)
	}
	for _, want := range []string{"page 2 of 2", "Showing 51 to 55 of 55", `href="/admin/repos?sort=name"`, `data-admin-repo="acme/repo54"`} {
		if !strings.Contains(html, want) {
			t.Fatalf("page 2 missing %q; body=%s", want, html)
		}
	}
	if strings.Contains(html, `data-admin-page="next"`) {
		t.Fatalf("page 2 has a next link; body=%s", html)
	}

	// Out-of-range pages clamp; filters and sort ride along in the pager.
	html = adminGetHTML(t, hs.URL+"/admin/repos?page=7&q=repo&visibility=private&segment=private&sort=disk&dir=asc", adminCookie)
	for _, want := range []string{
		"page 2 of 2",
		`href="/admin/repos?dir=asc&amp;q=repo&amp;segment=private&amp;sort=disk&amp;visibility=private"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("clamped page missing %q; body=%s", want, html)
		}
	}
}

// adminRegisterRepos registers acme/api, bob/notes and bob/site, the
// fixture's repos, so the rail's count matches the listing.
func adminRegisterRepos(t *testing.T, opts server.Options) {
	t.Helper()
	for _, r := range [][2]string{{"acme", "api"}, {"bob", "notes"}, {"bob", "site"}} {
		if err := opts.Repos.Create(context.Background(), registry.Repo{
			ID: repotest.ID(r[0], r[1]), Namespace: r[0], Name: r[1], OwnerULID: "01JOWNER",
			CreatedAt: "2026-06-10T00:00:00Z", Visibility: registry.VisibilityPrivate,
		}); err != nil {
			t.Fatalf("Repos.Create %s/%s: %v", r[0], r[1], err)
		}
	}
}

// The rail's Repos line reads the repos page's cached listing and never
// measures it: a plain count while the listing is cold, then the failing
// mirrors in red once the repos page has measured.
func TestAdminRailReposFailingMirrors(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminRepos)
	adminRegisterRepos(t, opts)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	doc := adminOverviewDoc(t, hs.URL, adminCookie)
	if got := adminRailStatus(doc, "repos"); got != "mirrors not checked" {
		t.Fatalf("cold rail Repos = %q; want mirrors not checked", got)
	}
	if got := adminRailCount(doc, "repos"); got != "3" {
		t.Fatalf("cold rail Repos count = %q; want 3", got)
	}
	doc.AssertNone(`[data-settings-rail-item="repos"] [data-tone="red"]`)

	adminGetHTML(t, hs.URL+"/admin/repos", adminCookie)
	doc = adminOverviewDoc(t, hs.URL, adminCookie)
	if got := adminRailStatus(doc, "repos"); got != "1 mirror failing" {
		t.Fatalf("rail Repos = %q; want 1 mirror failing", got)
	}
	doc.AssertText(`[data-settings-rail-item="repos"] [data-settings-rail-text] .font-console-mono`, "1")
	doc.Assert(`[data-settings-rail-item="repos"] [data-tone="red"]`)
}

// With every mirror healthy the line says so, with no dot.
func TestAdminRailReposNoneFailing(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		fakeAdminRepos(o)
		inner := o.AdminRepoListings
		o.AdminRepoListings = func(ctx context.Context) ([]adminstate.RepoListing, error) {
			rows, err := inner(ctx)
			for i := range rows {
				rows[i].LastMirrorErr = ""
			}
			return rows, err
		}
	})
	adminRegisterRepos(t, opts)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	adminGetHTML(t, hs.URL+"/admin/repos", adminCookie)
	doc := adminOverviewDoc(t, hs.URL, adminCookie)
	if got := adminRailStatus(doc, "repos"); got != "none failing" {
		t.Fatalf("rail Repos = %q; want none failing", got)
	}
	if got := adminRailCount(doc, "repos"); got != "3" {
		t.Fatalf("rail Repos count = %q; want 3", got)
	}
	doc.AssertNone(`[data-settings-rail-item="repos"] [data-tone="red"]`)
}

// An archived repo pushes nothing to GitHub, so a mirror error left from
// before the archive reads as paused: grey in the table, out of the failing
// segment and the rail's count, and the detail page drops the error row.
func TestAdminReposArchivedMirrorPaused(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		fakeAdminRepos(o)
		listings, detail := o.AdminRepoListings, o.AdminRepoDetail
		o.AdminRepoListings = func(ctx context.Context) ([]adminstate.RepoListing, error) {
			rows, err := listings(ctx)
			for i := range rows {
				rows[i].Archived = rows[i].Name == "api"
			}
			return rows, err
		}
		o.AdminRepoDetail = func(ctx context.Context, ns, name string) (*adminstate.RepoReport, error) {
			rep, err := detail(ctx, ns, name)
			if rep != nil {
				rep.Archived = true
			}
			return rep, err
		}
	})
	adminRegisterRepos(t, opts)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	doc := htmltest.Parse(t, adminGetHTML(t, hs.URL+"/admin/repos", adminCookie))
	doc.AssertText(`tr[data-admin-repo="acme/api"] td[data-admin-mirror="paused"]`, "paused")
	doc.AssertNone(`tr[data-admin-repo="acme/api"][data-admin-alert]`)

	doc = htmltest.Parse(t, adminGetHTML(t, hs.URL+"/admin/repos?segment=failing", adminCookie))
	doc.AssertNone(`tr[data-admin-repo="acme/api"]`)

	if got := adminRailStatus(adminOverviewDoc(t, hs.URL, adminCookie), "repos"); got != "none failing" {
		t.Fatalf("rail Repos = %q; want none failing", got)
	}

	doc = htmltest.Parse(t, adminGetHTML(t, hs.URL+"/admin/repos/acme/api", adminCookie))
	doc.AssertText(`#github [data-admin-repo-fact="mirror"] [data-admin-mirror="paused"]`, "Paused")
	doc.AssertNone(`#github [data-admin-repo-fact="mirror-error"]`)
}
