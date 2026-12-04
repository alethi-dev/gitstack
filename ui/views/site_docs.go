package views

import (
	"net/url"
	"strconv"
	"time"
)

// The docs, blog and changelog pages (site_docs.templ, site_blog.templ,
// site_changelog.templ) share one reader frame (site_reader.templ): a crumb
// header with page actions, then app-style cards in three columns, the page
// list on the left, the page in the middle, its contents on the right (the
// blog's also as a minimap), plus focus mode on docs and posts.
// ui/static/site-docs.js drives the frame; the search and the minimap are
// islands (ui/widgets/site-search, ui/widgets/site-minimap).

// SiteIslands are the Solid islands a docs, blog or changelog page mounts,
// resolved by ui/server from the vite manifest.
type SiteIslands struct {
	// BootstrapSrc is the shared widget bootstrap, which mounts the islands
	// and remounts them after a boosted navigation.
	BootstrapSrc string
	SearchSrc    string
	// MinimapSrc is the blog minimap, mounted on blog posts only.
	MinimapSrc string
	// SearchIndexURL is the versioned search index (docs and blog sections).
	SearchIndexURL string
	// Preloads are the islands' chunks and their imports, modulepreloaded.
	Preloads []string
}

// siteSearchProps is the search island's props.
type siteSearchProps struct {
	IndexURL string `json:"indexURL"`
}

// SiteNavLink is one page in a card's page list.
type SiteNavLink struct {
	Href  string
	Title string
	// Date is a blog post's YYYY-MM-DD, shown under its title; "" for docs.
	Date string
	// Section is a doc's section label ("Reference"), shown on the Next
	// card; "" for posts.
	Section string
	Active  bool
}

// SiteCrumb is one segment of a reader page's crumb header. The last one is
// the page itself and renders without a link.
type SiteCrumb struct {
	Label string
	Href  string
}

// DocsNav is the Docs card: every doc by section, then the Changelog row
// under Updates.
type DocsNav struct {
	Sections []DocsNavSection
	// Pages counts the docs, for the card's header.
	Pages int
	// ChangelogActive marks the Changelog row current (on /changelog).
	ChangelogActive bool
}

// DocsNavSection is one docs section in the Docs card.
type DocsNavSection struct {
	// Key names the section for the collapse state site-docs.js keeps
	// ("guides", "reference", "self-host").
	Key   string
	Label string
	// MarkdownURL serves the whole section as one markdown document, for
	// its copy button.
	MarkdownURL string
	Pages       []SiteNavLink
}

// SiteTOCEntry is one h2 in a page's "On this page" list.
type SiteTOCEntry struct {
	ID   string
	Text string
}

// DocsPageData is one docs page (/docs/<slug>).
type DocsPageData struct {
	SEO          SiteSEO
	Islands      SiteIslands
	Nav          DocsNav
	SectionLabel string
	// SectionHref is the section's first page, the crumb's section link.
	SectionHref string
	Title       string
	// File is the doc's source file, e.g. "01-getting-started.md", which
	// heads the article card.
	File string
	// Date is the display date, e.g. "Jul 17, 2026"; "" for none.
	Date string
	// HeadHTML is the doc's rendered h1 ("" when its markdown opens with
	// none, and Title stands in), and BodyHTML everything after it.
	HeadHTML string
	BodyHTML string
	TOC      []SiteTOCEntry
	// MarkdownURL serves the page's markdown, for its copy button.
	MarkdownURL string
	// SrcFile is the doc's source file from the repo root, which dev mode
	// names on the article's prose (data-src-file) for an editor overlay;
	// "" otherwise.
	SrcFile    string
	Prev, Next *SiteNavLink
}

// BlogPostData is one blog post (/blog/<slug>).
type BlogPostData struct {
	SEO     SiteSEO
	Islands SiteIslands
	Posts   []SiteNavLink
	Title   string
	// Slug is the post's address under /blog/, which the email signup box
	// records as where an address came from ("blog:<slug>").
	Slug string
	// File is the post's source file, e.g. "2026-08-03-the-constraint-you-forgot-you-agreed-to.md",
	// which heads the post card with its tags.
	File        string
	Tags        []string
	Description string
	// Date is the display date, e.g. "Aug 3, 2026"; "" for none.
	Date string
	// ReadMinutes is the post's reading time, shown in the byline as
	// "N min read"; 0 for none.
	ReadMinutes int
	Author      string
	// HeadHTML is the post's rendered h1 ("" when its markdown opens with
	// none, and Title stands in), and BodyHTML everything after it: the
	// description and byline sit between the two.
	HeadHTML string
	BodyHTML string
	TOC      []SiteTOCEntry
	// MapFirst opens the right rail on the minimap rather than the
	// contents list: only for a post with no h2s, which has no contents to
	// list. Every other post opens on its contents.
	MapFirst bool
	// MarkdownURL serves the post's markdown, for its copy button.
	MarkdownURL string
	// SrcFile is the post's source file from the repo root, which dev mode
	// names on the article's prose (data-src-file) for an editor overlay;
	// "" otherwise.
	SrcFile string
	// Prev is the newer post and Next the older one (nil at either end).
	Prev, Next *SiteNavLink
}

// BlogIndexData is /blog, or /blog?tag=<tag> for one tag's posts.
type BlogIndexData struct {
	SEO     SiteSEO
	Islands SiteIslands
	// Tags is the Tags card: All posts, then each tag with its count.
	Tags []BlogTag
	// Tag is the tag the list is filtered to; "" for every post.
	Tag   string
	Posts []BlogIndexPost
}

// BlogTag is one row of the blog index's Tags card.
type BlogTag struct {
	// Label is the tag, or "All posts".
	Label  string
	Href   string
	Count  int
	Active bool
}

// BlogIndexPost is one row of /blog.
type BlogIndexPost struct {
	Href        string
	Title       string
	Description string
	// Date is the display date; "" for none.
	Date string
	// ReadMinutes is the post's reading time, under its date; 0 for none.
	ReadMinutes int
	Tags        []string
}

// SiteNotFoundData is the 404 page for an unknown /docs or /blog page.
type SiteNotFoundData struct {
	// Section is "docs" or "blog".
	Section string
	Islands SiteIslands
}

// BlogAbout is the blog index's About card, its one-line description.
const BlogAbout = "What we are building, what we got wrong, and what we learned running a forge on plain Git."

// BlogEndTitle and BlogEndText are the card at the end of every post,
// which points readers at the getting-started guide (BlogEndCTA).
const (
	BlogEndTitle = "Try GitStack"
	BlogEndText  = "GitStack is a Git forge built around stacked reviews: small, ordered reviews on one branch that you push with the gs CLI and review in the browser. The getting started guide takes you from installing gs to landing your first stack."
	BlogEndCTA   = "Read the getting started guide"

	// BlogSubscribeTitle and BlogSubscribeNote are the email signup box
	// under every post.
	BlogSubscribeTitle = "Get the next post by email"
	BlogSubscribeNote  = "One email per post. Unsubscribe anytime."
)

// BlogIndexDescription is /blog's meta description, also the RSS
// channel's description.
const BlogIndexDescription = "Notes from the GitStack team on stacked reviews, the gs CLI, and building a forge on plain Git."

// BlogFeed is the blog's RSS feed, advertised on every blog page.
var BlogFeed = &SiteFeed{Title: "GitStack Blog", URL: SiteOrigin + "/blog/rss.xml"}

// readTimeLabel is a reading time as the blog shows it: "14 min read".
func readTimeLabel(minutes int) string {
	return strconv.Itoa(minutes) + " min read"
}

// BlogTagHref is the blog index filtered to tag.
func BlogTagHref(tag string) string {
	return "/blog?tag=" + url.QueryEscape(tag)
}

// blogYear is one year's posts in the Posts card.
type blogYear struct {
	Year  string
	Posts []SiteNavLink
}

// blogPostYears groups posts (newest first) by the year of their date;
// undated posts fall under the year before them, or "Undated" first.
func blogPostYears(posts []SiteNavLink) []blogYear {
	var out []blogYear
	for _, p := range posts {
		year := "Undated"
		if len(p.Date) >= 4 {
			year = p.Date[:4]
		} else if len(out) > 0 {
			year = out[len(out)-1].Year
		}
		if len(out) == 0 || out[len(out)-1].Year != year {
			out = append(out, blogYear{Year: year})
		}
		out[len(out)-1].Posts = append(out[len(out)-1].Posts, p)
	}
	return out
}

// siteShortDate is a YYYY-MM-DD date as the Posts card shows it, e.g.
// "Aug 3".
func siteShortDate(date string) string {
	t, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return date
	}
	return t.Format("Jan 2")
}
