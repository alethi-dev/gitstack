package views_test

import (
	"context"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/changelog"
	"github.com/alethi-dev/gitstack/ui"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/theme"
	"github.com/alethi-dev/gitstack/ui/views"
)

func renderSite(t *testing.T, ctx context.Context, seo views.SiteSEO) htmltest.Node {
	t.Helper()
	var sb strings.Builder
	if err := views.SiteLayout(seo).Render(ctx, &sb); err != nil {
		t.Fatal(err)
	}
	return htmltest.Parse(t, sb.String())
}

// SiteHead turns its SEO params into the tags crawlers and link previews
// read, with the site-wide defaults filled in.
func TestSiteHead_SEO(t *testing.T) {
	doc := renderSite(t, context.Background(), views.SiteSEO{
		Title:       "Stacked reviews | GitStack Docs",
		SocialTitle: "Stacked reviews",
		Description: `Land "small" reviews.`,
		Path:        "/docs/reviews",
		Type:        "article",
		Image:       "https://gitstack.sh/og/docs/reviews.png",
		Robots:      "index, follow",
		Article: &views.SiteArticle{
			Published: "2026-09-01", Modified: "2026-09-02", Author: "GitStack",
			Section: "Guides", Tags: []string{"stacks", "review"}, TwitterCreator: "@gitstack",
		},
		JSONLD: map[string]any{"@context": "https://schema.org", "headline": "</script><b>x"},
		Feed:   &views.SiteFeed{Title: "GitStack Blog", URL: "https://gitstack.sh/blog/rss.xml"},
	})
	doc.AssertText("title", "Stacked reviews | GitStack Docs")
	doc.Assert(
		`meta[name="description"][content='Land "small" reviews.']`,
		`meta[name="robots"][content="index, follow"]`,
		`link[rel="canonical"][href="https://gitstack.sh/docs/reviews"]`,
		`meta[property="og:title"][content="Stacked reviews"]`,
		`meta[name="twitter:title"][content="Stacked reviews"]`,
		`meta[property="og:type"][content="article"]`,
		`meta[property="og:url"][content="https://gitstack.sh/docs/reviews"]`,
		`meta[property="og:image"][content="https://gitstack.sh/og/docs/reviews.png"]`,
		`meta[name="twitter:image"][content="https://gitstack.sh/og/docs/reviews.png"]`,
		`meta[property="article:published_time"][content="2026-09-01"]`,
		`meta[property="article:modified_time"][content="2026-09-02"]`,
		`meta[property="article:section"][content="Guides"]`,
		`meta[property="article:tag"][content="review"]`,
		`meta[name="twitter:creator"][content="@gitstack"]`,
		`link[rel="alternate"][type="application/rss+xml"][title="GitStack Blog"][href="https://gitstack.sh/blog/rss.xml"]`,
		`script[type="application/ld+json"]`,
	)
	if n := doc.Count(`meta[property="article:tag"]`); n != 2 {
		t.Errorf("%d article:tag metas; want 2", n)
	}
	// The structured data cannot close its own script element.
	ld := doc.One(`script[type="application/ld+json"]`).HTML()
	if strings.Contains(ld, "</script><b>") || !strings.Contains(ld, `</script>`) {
		t.Errorf("JSON-LD not escaped: %s", ld)
	}
}

// The defaults: og:type website, the default share card, the same title for
// every surface, and no optional tags.
func TestSiteHead_Defaults(t *testing.T) {
	doc := renderSite(t, context.Background(), views.SiteSEO{Title: "Changelog | GitStack", Description: "d", Path: "/changelog"})
	doc.Assert(
		`meta[property="og:type"][content="website"]`,
		`meta[property="og:title"][content="Changelog | GitStack"]`,
		`meta[property="og:image"][content="https://gitstack.sh/og-default.png"]`,
	)
	doc.AssertNone(
		`meta[name="robots"]`, `meta[property^="article:"]`, `script[type="application/ld+json"]`,
		`link[rel="alternate"]`, `meta[name="posthog-key"]`,
	)
}

// The site head loads the site's assets, not the console's, and carries its
// own page version so boosted navigation across the boundary loads in full.
func TestSiteHead_Assets(t *testing.T) {
	doc := renderSite(t, context.Background(), views.SiteSEO{Title: "t", Path: "/"})
	for _, name := range []string{"app.css", "site.css"} {
		doc.Assert(`link[rel="stylesheet"][href="` + ui.AssetURL(name) + `"]`)
	}
	for _, name := range []string{"vendor/htmx.min.js", "theme.js", "site.js"} {
		doc.Assert(`script[defer][src="` + ui.AssetURL(name) + `"]`)
	}
	for _, name := range []string{"IBMPlexSans-Regular.woff2", "IBMPlexSans-Medium.woff2", "IBMPlexSans-SemiBold.woff2", "IBMPlexMono-Regular.woff2"} {
		doc.Assert(`link[rel="preload"][as="font"][href="` + ui.FontURL(name) + `"]`)
	}
	// Inter Tight swaps in, and only pages whose headline it sets preload it (SiteSEO.Fonts).
	doc.AssertNone(`link[rel="preload"][href^="/static/fonts/InterTight"]`)
	doc.AssertNone(`script[src^="/static/shell.js"]`, `meta[name="csrf-token"]`)
	if got := doc.One(`meta[name="gs-page-version"]`).Attr("content"); got != ui.SitePageVersion() || got == ui.PageVersion() {
		t.Errorf("gs-page-version = %q; want the site's own %q (console %q)", got, ui.SitePageVersion(), ui.PageVersion())
	}
}

// The theme is stamped from the cookie like the console's; the palette axis
// does not apply to the site. The toggle's label names the other theme.
func TestSiteLayout_Theme(t *testing.T) {
	ctx := theme.WithPalette(theme.WithTheme(context.Background(), theme.Light), theme.Vivid)
	var sb strings.Builder
	if err := views.LegalPage(views.LegalPages[0], views.SiteIslands{}).Render(ctx, &sb); err != nil {
		t.Fatal(err)
	}
	doc := htmltest.Parse(t, sb.String())
	doc.Assert(`html[data-theme="light"]`, `[data-theme-toggle][aria-label="Switch to dark theme"]`)
	doc.AssertNone(`html[data-palette]`)
}

// Legal pages ship no HTML comments: templ copies them into the page
// source, which every visitor can read.
func TestLegalPages_NoHTMLComments(t *testing.T) {
	for _, p := range views.LegalPages {
		var sb strings.Builder
		if err := views.LegalPage(p, views.SiteIslands{}).Render(context.Background(), &sb); err != nil {
			t.Fatalf("%s: %v", p.Path, err)
		}
		if i := strings.Index(sb.String(), "<!--"); i >= 0 {
			t.Errorf("%s renders an HTML comment: %.80q", p.Path, sb.String()[i:])
		}
	}
}

// Analytics on the site carries the posthog-site flag, which keeps the
// client cookieless; the console's head does not.
func TestSiteHead_Analytics(t *testing.T) {
	ctx := views.WithAnalytics(context.Background(), views.AnalyticsInfo{Key: "phc_x", Src: "/static/dist/analytics.js"})
	doc := renderSite(t, ctx, views.SiteSEO{Title: "t", Path: "/"})
	doc.Assert(`meta[name="posthog-key"][content="phc_x"]`, `meta[name="posthog-site"][content="true"]`, `script[type="module"][src="/static/dist/analytics.js"]`)

	var sb strings.Builder
	_ = views.ConsoleLayout("t", "", "").Render(ctx, &sb)
	if strings.Contains(sb.String(), "posthog-site") {
		t.Errorf("console head carries posthog-site")
	}
}

// The nav swaps Sign in for a Console link to the viewer's namespace.
func TestSiteNav_Session(t *testing.T) {
	render := func(ctx context.Context) htmltest.Node {
		var sb strings.Builder
		if err := views.SiteNav(views.SiteNavProps{Active: "blog"}).Render(ctx, &sb); err != nil {
			t.Fatal(err)
		}
		return htmltest.Parse(t, sb.String())
	}
	render(context.Background()).AssertText(`[data-site-session][href="/login"][hx-boost="false"]`, "Sign in")
	doc := render(views.WithSiteHandle(context.Background(), "dev"))
	doc.AssertText(`[data-site-session][href="/dev"][hx-boost="false"]`, "Console")
	doc.AssertText(`.site-nav-section.is-active`, "Blog")
	doc.AssertText(`[data-site-menu] a[aria-current="page"]`, "Blog")
	// The source links leave the site (a console page, GitHub and Discord),
	// so they load in full; with no star count known the GitHub link shows
	// none.
	doc.Assert(
		`a[data-site-source="gitstack"][href="https://gitstack.sh/alethi-dev/gitstack"][hx-boost="false"]`,
		`a[data-site-source="github"][href="https://github.com/alethi-dev/gitstack"][hx-boost="false"]`,
		`a[data-site-source="discord"][href="`+views.DiscordInviteURL+`"][hx-boost="false"][aria-label="GitStack on Discord"]`,
	)
	doc.AssertNone(`a[data-site-source="github"] [data-github-stars]`)
	starred := render(views.WithSiteSourceStars(context.Background(), 1234))
	starred.AssertText(`a[data-site-source="github"] [data-github-stars="1234"] .gs-stars-n`, "1.2k")
	starred.Assert(`a[data-site-source="github"][aria-label="GitStack on GitHub, 1,234 stars"]`)
	// Links between site pages stay boosted.
	doc.AssertNone(
		`a.site-brand[hx-boost]`,
		`.site-nav-section[href="/docs/getting-started"][hx-boost]`,
		`.site-nav-section[href="/blog"][hx-boost]`,
		`[data-site-menu] a[href="/docs/getting-started"][hx-boost]`,
		`[data-site-docs-menu] a[href="/changelog"][hx-boost]`,
	)
}

// / sends a signed-in viewer to their console, so the links to homepage
// sections point them at /marketing instead.
func TestSiteNav_HomeSectionLinks(t *testing.T) {
	render := func(ctx context.Context) htmltest.Node {
		var sb strings.Builder
		if err := views.SiteNav(views.SiteNavProps{Active: "blog"}).Render(ctx, &sb); err != nil {
			t.Fatal(err)
		}
		if err := views.SiteFooter().Render(ctx, &sb); err != nil {
			t.Fatal(err)
		}
		return htmltest.Parse(t, sb.String())
	}
	render(context.Background()).Assert(
		`.site-nav-section[href="/#pricing"]`,
		`[data-site-menu] a[href="/#pricing"]`,
		`.site-footer a[href="/#pricing"][data-site-scroll-to="pricing"]`,
	)
	doc := render(views.WithSiteHandle(context.Background(), "dev"))
	doc.Assert(
		`.site-nav-section[href="/marketing#pricing"]`,
		`[data-site-menu] a[href="/marketing#pricing"]`,
		`.site-footer a[href="/marketing#pricing"]`,
	)
	doc.AssertNone(`a[href^="/#"]`)
}

// The footer is one row of links, then the legal line with the legal pages.
// The repo and sign-in are console pages, so their links load in full.
func TestSiteFooter_Links(t *testing.T) {
	var sb strings.Builder
	if err := views.SiteFooter().Render(context.Background(), &sb); err != nil {
		t.Fatal(err)
	}
	doc := htmltest.Parse(t, sb.String())
	var got []string
	for _, a := range doc.All(`.site-footer nav[aria-label="Footer"] a`) {
		got = append(got, a.Text()+" "+a.Attr("href"))
	}
	want := []string{
		"Docs " + views.DocsHomeHref(),
		"Pricing /#pricing",
		"Changelog /changelog",
		"Blog /blog",
		"Source code https://gitstack.sh/alethi-dev/gitstack",
		"Discord " + views.DiscordInviteURL,
		"Sign in /login",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("footer links =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	doc.Assert(
		`.site-footer a[href="https://gitstack.sh/alethi-dev/gitstack"][hx-boost="false"]`,
		`.site-footer a[href="`+views.DiscordInviteURL+`"][hx-boost="false"]`,
		`.site-footer a[href="/login"][hx-boost="false"]`,
		`.site-footer a[href="/terms"]`,
		`.site-footer a[href="/privacy"]`,
		`.site-footer a[href="/dmca"]`,
	)
	if text := doc.Text(); !strings.Contains(text, "© 2026 Alethi LLC. Open source under AGPL-3.0 and Apache-2.0.") {
		t.Errorf("footer has no legal line: %q", text)
	}
}

// A doc or post whose markdown opens without a "# Title" still gets its
// title as the page's h1; a post with no h2s gets the map alone, with no
// empty Contents tab.
func TestSiteReader_TitleFallbackAndNoContents(t *testing.T) {
	render := func(c interface {
		Render(context.Context, io.Writer) error
	}) htmltest.Node {
		var sb strings.Builder
		if err := c.Render(context.Background(), &sb); err != nil {
			t.Fatal(err)
		}
		return htmltest.Parse(t, sb.String())
	}
	doc := render(views.DocsPage(views.DocsPageData{SEO: views.SiteSEO{Title: "t", Path: "/docs/x"}, Title: "Untitled doc", BodyHTML: "<p>Body</p>"}))
	doc.AssertText("[data-site-article] .site-prose > h1", "Untitled doc")
	doc.AssertNone(`nav[aria-label="On this page"]`)

	post := render(views.BlogPost(views.BlogPostData{
		SEO: views.SiteSEO{Title: "t", Path: "/blog/x"}, Title: "Untitled post", BodyHTML: "<p>Body</p>",
		MapFirst: true, Islands: views.SiteIslands{MinimapSrc: "/static/dist/m.js"},
	}))
	post.AssertText("[data-site-article] .site-prose > h1", "Untitled post")
	post.AssertText(".rd-side-r .rd-card-title", "Map")
	// The end card links the getting-started guide and nothing else.
	post.Assert(`aside.rd-end a[href="/docs/getting-started"]`)
	post.AssertNone(`.rd-end-next`)
	post.Assert(`.rd-side-r [data-widget="site-minimap"]`)
	// No date and no reading time: no byline meta line at all.
	post.AssertNone(`[data-blog-rail-tab]`, `.rd-side-r .rd-card-end`, `[data-blog-rail-view="map"][hidden]`, `.rd-byline-meta`)

	// With a leading h1 rendered, it is used as is.
	kept := render(views.BlogPost(views.BlogPostData{SEO: views.SiteSEO{Title: "t", Path: "/blog/x"}, Title: "T", HeadHTML: "<h1>Rendered</h1>"}))
	if n := kept.Count("[data-site-article] h1"); n != 1 {
		t.Errorf("%d h1s; want 1", n)
	}
	kept.AssertText("[data-site-article] h1", "Rendered")

	// A reading time alone still shows, with no date before it.
	timed := render(views.BlogPost(views.BlogPostData{SEO: views.SiteSEO{Title: "t", Path: "/blog/x"}, Title: "T", ReadMinutes: 3}))
	timed.AssertText(".rd-byline-meta .rd-byline-read", "3 min read")
	timed.AssertNone(".rd-byline-date")
}

// The theme-color meta is the bar's surface, --color-console-bg-1, in the
// page's theme, and names both values for theme.js to swap between. The
// values are read from the console's stylesheets, so a palette change that
// forgets the meta fails here.
func TestSiteHead_ThemeColor(t *testing.T) {
	bg1 := regexp.MustCompile(`--color-console-bg-1:\s*(#[0-9a-fA-F]+);`)
	read := func(name string) string {
		b, err := os.ReadFile("../styles/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	dark := bg1.FindStringSubmatch(read("theme.css"))
	base := read("base.css")
	i := strings.Index(base, `[data-theme="light"] {`)
	if dark == nil || i < 0 {
		t.Fatal("no --color-console-bg-1 in theme.css, or no light block in base.css")
	}
	light := bg1.FindStringSubmatch(base[i:])
	if light == nil {
		t.Fatal("no light --color-console-bg-1 in base.css")
	}
	want := map[string]string{theme.Dark: dark[1], theme.Light: light[1]}
	for th, color := range want {
		meta := renderSite(t, theme.WithTheme(context.Background(), th), views.SiteSEO{Path: "/"}).One(`meta[name="theme-color"]`)
		if got := meta.Attr("content"); got != color {
			t.Errorf("%s theme-color = %q, want %q", th, got, color)
		}
		if got := meta.Attr("data-theme-color-" + th); got != color {
			t.Errorf("data-theme-color-%s = %q, want %q", th, got, color)
		}
	}
}

// The bar is the same on every page: Docs, Blog, Pricing in that order,
// the Docs menu holding the key pages and the changelog, the search
// trigger, and no Changelog section of its own. The changelog highlights
// Docs; the homepage highlights nothing.
func TestSiteNav_Sections(t *testing.T) {
	render := func(active string) htmltest.Node {
		var sb strings.Builder
		if err := views.SiteNav(views.SiteNavProps{Active: active}).Render(context.Background(), &sb); err != nil {
			t.Fatal(err)
		}
		return htmltest.Parse(t, sb.String())
	}
	doc := render("")
	var got []string
	for _, a := range doc.All(`nav[aria-label="Site"] .site-nav-section`) {
		got = append(got, a.Text())
	}
	if strings.Join(got, ",") != "Docs,Blog,Pricing" {
		t.Errorf("sections = %v; want Docs, Blog, Pricing", got)
	}
	doc.Assert(
		`a.site-nav-section[href="/#pricing"][data-site-scroll-to="pricing"]`,
		`[data-site-docs-menu] a[href="/docs/getting-started"]`,
		`[data-site-docs-menu] a[href="/docs/reviews"]`,
		`[data-site-docs-menu] a[href="/changelog"]`,
		`[data-site-search-open][aria-label="Search docs, blog, and changelog"][aria-haspopup="dialog"][aria-expanded="false"] [data-site-kbd]`,
	)
	if v := changelog.LatestGSVersion(changelog.All()); v != "" {
		doc.AssertText(`[data-site-docs-menu] a[href="/changelog"] span`, "gs "+v)
	}
	doc.AssertNone(`.site-nav-section.is-active`, `.site-nav-section[href="/changelog"]`)
	render("changelog").AssertText(`.site-nav-section.is-active`, "Docs")
}
