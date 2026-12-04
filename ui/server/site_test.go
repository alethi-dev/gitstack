package server_test

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/changelog"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/views"
)

// siteGet fetches a site page, signed in when sid is set, and returns the
// response with its body read.
func siteGet(t *testing.T, url, sid string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if sid != "" {
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

// TestChangelogPage renders every entry newest first in day cards with
// their tags, gs version, link, and anchors, the Docs card with Changelog
// current, the days list, and the page's SEO tags and RSS link.
func TestChangelogPage(t *testing.T) {
	t.Parallel()
	base, _, _ := changelogFixture(t, "2026-05-22T00:00:00Z", "")
	resp, body := siteGet(t, base+"/changelog", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d:\n%s", resp.StatusCode, body)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "private, no-cache" {
		t.Errorf("Cache-Control = %q; want private, no-cache (the page carries the viewer's theme and session)", cc)
	}
	doc := htmltest.Parse(t, body)
	doc.AssertText("title", "Changelog | GitStack")
	doc.Assert(
		`link[rel="canonical"][href="https://gitstack.sh/changelog"]`,
		`meta[property="og:url"][content="https://gitstack.sh/changelog"]`,
		`meta[property="og:type"][content="website"]`,
		`meta[name="twitter:card"][content="summary_large_image"]`,
		`link[rel="alternate"][type="application/rss+xml"][href="https://gitstack.sh/changelog.xml"]`,
		`body.site-page[hx-boost="true"]`,
		// The changelog lives under Docs.
		`.site-nav-section.is-active[href="/docs/getting-started"]`,
		`[data-site-session][href="/login?next=%2Fchangelog"]`,
		`.rd-crumb a.rd-crumb-link[href="/docs/getting-started"]`,
		`[data-changelog-filter="all"][aria-checked="true"]`,
		`.rd-actions a[href="/changelog.xml"][hx-boost="false"]`,
		`.rd-side-l a.rd-row.is-active[aria-current="page"][href="/changelog"]`,
		`script[src^="/static/changelog.js?v="]`,
	)
	doc.AssertText("h1.rd-crumb-leaf", "changelog")
	doc.AssertNone(`meta[name="csrf-token"]`, `script[src^="/static/shell.js"]`, `[data-site-reader]`)

	var slugs []string
	for _, a := range doc.All("[data-changelog-day] > article") {
		slugs = append(slugs, a.Attr("data-slug"))
	}
	if got, want := strings.Join(slugs, ","), "stack-bases,sync-fix,top-bar"; got != want {
		t.Fatalf("entries = %s; want %s", got, want)
	}
	top := doc.One("article#stack-bases")
	top.AssertText(".rd-chip.is-blue", "Web")
	top.AssertText(".rd-chip.is-amber", "CLI 0.7.0")
	top.AssertText(".rd-ent-title a[href='#stack-bases']", "Stacks can land into any branch")
	top.Assert(`.rd-anchor#gs-0\.7\.0`, `a.rd-ent-link[href="/docs/reviews"]`)
	// No body: the summary stands in.
	top.AssertText(".rd-ent-summary", "Start a stack on a release branch.")
	fix := doc.One("article#sync-fix")
	fix.Assert(`.rd-anchor#gs-0\.7\.1`)
	fix.AssertNone(`.rd-chip.is-blue`)
	doc.One("article#top-bar").AssertNone(`.rd-chip.is-amber`, `.rd-anchor`)

	// The day card names its date, the releases it shipped and its count.
	var days []string
	for _, d := range doc.All("[data-changelog-day]") {
		days = append(days, d.Attr("id"))
	}
	if len(days) == 0 {
		t.Fatal("no day cards")
	}
	first := doc.One("section#" + days[0])
	first.AssertText(".rd-day-date time", "Oct 1, 2026")
	if n := doc.Count(`.rd-side-r [data-changelog-toc]`); n != len(days) {
		t.Errorf("%d days listed on the right; want %d", n, len(days))
	}
}

// Entries group into one card per day, newest first; a day names the gs
// releases whose newest entry it holds, and the days list shows that
// release or a Web chip.
func TestChangelogPage_Days(t *testing.T) {
	t.Parallel()
	day := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 0, 0, 0, 0, time.UTC) }
	entries := []changelog.Entry{
		{Slug: "new", Title: "New", Date: day(10, 1), Summary: "s", Surface: changelog.SurfaceWeb},
		{Slug: "cli-b", Title: "CLI B", Date: day(10, 1), Summary: "s", Surface: changelog.SurfaceCLI, GSVersion: "0.5.0"},
		{Slug: "cli-a", Title: "CLI A", Date: day(9, 30), Summary: "s", Surface: changelog.SurfaceCLI, GSVersion: "0.5.0"},
		{Slug: "web", Title: "Web", Date: day(9, 29), Summary: "s", Surface: changelog.SurfaceWeb},
	}
	_, hs, _ := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.Changelog = entries
	})
	_, body := siteGet(t, hs.URL+"/changelog", "")
	doc := htmltest.Parse(t, body)
	doc.Assert(
		`section#day-2026-10-01 article#new`,
		`section#day-2026-10-01 article#cli-b .rd-anchor#gs-0\.5\.0`,
		`section#day-2026-09-30 article#cli-a`,
		`section#day-2026-09-29 article#web`,
		`.rd-side-r a[href="#day-2026-09-29"] .rd-chip.is-blue`,
	)
	doc.AssertNone(`article#cli-a .rd-anchor`, `section#day-2026-09-30 .rd-card-head .rd-chip`)
	doc.One("section#day-2026-10-01").AssertText(".rd-card-head .rd-chip.is-amber", "gs 0.5.0")
	doc.One("section#day-2026-10-01").AssertText("[data-changelog-count]", "2 changes")
	doc.One("section#day-2026-09-30").AssertText("[data-changelog-count]", "1 change")
	doc.One(`.rd-side-r a[href="#day-2026-10-01"]`).AssertText(".rd-chip.is-amber", "gs 0.5.0")
}

// Entry bodies render through the site markdown pipeline: highlighted code
// in a copy frame, ids on h2 and h3.
func TestChangelogPage_RendersBodies(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.Changelog = []changelog.Entry{{
			Slug: "x", Title: "X", Date: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Summary: "s",
			Surface: changelog.SurfaceWeb, Body: "Run it:\n\n```bash\ngs push\n```\n\n## How it works\n\n## Y\n",
			Link: "/docs/reviews#gs-review-rebase", LinkLabel: "Docs",
		}, {
			Slug: "y", Title: "Y", Date: time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC), Summary: "s",
			Surface: changelog.SurfaceWeb, Body: "## How it works\n", Link: "/changelog#x", LinkLabel: "Here",
		}}
	})
	_, body := siteGet(t, hs.URL+"/changelog", "")
	doc := htmltest.Parse(t, body)
	doc.Assert(
		`article#x .site-prose .site-code .site-code-lang`,
		`article#x .site-code [data-site-copy]`,
		`article#x .site-code pre.chroma`,
		`article#x h2#how-it-works a.site-heading-anchor[href="#how-it-works"]`,
		// Heading ids are unique across the page: not the other entry's
		// slug, not another entry's heading.
		`article#x h2#y-2`,
		`article#y h2#how-it-works-2`,
		// Docs and changelog links are site pages: they stay boosted.
		`article#x a.rd-ent-link[href="/docs/reviews#gs-review-rebase"]:not([hx-boost])`,
		`article#y a.rd-ent-link:not([hx-boost])`,
	)
	doc.AssertNone(`article#x .rd-ent-summary`)
}

// The feed keeps the shape the marketing build emitted, item ids included,
// so readers do not see old entries as new.
func TestChangelogFeed(t *testing.T) {
	t.Parallel()
	base, _, _ := changelogFixture(t, "2026-05-22T00:00:00Z", "")
	resp, body := siteGet(t, base+"/changelog.xml", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/rss+xml; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "public, max-age=3600" {
		t.Errorf("Cache-Control = %q", cc)
	}
	want := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom">
  <channel>
    <title>GitStack Changelog</title>
    <link>https://gitstack.sh/changelog</link>
    <description>What's new in GitStack. The web app updates continuously; the gs CLI ships as numbered releases.</description>
    <language>en-us</language>
    <atom:link href="https://gitstack.sh/changelog.xml" rel="self" type="application/rss+xml" />
    <lastBuildDate>Thu, 01 Oct 2026 00:00:00 GMT</lastBuildDate>
    <item>
      <title>Stacks can land into any branch (gs 0.7.0)</title>
      <link>https://gitstack.sh/changelog#stack-bases</link>
      <guid isPermaLink="true">https://gitstack.sh/changelog#stack-bases</guid>
      <description>Start a stack on a release branch.</description>
      <pubDate>Thu, 01 Oct 2026 00:00:00 GMT</pubDate>
      <category>web, cli</category>
    </item>
    <item>
      <title>Retargeted stacks sync cleanly (gs 0.7.1)</title>
      <link>https://gitstack.sh/changelog#sync-fix</link>
      <guid isPermaLink="true">https://gitstack.sh/changelog#sync-fix</guid>
      <description>gs sync adopts a retargeted stack.</description>
      <pubDate>Wed, 30 Sep 2026 00:00:00 GMT</pubDate>
      <category>cli</category>
    </item>
    <item>
      <title>A new top bar</title>
      <link>https://gitstack.sh/changelog#top-bar</link>
      <guid isPermaLink="true">https://gitstack.sh/changelog#top-bar</guid>
      <description>Search from any page.</description>
      <pubDate>Fri, 18 Sep 2026 00:00:00 GMT</pubDate>
      <category>web</category>
    </item>
  </channel>
</rss>
`
	if body != want {
		t.Errorf("feed:\n%s\nwant:\n%s", body, want)
	}
}

// Each legal page renders on the site shell with its own title, canonical
// URL, and text, and swaps Sign in for the Console link when signed in.
func TestLegalPages(t *testing.T) {
	t.Parallel()
	base, sid, _ := changelogFixture(t, "2026-05-22T00:00:00Z", "")
	for path, title := range map[string]string{
		"/terms":           "Terms of Service",
		"/terms/changelog": "Terms Changelog",
		"/privacy":         "Privacy Policy",
		"/dmca":            "DMCA Policy",
	} {
		resp, body := siteGet(t, base+path, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status %d", path, resp.StatusCode)
		}
		if cc := resp.Header.Get("Cache-Control"); cc != "private, no-cache" {
			t.Errorf("%s Cache-Control = %q", path, cc)
		}
		doc := htmltest.Parse(t, body)
		doc.AssertText("title", title+" | GitStack")
		doc.AssertText(".legal-doc h1", title)
		doc.Assert(
			`link[rel="canonical"][href="https://gitstack.sh`+path+`"]`,
			`meta[name="robots"][content="index, follow"]`,
			`[data-site-session][href="/login?next=`+url.QueryEscape(path)+`"]`,
			`.site-footer a[href="/dmca"]`,
			`[data-widget="site-search"]`,
		)
		doc.AssertNone(`.site-nav-section.is-active`)

		_, body = siteGet(t, base+path, sid)
		htmltest.Parse(t, body).AssertText(`[data-site-session][href="/alice"]`, "Console")
	}
	// Only the listed paths: a legal subpath that isn't one is not served.
	if _, body := siteGet(t, base+"/terms/nope", ""); strings.Contains(body, "legal-doc") {
		t.Errorf("/terms/nope rendered a legal page")
	}
}

// TestShortLink forwards /go/<code> to its tagged page with a 302, and an
// unknown code to the homepage.
func TestShortLink(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, tc := range []struct{ path, want string }{
		{"/go/r7ps", "/docs?utm_source=x&utm_medium=social&utm_campaign=rubber-stamp&utm_content=20261006-1"},
		{"/go/nope", "/"},
	} {
		resp, err := client.Get(hs.URL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != tc.want {
			t.Errorf("GET %s = %d %q; want 302 %q", tc.path, resp.StatusCode, resp.Header.Get("Location"), tc.want)
		}
	}
}

// Ahrefs Web Analytics loads on the public site pages only when a key is
// configured; without one no third-party script ships.
func TestSiteAhrefsAnalytics(t *testing.T) {
	t.Parallel()
	const key = "E17Zoy8Xa8sW6UaQOQ4rjA"
	script := `script[src="` + views.AhrefsOrigin + `/analytics.js"]`
	_, hs, _ := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) { o.AhrefsAnalyticsKey = key })
	for _, path := range []string{"/", "/blog", "/docs/getting-started", "/terms"} {
		resp, body := siteGet(t, hs.URL+path, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status %d", path, resp.StatusCode)
		}
		htmltest.Parse(t, body).Assert(script + `[data-key="` + key + `"][async]`)
	}

	_, plain, _ := testutil.NewTestServer(t)
	_, body := siteGet(t, plain.URL+"/", "")
	htmltest.Parse(t, body).AssertNone(script)
}
