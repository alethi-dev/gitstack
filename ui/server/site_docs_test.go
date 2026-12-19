package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/marketing"
	"github.com/alethi-dev/gitstack/ui"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// TestDocsPage renders a docs page in the reader frame: its head tags and
// structured data, the crumb, the Docs card with the page marked, the
// article card, "On this page", Next, prev / next, and the search island.
func TestDocsPage(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	resp, body := siteGet(t, hs.URL+"/docs/reviews", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d:\n%s", resp.StatusCode, body)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "private, no-cache" {
		t.Errorf("Cache-Control = %q", cc)
	}
	doc := htmltest.Parse(t, body)
	doc.AssertText("title", "Reviews | GitStack Docs")
	doc.Assert(
		`link[rel="canonical"][href="https://gitstack.sh/docs/reviews"]`,
		`meta[property="og:title"][content="Reviews"]`,
		`meta[property="og:type"][content="article"]`,
		`meta[property="og:image"][content="https://gitstack.sh/og/docs/reviews.png"]`,
		`meta[property="article:section"][content="Reference"]`,
		`meta[property="article:author"][content="GitStack"]`,
		`meta[property="article:published_time"][content="2026-07-17"]`,
		`meta[property="article:tag"][content="autostack"], meta[property="article:tag"][content="reviews"]`,
		`.site-nav-section.is-active[href="/docs/getting-started"]`,
		`[data-site-search-open]`,
		`[data-site-focus-toggle].sd-focus-btn:not([disabled])`,
		`.rd-crumb a.rd-crumb-link[href="/docs/getting-started"]`,
		`.rd-crumb a.rd-crumb-link[href="/docs/cli-conventions"]`,
		`.rd-actions [data-site-copy-md="/docs/reviews.md"]`,
		`[data-site-reader] .rd-side-l a.rd-row.is-active[aria-current="page"][href="/docs/reviews"]`,
		`.rd-side-l [data-site-copy-md="/docs/reference.md"]`,
		`.rd-side-l [data-site-copy-md="/docs/guides.md"]`,
		`.rd-side-l a.rd-row[href="/changelog"]:not(.is-active)`,
		`.rd-side-l [data-site-picker] [data-site-picker-toggle][aria-expanded="false"]`,
		`[data-site-article] .site-prose h1`,
		`[data-site-article] h2#gs-review-create`,
		`.rd-side-r [data-site-toc] a[data-site-toc-link="gs-review-create"][href="#gs-review-create"]`,
		`.rd-side-r a.rd-next[href="/docs/feedback-and-approvals"]`,
		`.rd-pn a.rd-pn-card:not(.is-next)[href="/docs/stacks-and-navigation"]`,
		`[data-site-reader] button.gs-btn.gs-btn-secondary.sd-exit-focus[data-site-focus-toggle]`,
		`.rd-pn a.rd-pn-card.is-next[href="/docs/feedback-and-approvals"]`,
		`.sd-slide [data-site-toc]`,
		`[data-widget="site-search"][data-widget-src]`,
		`script#props-site-search`,
		`script[type="module"][src^="/static/dist/"]`,
		`script[src^="/static/site-docs.js?v="]`,
	)
	doc.AssertText(".rd-crumb .rd-crumb-leaf", "Reviews")
	doc.AssertText(".rd-side-l .rd-card-head .rd-card-end", fmt.Sprintf("%d pages", len(marketing.Docs())))
	doc.AssertText(".rd-article .rd-file", "14-reviews.md")
	doc.AssertText(".rd-article .rd-card-end .rd-chip", "Reference")
	doc.AssertText(".rd-article .rd-date", "Jul 17, 2026")
	doc.AssertText(".rd-next .rd-card-end", "reference")
	doc.AssertNone(`[data-widget="site-minimap"]`)
	doc.Assert(`.rd-page + footer.site-footer`)

	var graph struct {
		Graph []map[string]any `json:"@graph"`
	}
	if err := json.Unmarshal([]byte(doc.One(`script[type="application/ld+json"]`).Text()), &graph); err != nil {
		t.Fatalf("JSON-LD: %v", err)
	}
	if len(graph.Graph) != 3 || graph.Graph[1]["@type"] != "TechArticle" || graph.Graph[1]["headline"] != "Reviews" {
		t.Errorf("JSON-LD graph = %+v", graph.Graph)
	}

	var props struct {
		IndexURL string `json:"indexURL"`
	}
	if err := json.Unmarshal([]byte(doc.One(`script#props-site-search`).Text()), &props); err != nil || !strings.HasPrefix(props.IndexURL, "/docs/search-index.json?v=") {
		t.Errorf("search props = %+v (%v)", props, err)
	}
}

// /docs opens the first page in reading order; unknown pages are the
// site's 404, never a redirect.
func TestDocsRoutes(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for path, want := range map[string]string{
		"/docs":  "/docs/getting-started",
		"/docs/": "/docs/getting-started",
		// Short links tag /docs with utm_*; losing them hides every campaign.
		"/docs?utm_source=x&utm_campaign=ai-volume": "/docs/getting-started?utm_source=x&utm_campaign=ai-volume",
	} {
		resp, err := client.Get(hs.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != want {
			t.Errorf("%s = %d %q; want a 302 to %s", path, resp.StatusCode, resp.Header.Get("Location"), want)
		}
	}
	// A known page with a trailing slash, which the React site served,
	// moves for good to its address without it; the query rides along.
	for path, want := range map[string]string{
		"/docs/getting-started/":      "/docs/getting-started",
		"/docs/reviews/?x=1":          "/docs/reviews?x=1",
		"/blog/introducing-gitstack/": "/blog/introducing-gitstack",
	} {
		resp, err := client.Get(hs.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != want {
			t.Errorf("%s = %d %q; want a 301 to %s", path, resp.StatusCode, resp.Header.Get("Location"), want)
		}
	}
	// A post's markdown, behind its copy button, starts with its source.
	if resp, body := siteGet(t, hs.URL+"/blog/introducing-gitstack.md", ""); resp.StatusCode != http.StatusOK ||
		!strings.HasPrefix(resp.Header.Get("Content-Type"), "text/markdown") ||
		!strings.HasPrefix(body, "<!-- source: https://gitstack.sh/blog/introducing-gitstack -->") {
		t.Errorf("/blog/introducing-gitstack.md = %d %q:\n%.200s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	// Raw markdown misses, in either section, are plain 404s.
	for _, path := range []string{"/docs/nope.md", "/blog/no-such-post.md"} {
		resp, body := siteGet(t, hs.URL+path, "")
		if resp.StatusCode != http.StatusNotFound || strings.Contains(body, "<html") {
			t.Errorf("%s = %d, want a plain 404:\n%.200s", path, resp.StatusCode, body)
		}
	}
	for path, back := range map[string]string{
		"/docs/no-such-page/": "/docs/getting-started",
		"/docs/no-such-page":  "/docs/getting-started",
		"/docs/a/b":           "/docs/getting-started",
		"/blog/no-such-post":  "/blog",
		"/blog/a/b":           "/blog",
	} {
		resp, body := siteGet(t, hs.URL+path, "")
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s status = %d; want 404", path, resp.StatusCode)
			continue
		}
		doc := htmltest.Parse(t, body)
		h1 := "There is no docs page here"
		if strings.HasPrefix(path, "/blog") {
			h1 = "There is no post here"
		}
		doc.AssertText("main.sd-notfound h1", h1)
		doc.AssertText("main.sd-notfound .sd-notfound-code", "404 · page not found")
		doc.Assert(`main.sd-notfound a[href="`+back+`"]`, `main.sd-notfound a[href="/"]`, `meta[name="robots"][content="noindex"]`)
	}
}

// The copy buttons' markdown: one doc with its source comment, or a whole
// section under one heading.
func TestDocsMarkdown(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	resp, body := siteGet(t, hs.URL+"/docs/reviews.md", "")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/markdown") {
		t.Fatalf("/docs/reviews.md = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.HasPrefix(body, "<!-- source: https://gitstack.sh/docs/reviews -->\n\n# Reviews\n") {
		t.Errorf("doc markdown starts %q", body[:min(80, len(body))])
	}
	_, section := siteGet(t, hs.URL+"/docs/reference.md", "")
	if !strings.HasPrefix(section, "# GitStack Reference\n\n<!-- source: https://gitstack.sh/docs/cli-conventions -->") ||
		!strings.Contains(section, "\n---\n\n<!-- source: https://gitstack.sh/docs/reference-syntax -->") ||
		strings.Contains(section, "source: https://gitstack.sh/docs/getting-started") {
		t.Errorf("section markdown = %q...", section[:min(200, len(section))])
	}
}

// The blog index lists posts newest first with the Tags card and advertises
// the feed; a post carries its byline, BlogPosting data with the author as
// a Person, the rail card's tabs and the minimap island.
func TestBlogPages(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	_, body := siteGet(t, hs.URL+"/blog", "")
	doc := htmltest.Parse(t, body)
	doc.AssertText("title", "GitStack Blog | Notes from the GitStack team")
	doc.Assert(
		`link[rel="alternate"][type="application/rss+xml"][href="https://gitstack.sh/blog/rss.xml"]`,
		`.site-nav-section.is-active[href="/blog"]`,
		`.rd-actions a[href="/blog/rss.xml"][hx-boost="false"]`,
		`.rd-side-l a.rd-row.is-active[href="/blog"]`,
		`.rd-side-l a.rd-row[href="/blog?tag=github"]`,
		`.rd-side-r .rd-about`,
	)
	// No article, so no Focus toggle, and no gap where it would be.
	doc.AssertNone(`[data-site-reader]`, `meta[name="robots"]`, `[data-site-focus-toggle]`)
	doc.AssertNone(`link[rel="preload"][href^="/static/fonts/InterTight"]`)
	doc.AssertText(".rd-crumb .rd-crumb-leaf", "blog")
	doc.AssertText(".rd-main h1.rd-card-title", "Posts")
	var hrefs []string
	for _, a := range doc.All("a.rd-post") {
		hrefs = append(hrefs, a.Attr("href"))
	}
	if got, want := strings.Join(hrefs, ","), "/blog/the-rest-of-us,/blog/gitstack-vs-github-stacked-pull-requests,/blog/one-page-three-speeds,/blog/the-constraint-you-forgot-you-agreed-to,/blog/introducing-gitstack"; got != want {
		t.Errorf("posts = %s; want %s", got, want)
	}
	// Every row carries its post's reading time under the date.
	if n := doc.Count("a.rd-post .rd-post-date .rd-post-read"); n != len(hrefs) {
		t.Errorf("%d reading times; want %d", n, len(hrefs))
	}
	for _, read := range doc.All("a.rd-post .rd-post-read") {
		if !regexp.MustCompile(`^\d+ min read$`).MatchString(read.Text()) {
			t.Errorf("reading time %q", read.Text())
		}
	}

	resp, body := siteGet(t, hs.URL+"/blog/introducing-gitstack", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	doc = htmltest.Parse(t, body)
	doc.AssertText("title", "Introducing GitStack | GitStack Blog")
	doc.Assert(
		`meta[property="article:author"][content="Joel Holsteen"]`,
		`meta[property="article:section"][content="Blog"]`,
		`link[rel="alternate"][type="application/rss+xml"]`,
		`.rd-crumb a.rd-crumb-link[href="/blog"]`,
		`.rd-side-l a.rd-row.is-active[href="/blog/introducing-gitstack"]`,
		`.rd-side-l a.rd-card-foot[href="/blog"]`,
		`.rd-side-r [data-blog-rail] #blog-rail-tab-toc[aria-selected="true"]`,
		`[data-blog-rail] [data-blog-rail-view="map"][hidden] [data-widget="site-minimap"]`,
		`.rd-article .rd-card-end a.rd-chip[href="/blog?tag=announcement"]`,
		// Older on the left, Newer on the right: the oldest post has no
		// older one.
		`.rd-pn a.rd-pn-card.is-next[href="/blog/the-constraint-you-forgot-you-agreed-to"]`,
		`.rd-pn > .rd-pn-spacer:first-child`,
		`link[rel="preload"][as="font"][href="`+ui.FontURL("InterTight-Bold.woff2")+`"]`,
	)
	doc.AssertText(".rd-pn .rd-pn-card.is-next .rd-pn-label", "Newer")
	// The email signup box sits right under the article: it posts the
	// address to /api/subscribe for the subscribers list, with the post as
	// its source.
	doc.Assert(
		`.rd-main > .rd-article + aside.rd-signup`,
		`.rd-signup form[data-subscribe][action="/api/subscribe"][hx-boost="false"]`,
		`.rd-signup input[type="hidden"][name="list"][value="subscribers"]`,
		`.rd-signup [aria-hidden="true"] input[name="website"][tabindex="-1"]`,
		`.rd-signup input[type="hidden"][name="source"][value="blog:introducing-gitstack"]`,
		`.rd-signup input#rd-signup-email[type="email"][name="email"][required]`,
		`.rd-signup button[type="submit"][data-subscribe-submit]`,
		`.rd-signup [data-subscribe-done][hidden] svg`,
		`.rd-signup [data-subscribe-status]`,
		`script[src="`+ui.AssetURL("subscribe.js")+`"]`,
	)
	doc.AssertText(".rd-signup .rd-signup-title", "Get the next post by email")
	doc.AssertText(".rd-signup .rd-signup-note", "One email per post. Unsubscribe anytime.")
	// The end card sits between the signup box and Older / Newer: the
	// getting-started link only, since Older / Newer lead on to other posts.
	doc.Assert(
		`.rd-main > .rd-article + aside.rd-signup + aside.rd-end + .rd-pn`,
		`.rd-page + footer.site-footer`,
		`.rd-end a.rd-end-cta[href="/docs/getting-started"]`,
	)
	doc.AssertNone(`.rd-end-next`)
	doc.AssertText(".rd-end .rd-end-title", "Try GitStack")
	// The contents list names the j / k keys that step through it.
	doc.Assert(`.rd-side-r [data-site-toc][title="j / k: next / previous section"]`)
	doc.AssertText(".rd-article .rd-file", "2026-07-17-introducing-gitstack.md")
	doc.AssertText(".rd-side-l .rd-sub", "2026")
	doc.AssertText(".rd-side-l .rd-row.is-active .rd-row-date", "Jul 29")
	doc.AssertText("[data-site-article] .site-prose > h1:first-child", "Introducing GitStack")
	doc.Assert(`.rd-head [data-site-copy-md="/blog/introducing-gitstack.md"]`)
	doc.AssertText(".rd-byline-author", "Joel Holsteen")
	doc.AssertText(".rd-byline-meta .rd-byline-date", "Jul 29, 2026")
	doc.AssertText(".rd-byline-meta .rd-byline-read", "7 min read")
	doc.AssertText(".rd-byline-avatar", "JH")
	if ld := doc.One(`script[type="application/ld+json"]`).Text(); !strings.Contains(ld, `"author":{"@type":"Person","name":"Joel Holsteen"}`) ||
		!strings.Contains(ld, `"@type":"BlogPosting"`) {
		t.Errorf("JSON-LD = %s", ld)
	}

	// The newest post: its older neighbor on the left, no newer one yet.
	_, body = siteGet(t, hs.URL+"/blog/the-rest-of-us", "")
	doc = htmltest.Parse(t, body)
	doc.Assert(`.rd-pn a.rd-pn-card:not(.is-next)[href="/blog/gitstack-vs-github-stacked-pull-requests"]`)
	doc.AssertText(".rd-pn a.rd-pn-card:not(.is-next) .rd-pn-label", "Older")
	doc.AssertText(".rd-pn .rd-pn-card.is-next.is-empty .rd-pn-title", "None yet")

	// A renamed post's old slug, and its markdown, redirect to the new one.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for old, want := range map[string]string{
		"/blog/one-branch-one-pr":    "/blog/the-constraint-you-forgot-you-agreed-to",
		"/blog/one-branch-one-pr.md": "/blog/the-constraint-you-forgot-you-agreed-to.md",
	} {
		resp, err := client.Get(hs.URL + old)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != want {
			t.Errorf("GET %s = %d %q; want 301 %q", old, resp.StatusCode, resp.Header.Get("Location"), want)
		}
	}
}

// /blog?tag=<tag> lists that tag's posts with its row marked, out of the
// index (the canonical stays /blog); a tag no post carries is a 404.
func TestBlogTagFilter(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	resp, body := siteGet(t, hs.URL+"/blog?tag=github", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	doc := htmltest.Parse(t, body)
	doc.Assert(
		`meta[name="robots"][content="noindex, follow"]`,
		`link[rel="canonical"][href="https://gitstack.sh/blog"]`,
		`.rd-side-l a.rd-row.is-active[aria-current="page"][href="/blog?tag=github"]`,
		`.rd-crumb a.rd-crumb-link[href="/blog"]`,
	)
	doc.AssertText(".rd-crumb .rd-crumb-leaf", "github")
	if n := doc.Count("a.rd-post"); n != 2 {
		t.Errorf("%d posts; want 2", n)
	}
	if resp, _ := siteGet(t, hs.URL+"/blog?tag=nope", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown tag = %d; want 404", resp.StatusCode)
	}
}

// The feed keeps the shape the marketing build emitted, item ids included.
func TestBlogFeed(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	resp, body := siteGet(t, hs.URL+"/blog/rss.xml", "")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/rss+xml") {
		t.Fatalf("feed = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	for _, want := range []string{
		"    <title>GitStack Blog</title>\n    <link>https://gitstack.sh/blog</link>\n",
		`    <atom:link href="https://gitstack.sh/blog/rss.xml" rel="self" type="application/rss+xml" />`,
		"    <lastBuildDate>Fri, 04 Dec 2026 00:00:00 GMT</lastBuildDate>\n    <item>\n      <title>The AI labs are rebuilding source control. What about the rest of us?</title>",
		`      <guid isPermaLink="true">https://gitstack.sh/blog/introducing-gitstack</guid>`,
		"      <pubDate>Wed, 29 Jul 2026 00:00:00 GMT</pubDate>\n      <category>announcement</category>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("feed missing %q:\n%s", want, body)
		}
	}
}

// The search index: one record per page intro and h2 / h3 section across
// docs and blog, cached for good under its fingerprinted URL.
func TestSiteSearchIndex(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	_, page := siteGet(t, hs.URL+"/docs/reviews", "")
	var props struct {
		IndexURL string `json:"indexURL"`
	}
	_ = json.Unmarshal([]byte(htmltest.Parse(t, page).One(`script#props-site-search`).Text()), &props)
	resp, body := siteGet(t, hs.URL+props.IndexURL, "")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("index = %d %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	var records []struct {
		ID, Path, Hash, PageTitle, SectionTitle, Body, Source string
	}
	if err := json.Unmarshal([]byte(body), &records); err != nil {
		t.Fatal(err)
	}
	byID := map[string]int{}
	for i, r := range records {
		byID[r.ID] = i
	}
	intro, ok := byID["docs/getting-started::intro"]
	if !ok || records[intro].Hash != "" || !strings.HasPrefix(records[intro].Body, "Getting Started\nGitStack keeps") {
		t.Errorf("getting-started intro = %+v", records[intro])
	}
	sec, ok := byID["docs/reviews::gs-autostack"]
	if !ok || records[sec].SectionTitle != "gs autostack" || records[sec].PageTitle != "Reviews" || records[sec].Source != "docs" {
		t.Errorf("gs autostack section = %+v", records[sec])
	}
	if _, ok := byID["blog/introducing-gitstack::what-gitstack-is"]; !ok {
		t.Error("no blog section records")
	}
	if resp, _ := siteGet(t, hs.URL+"/docs/search-index.json?v=stale", ""); resp.Header.Get("Cache-Control") != "public, max-age=300" {
		t.Errorf("stale index Cache-Control = %q", resp.Header.Get("Cache-Control"))
	}
}

// /changelog's nav carries the search button, and the page mounts search.
func TestChangelogPage_Search(t *testing.T) {
	t.Parallel()
	base, _, _ := changelogFixture(t, "2026-05-22T00:00:00Z", "")
	_, body := siteGet(t, base+"/changelog", "")
	htmltest.Parse(t, body).Assert(
		`.site-nav [data-site-search-open]`,
		`[data-widget="site-search"]`,
		`script[src^="/static/site-docs.js?v="]`,
	)
}
