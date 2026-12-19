package server

import (
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/marketing"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The docs and blog pages' crawler surface: their head tags and JSON-LD
// (the same tags the old React site published), the blog's RSS
// feed, and the search index the site-search island loads.

const siteOrgID = views.SiteOrigin + "/#organization"

// docSEO is a docs page's head: a TechArticle by GitStack.
func docSEO(p marketing.Page) views.SiteSEO {
	path := "/docs/" + p.Slug
	image := siteShareImage(p.Image, "/og/docs/"+p.Slug+".png")
	return views.SiteSEO{
		Title:       p.ShareTitle() + " | GitStack Docs",
		SocialTitle: p.ShareTitle(),
		Description: p.ShareDescription(),
		Path:        path,
		Type:        "article",
		Image:       image,
		Article: &views.SiteArticle{
			Published:      p.Date,
			Modified:       p.Date,
			Author:         "GitStack",
			Section:        marketing.SectionLabel(p.Section),
			Tags:           p.Tags,
			TwitterCreator: p.TwitterCreator,
		},
		JSONLD: siteArticleGraph(p, "TechArticle", path, image, ldRef{ID: siteOrgID}, "Docs", views.DocsHomeHref()),
	}
}

// postSEO is a blog post's head: a BlogPosting by its author (the
// organization for the default byline), and the blog's feed.
func postSEO(p marketing.Page) views.SiteSEO {
	path := "/blog/" + p.Slug
	image := siteShareImage(p.Image, "/og/blog/"+p.Slug+".png")
	var author any = ldRef{ID: siteOrgID}
	if p.Author != marketing.DefaultAuthor {
		author = ldPerson{Type: "Person", Name: p.Author}
	}
	return views.SiteSEO{
		Title:       p.ShareTitle() + " | GitStack Blog",
		SocialTitle: p.ShareTitle(),
		Description: p.ShareDescription(),
		Path:        path,
		Type:        "article",
		Image:       image,
		Article: &views.SiteArticle{
			Published:      p.Date,
			Modified:       p.Date,
			Author:         p.Author,
			Section:        "Blog",
			Tags:           p.Tags,
			TwitterCreator: p.TwitterCreator,
		},
		JSONLD: siteArticleGraph(p, "BlogPosting", path, image, author, "Blog", "/blog"),
		Feed:   views.BlogFeed,
		Fonts:  []string{"InterTight-Bold.woff2"},
	}
}

// siteShareImage is a page's absolute share card URL: its image override
// (absolute, or a path on the site), else its committed card at card.
func siteShareImage(override, card string) string {
	switch {
	case override == "":
		return views.SiteOrigin + card
	case strings.HasPrefix(override, "http"):
		return override
	case strings.HasPrefix(override, "/"):
		return views.SiteOrigin + override
	default:
		return views.SiteOrigin + "/" + override
	}
}

// The JSON-LD graph's nodes, as structs so the keys keep the order the
// site has always published them in.
type ldGraph struct {
	Context string `json:"@context"`
	Graph   []any  `json:"@graph"`
}

type ldOrg struct {
	Type string `json:"@type"`
	ID   string `json:"@id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

type ldRef struct {
	ID string `json:"@id"`
}

type ldPerson struct {
	Type string `json:"@type"`
	Name string `json:"name"`
}

type ldWebPage struct {
	Type string `json:"@type"`
	ID   string `json:"@id"`
}

type ldArticle struct {
	Type             string    `json:"@type"`
	ID               string    `json:"@id"`
	Headline         string    `json:"headline"`
	Description      string    `json:"description"`
	URL              string    `json:"url"`
	MainEntityOfPage ldWebPage `json:"mainEntityOfPage"`
	Image            string    `json:"image"`
	Author           any       `json:"author"`
	Publisher        ldRef     `json:"publisher"`
	InLanguage       string    `json:"inLanguage"`
	DatePublished    string    `json:"datePublished,omitempty"`
	DateModified     string    `json:"dateModified,omitempty"`
	Keywords         string    `json:"keywords,omitempty"`
}

type ldCrumbs struct {
	Type            string       `json:"@type"`
	ID              string       `json:"@id"`
	ItemListElement []ldListItem `json:"itemListElement"`
}

type ldListItem struct {
	Type     string `json:"@type"`
	Position int    `json:"position"`
	Name     string `json:"name"`
	Item     string `json:"item"`
}

// siteArticleGraph is a docs page's or post's structured data: the
// organization, the article, and its breadcrumbs (GitStack > section >
// page).
func siteArticleGraph(p marketing.Page, kind, path, image string, author any, section, sectionPath string) ldGraph {
	url := views.SiteOrigin + path
	return ldGraph{
		Context: "https://schema.org",
		Graph: []any{
			ldOrg{Type: "Organization", ID: siteOrgID, Name: "GitStack", URL: views.SiteOrigin},
			ldArticle{
				Type:             kind,
				ID:               url + "#article",
				Headline:         p.Title,
				Description:      p.ShareDescription(),
				URL:              url,
				MainEntityOfPage: ldWebPage{Type: "WebPage", ID: url},
				Image:            image,
				Author:           author,
				Publisher:        ldRef{ID: siteOrgID},
				InLanguage:       "en-US",
				DatePublished:    p.Date,
				DateModified:     p.Date,
				Keywords:         strings.Join(p.Tags, ", "),
			},
			ldCrumbs{
				Type: "BreadcrumbList",
				ID:   url + "#breadcrumbs",
				ItemListElement: []ldListItem{
					{Type: "ListItem", Position: 1, Name: "GitStack", Item: views.SiteOrigin},
					{Type: "ListItem", Position: 2, Name: section, Item: views.SiteOrigin + sectionPath},
					{Type: "ListItem", Position: 3, Name: p.Title, Item: url},
				},
			},
		},
	}
}

// handleBlogFeed serves /blog/rss.xml.
func handleBlogFeed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write([]byte(blogRSS(marketing.Blog())))
}

// blogRSS renders the blog's feed, line for line the document the
// marketing build used to emit, so readers see the same item ids.
func blogRSS(posts []marketing.Page) string {
	esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
	date := func(d string) string {
		t, err := time.Parse(time.DateOnly, d)
		if err != nil {
			return ""
		}
		return t.UTC().Format(http.TimeFormat)
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom">` + "\n")
	b.WriteString("  <channel>\n")
	b.WriteString("    <title>GitStack Blog</title>\n")
	b.WriteString("    <link>" + views.SiteOrigin + "/blog</link>\n")
	b.WriteString("    <description>" + esc(views.BlogIndexDescription) + "</description>\n")
	b.WriteString("    <language>en-us</language>\n")
	b.WriteString(`    <atom:link href="` + views.SiteOrigin + `/blog/rss.xml" rel="self" type="application/rss+xml" />` + "\n")
	for _, p := range posts {
		if p.Date != "" {
			b.WriteString("    <lastBuildDate>" + date(p.Date) + "</lastBuildDate>\n")
			break
		}
	}
	for _, p := range posts {
		url := views.SiteOrigin + "/blog/" + p.Slug
		b.WriteString("    <item>\n")
		b.WriteString("      <title>" + esc(p.Title) + "</title>\n")
		b.WriteString("      <link>" + esc(url) + "</link>\n")
		b.WriteString(`      <guid isPermaLink="true">` + esc(url) + "</guid>\n")
		b.WriteString("      <description>" + esc(p.Description) + "</description>\n")
		if p.Date != "" {
			b.WriteString("      <pubDate>" + date(p.Date) + "</pubDate>\n")
		}
		for _, tag := range p.Tags {
			b.WriteString("      <category>" + esc(tag) + "</category>\n")
		}
		b.WriteString("    </item>\n")
	}
	b.WriteString("  </channel>\n")
	b.WriteString("</rss>\n")
	return b.String()
}

// searchRecord is one searchable section of a docs page or post: its intro
// (before the first heading) or one h2 / h3 with the text under it, or one
// changelog entry (site_search.go). A hit links to the section's heading.
type searchRecord struct {
	ID           string `json:"id"`
	Path         string `json:"path"`
	Hash         string `json:"hash"`
	PageTitle    string `json:"pageTitle"`
	SectionTitle string `json:"sectionTitle"`
	Body         string `json:"body"`
	// Source is the record's kind: docs, blog or changelog.
	Source string `json:"source"`
	// Date is a blog post's or changelog entry's date, YYYY-MM-DD; "" for
	// docs.
	Date string `json:"date,omitempty"`
	// GSVersion is the gs release a changelog entry ships in.
	GSVersion string `json:"gsVersion,omitempty"`
}

// searchRecords splits a page into its sections, as the React site's
// search did: an intro record when the
// text before the first heading is more than 20 characters, one record per
// h2 and h3, or one record for the whole page when it has neither.
func searchRecords(d siteDoc, source string) []searchRecord {
	lines := strings.Split(d.page.Body, "\n")
	base := source + "/" + d.page.Slug
	date := ""
	if source == "blog" {
		date = d.page.Date
	}
	rec := func(id, hash, section, body string) searchRecord {
		return searchRecord{ID: base + "::" + id, Path: base, Hash: hash, PageTitle: d.page.Title, SectionTitle: section, Body: body, Source: source, Date: date}
	}
	var out []searchRecord
	first := len(lines)
	if len(d.headings) > 0 {
		first = d.headings[0].Line - 1
	}
	if intro := searchText(strings.Join(lines[:min(first, len(lines))], "\n")); marketing.UTF16Len(intro) > 20 {
		out = append(out, rec("intro", "", "", intro))
	}
	for i, h := range d.headings {
		start, end := h.Line-1, len(lines)
		if i+1 < len(d.headings) {
			end = d.headings[i+1].Line - 1
		}
		start, end = min(start, len(lines)), min(end, len(lines))
		out = append(out, rec(h.ID, h.ID, h.Text, searchText(strings.Join(lines[start:end], "\n"))))
	}
	if len(out) == 0 {
		out = append(out, rec("full", "", "", searchText(d.page.Body)))
	}
	return out
}

// searchTextRules turn a section's markdown into the plain text the index
// searches and snippets come from: code blocks and inline code dropped,
// links reduced to their text, markdown marks removed.
var searchTextRules = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile("(?s)```.*?```"), " "},
	{regexp.MustCompile("`[^`]+`"), " "},
	{regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`), "$1"},
	{regexp.MustCompile(`#{1,6}\s+`), ""},
	{regexp.MustCompile(`[*_~]{1,3}`), ""},
	{regexp.MustCompile(`(?m)^\s*[-*+]\s+`), ""},
	{regexp.MustCompile(`(?m)^\s*\d+\.\s+`), ""},
	{regexp.MustCompile(`(?m)^\s*>\s+`), ""},
	{regexp.MustCompile(`\|`), " "},
	{regexp.MustCompile(`---+`), ""},
	{regexp.MustCompile(`\n{2,}`), "\n"},
}

func searchText(md string) string {
	for _, r := range searchTextRules {
		md = r.re.ReplaceAllString(md, r.with)
	}
	return strings.TrimSpace(md)
}

// handleSiteSearchIndex serves the search index. The URL the pages use
// carries the index's fingerprint, so a matching ?v= is cached for good.
func handleSiteSearchIndex(w http.ResponseWriter, r *http.Request) {
	c := loadSiteContent()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.URL.Query().Get("v") == c.searchVersion {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
	_, _ = w.Write(c.searchIndex)
}
