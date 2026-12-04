package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/changelog"
	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
	"github.com/alethi-dev/gitstack/marketing"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The docs and the blog: /docs/<slug>, /blog and /blog/<slug>, from the
// markdown under marketing/content (package marketing's content index),
// rendered once per process and release (on every change in dev mode). Alongside the pages: each doc's markdown and
// each docs section's as one document (the copy buttons), the search index
// the site-search island loads, and the blog's RSS feed.

// registerDocsRoutes mounts the docs and blog routes (registerSiteRoutes).
// /docs/{page} and /blog/{slug} claim one segment; deeper paths get the
// site's not-found page rather than falling through to /{ns}/{name}.
func (s *Server) registerDocsRoutes(r chi.Router) {
	r.Get("/docs", handleDocsIndex)
	r.Get("/docs/search-index.json", handleSiteSearchIndex)
	r.Get("/docs/{page}", s.sitePage(s.handleDocsPage))
	r.Get("/docs/*", s.sitePage(s.handleSiteNotFound("docs")))
	r.Get("/blog", s.sitePage(s.handleBlogIndex))
	r.Get("/blog/rss.xml", handleBlogFeed)
	r.Get("/blog/{slug}", s.sitePage(s.handleBlogPost))
	r.Get("/blog/*", s.sitePage(s.handleSiteNotFound("blog")))
}

// siteDoc is one docs page or blog post, rendered.
type siteDoc struct {
	page     marketing.Page
	html     string
	headings []markdown.SiteHeading
	// readMinutes is the reading time of a post (readingMinutes).
	readMinutes int
	// srcFile is the page's source file (marketing.Page.Source) in dev
	// mode, where the article names it in data-src-file; "" otherwise.
	srcFile string
}

// siteContent is every docs page and blog post rendered, plus the search
// index over them and the changelog. It is built once per
// marketing.ContentVersion: once per process, again when the release the
// docs name moves (marketing.SetRelease), and in dev mode
// (marketing.ServeFromDisk) whenever a file changes.
type siteContent struct {
	docs  map[string]siteDoc
	posts map[string]siteDoc
	// searchIndex is the search index JSON; searchVersion its fingerprint,
	// the ?v= that makes its URL cacheable.
	searchIndex   []byte
	searchVersion string
	// version is the marketing.ContentVersion it was built from.
	version string
}

var (
	siteMu      sync.Mutex
	siteCurrent *siteContent
	// siteRenders memoizes the renders by mode, source and body, so a
	// rebuild re-renders only the pages that changed (highlighting every
	// page takes seconds): the one a dev mode edit touched, or the few
	// whose {{release}} moved.
	siteRenders map[string]markdown.SiteDoc
)

func loadSiteContent() *siteContent {
	version := marketing.ContentVersion()
	siteMu.Lock()
	defer siteMu.Unlock()
	if siteCurrent == nil || siteCurrent.version != version {
		siteCurrent = buildSiteContent(renderSite(marketing.DevRoot() != ""))
		siteCurrent.version = version
	}
	return siteCurrent
}

// renderSite renders a page, reusing the last build's render of an
// unchanged one. In dev mode the render is tagged with its source file and
// lines. Called with siteMu held.
func renderSite(dev bool) func(marketing.Page) siteDoc {
	prev := siteRenders
	siteRenders = map[string]markdown.SiteDoc{}
	return func(p marketing.Page) siteDoc {
		key := strconv.FormatBool(dev) + "\x00" + p.Source + "\x00" + strconv.Itoa(p.BodyLine) + "\x00" + p.Body
		doc, ok := prev[key]
		if !ok {
			if dev {
				doc, _ = markdown.RenderSiteDocSource(p.Body, markdown.SiteSource{LineOffset: p.BodyLine - 1, Asset: marketing.AssetSource})
			} else {
				doc, _ = markdown.RenderSiteDoc(p.Body)
			}
		}
		siteRenders[key] = doc
		d := siteDoc{page: p, html: doc.HTML, headings: doc.Headings, readMinutes: readingMinutes(p.Body)}
		if dev {
			d.srcFile = p.Source
		}
		return d
	}
}

// buildSiteContent renders every page with render and indexes them.
func buildSiteContent(render func(marketing.Page) siteDoc) *siteContent {
	c := &siteContent{docs: map[string]siteDoc{}, posts: map[string]siteDoc{}}
	var records []searchRecord
	for _, p := range marketing.Docs() {
		d := render(p)
		c.docs[p.Slug] = d
		records = append(records, searchRecords(d, "docs")...)
	}
	for _, p := range marketing.Blog() {
		d := render(p)
		c.posts[p.Slug] = d
		records = append(records, searchRecords(d, "blog")...)
	}
	records = append(records, changelogSearchRecords(changelog.All())...)
	c.searchIndex, _ = json.Marshal(records)
	sum := sha256.Sum256(c.searchIndex)
	c.searchVersion = hex.EncodeToString(sum[:6])
	return c
}

// siteIslands resolves the islands a docs, blog or changelog page mounts;
// minimap adds the blog minimap.
func (s *Server) siteIslands(minimap bool) views.SiteIslands {
	is := views.SiteIslands{
		BootstrapSrc:   s.bootstrapSrc(),
		SearchSrc:      s.widgetSrc("site-search"),
		SearchIndexURL: "/docs/search-index.json?v=" + loadSiteContent().searchVersion,
	}
	if minimap {
		is.MinimapSrc = s.widgetSrc("site-minimap")
	}
	is.Preloads = s.modulePreloads(is.BootstrapSrc, is.SearchSrc, is.MinimapSrc)
	return is
}

// handleDocsIndex sends /docs (and /docs/) to the first page in reading
// order, as the React site did.
func handleDocsIndex(w http.ResponseWriter, r *http.Request) {
	docs := marketing.Docs()
	if len(docs) == 0 {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	// The query rides along: social short links land here with utm_* tags,
	// and the page they redirect to is where analytics reads them.
	target := views.DocsHomeHref()
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// handleDocsPage serves /docs/<slug>, or the markdown behind a copy
// button: /docs/<slug>.md for one page, /docs/<section>.md for a section.
func (s *Server) handleDocsPage(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "page")
	if name == "" {
		handleDocsIndex(w, r)
		return
	}
	if slug, ok := strings.CutSuffix(name, ".md"); ok {
		md, found := docsMarkdown(slug)
		if !found {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write([]byte(md))
		return
	}
	c := loadSiteContent()
	doc, ok := c.docs[name]
	if !ok {
		s.handleSiteNotFound("docs")(w, r)
		return
	}
	docs := marketing.Docs()
	_, idx, _ := marketing.FindDoc(name)
	p := doc.page
	head, body := splitLeadH1(doc.html)
	d := views.DocsPageData{
		SEO:          docSEO(p),
		Islands:      s.siteIslands(false),
		Nav:          docsNav(p.Slug),
		SectionLabel: marketing.SectionLabel(p.Section),
		Title:        p.Title,
		File:         p.File,
		Date:         siteDisplayDate(p.Date),
		HeadHTML:     head,
		BodyHTML:     body,
		TOC:          siteTOC(doc.headings),
		MarkdownURL:  "/docs/" + p.Slug + ".md",
		SrcFile:      doc.srcFile,
	}
	for _, sec := range d.Nav.Sections {
		if sec.Label == d.SectionLabel && len(sec.Pages) > 0 {
			d.SectionHref = sec.Pages[0].Href
		}
	}
	d.Prev, d.Next = sitePrevNext(docs, idx, "/docs/")
	writeSitePage(w, r, views.DocsPage(d))
}

// docsNav is the Docs card, with the doc at slug current ("" for none).
func docsNav(slug string) views.DocsNav {
	docs := marketing.Docs()
	nav := views.DocsNav{Pages: len(docs)}
	for _, section := range marketing.DocSections {
		sec := views.DocsNavSection{Key: section, Label: marketing.SectionLabel(section), MarkdownURL: "/docs/" + section + ".md"}
		for _, other := range docs {
			if other.Section == section {
				sec.Pages = append(sec.Pages, views.SiteNavLink{Href: "/docs/" + other.Slug, Title: other.Title, Active: other.Slug == slug})
			}
		}
		if len(sec.Pages) > 0 {
			nav.Sections = append(nav.Sections, sec)
		}
	}
	return nav
}

// handleBlogIndex serves /blog, and /blog?tag=<tag>: the posts carrying
// one tag, or a 404 for a tag no post carries. A filtered list is not
// indexed; its canonical URL stays /blog.
func (s *Server) handleBlogIndex(w http.ResponseWriter, r *http.Request) {
	tag := r.URL.Query().Get("tag")
	posts := marketing.Blog()
	d := views.BlogIndexData{
		SEO: views.SiteSEO{
			Title:       "GitStack Blog | Notes from the GitStack team",
			SocialTitle: "GitStack Blog",
			Description: views.BlogIndexDescription,
			Path:        "/blog",
			Feed:        views.BlogFeed,
		},
		Islands: s.siteIslands(false),
		Tag:     tag,
		Tags:    blogTags(posts, tag),
	}
	if tag != "" {
		d.SEO.Robots = "noindex, follow"
	}
	for _, p := range posts {
		if tag != "" && !slices.Contains(p.Tags, tag) {
			continue
		}
		d.Posts = append(d.Posts, views.BlogIndexPost{
			Href:        "/blog/" + p.Slug,
			Title:       p.Title,
			Description: p.Description,
			Date:        siteDisplayDate(p.Date),
			ReadMinutes: loadSiteContent().posts[p.Slug].readMinutes,
			Tags:        p.Tags,
		})
	}
	if tag != "" && len(d.Posts) == 0 {
		s.handleSiteNotFound("blog")(w, r)
		return
	}
	writeSitePage(w, r, views.BlogIndex(d))
}

// blogTags is the blog index's Tags card: All posts, then every tag by
// how many posts carry it (most first, then by name), current marked.
func blogTags(posts []marketing.Page, current string) []views.BlogTag {
	counts := map[string]int{}
	var tags []string
	for _, p := range posts {
		for _, t := range p.Tags {
			if counts[t] == 0 {
				tags = append(tags, t)
			}
			counts[t]++
		}
	}
	sort.SliceStable(tags, func(i, j int) bool {
		if counts[tags[i]] != counts[tags[j]] {
			return counts[tags[i]] > counts[tags[j]]
		}
		return tags[i] < tags[j]
	})
	out := []views.BlogTag{{Label: "All posts", Href: "/blog", Count: len(posts), Active: current == ""}}
	for _, t := range tags {
		out = append(out, views.BlogTag{Label: t, Href: views.BlogTagHref(t), Count: counts[t], Active: t == current})
	}
	return out
}

// handleBlogPost serves /blog/<slug>, or the post's markdown behind its
// copy button at /blog/<slug>.md. A renamed post's old slug redirects to
// the new one.
func (s *Server) handleBlogPost(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	if name, ok := strings.CutSuffix(slug, ".md"); ok {
		p, _, found := marketing.FindPost(name)
		if !found {
			if p, ok := marketing.FindPostAlias(name); ok {
				http.Redirect(w, r, "/blog/"+p.Slug+".md", http.StatusMovedPermanently)
				return
			}
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write([]byte(postMarkdown(p)))
		return
	}
	doc, ok := loadSiteContent().posts[slug]
	if !ok {
		if p, ok := marketing.FindPostAlias(slug); ok {
			http.Redirect(w, r, "/blog/"+p.Slug, http.StatusMovedPermanently)
			return
		}
		s.handleSiteNotFound("blog")(w, r)
		return
	}
	posts := marketing.Blog()
	_, idx, _ := marketing.FindPost(slug)
	p := doc.page
	head, body := splitLeadH1(doc.html)
	toc := siteTOC(doc.headings)
	d := views.BlogPostData{
		SEO:         postSEO(p),
		Islands:     s.siteIslands(true),
		Title:       p.Title,
		Slug:        p.Slug,
		File:        p.File,
		Tags:        p.Tags,
		Description: p.Description,
		Date:        siteDisplayDate(p.Date),
		ReadMinutes: doc.readMinutes,
		Author:      p.Author,
		HeadHTML:    head,
		BodyHTML:    body,
		TOC:         toc,
		// Contents first; the map only when there are no headings to list.
		MapFirst:    len(toc) == 0,
		MarkdownURL: "/blog/" + p.Slug + ".md",
		SrcFile:     doc.srcFile,
	}
	for _, other := range posts {
		d.Posts = append(d.Posts, views.SiteNavLink{Href: "/blog/" + other.Slug, Title: other.Title, Date: other.Date, Active: other.Slug == p.Slug})
	}
	d.Prev, d.Next = sitePrevNext(posts, idx, "/blog/")
	writeSitePage(w, r, views.BlogPost(d))
}

// handleSiteNotFound serves the site's 404 page for an unknown docs or
// blog address. The React site sent these back to the section index in
// the browser; a real 404 tells crawlers the page is gone. A known page
// with a trailing slash (/docs/<slug>/, which the React site served from
// its prerendered <slug>/index.html) moves for good to its address without
// the slash, and a missing .md (the copy buttons' raw markdown) is a plain
// 404 like any raw-text miss.
func (s *Server) handleSiteNotFound(section string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if section == "docs" && r.URL.Path == "/docs/" {
			handleDocsIndex(w, r)
			return
		}
		if section == "blog" && r.URL.Path == "/blog/" {
			http.Redirect(w, r, "/blog", http.StatusFound)
			return
		}
		if trimmed, ok := strings.CutSuffix(r.URL.Path, "/"); ok && sitePageExists(section, strings.TrimPrefix(trimmed, "/"+section+"/")) {
			if r.URL.RawQuery != "" {
				trimmed += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, trimmed, http.StatusMovedPermanently)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".md") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "private, no-cache")
		w.WriteHeader(http.StatusNotFound)
		_ = views.SiteNotFound(views.SiteNotFoundData{Section: section, Islands: s.siteIslands(false)}).Render(r.Context(), w)
	}
}

// sitePageExists reports whether slug names a docs page (section "docs")
// or a blog post (section "blog").
func sitePageExists(section, slug string) bool {
	var ok bool
	if section == "docs" {
		_, _, ok = marketing.FindDoc(slug)
	} else {
		_, _, ok = marketing.FindPost(slug)
	}
	return ok
}

// docsMarkdown is the markdown a copy button puts on the clipboard: a
// doc's source comment and body for a doc slug, or every doc in a section
// under one heading, separated by thematic breaks, for a section name.
func docsMarkdown(name string) (string, bool) {
	if p, _, ok := marketing.FindDoc(name); ok {
		return docMarkdown(p), true
	}
	for _, section := range marketing.DocSections {
		if section != name {
			continue
		}
		var parts []string
		for _, p := range marketing.Docs() {
			if p.Section == section {
				parts = append(parts, docMarkdown(p))
			}
		}
		return "# GitStack " + marketing.SectionLabel(section) + "\n\n" + strings.Join(parts, "\n---\n\n"), true
	}
	return "", false
}

// postMarkdown is one blog post as markdown, the same shape as docMarkdown:
// its source URL as an HTML comment, then the body.
func postMarkdown(p marketing.Page) string {
	return "<!-- source: " + views.SiteOrigin + "/blog/" + p.Slug + " -->\n\n" + strings.TrimSpace(p.Body) + "\n"
}

// docMarkdown is one doc as markdown: its source URL as an HTML comment,
// invisible when rendered but kept when pasted, then the body.
func docMarkdown(p marketing.Page) string {
	return "<!-- source: " + views.SiteOrigin + "/docs/" + p.Slug + " -->\n\n" + strings.TrimSpace(p.Body) + "\n"
}

// siteTOC is a page's "On this page" list: its h2s.
func siteTOC(headings []markdown.SiteHeading) []views.SiteTOCEntry {
	var out []views.SiteTOCEntry
	for _, h := range headings {
		if h.Level == 2 {
			out = append(out, views.SiteTOCEntry{ID: h.ID, Text: h.Text})
		}
	}
	return out
}

// sitePrevNext links the pages before and after pages[idx].
func sitePrevNext(pages []marketing.Page, idx int, base string) (prev, next *views.SiteNavLink) {
	link := func(p marketing.Page) *views.SiteNavLink {
		l := &views.SiteNavLink{Href: base + p.Slug, Title: p.Title}
		if p.Section != "" {
			l.Section = marketing.SectionLabel(p.Section)
		}
		return l
	}
	if idx > 0 {
		prev = link(pages[idx-1])
	}
	if idx >= 0 && idx < len(pages)-1 {
		next = link(pages[idx+1])
	}
	return prev, next
}

// readingWPM is the reading speed a post's reading time assumes, in words
// a minute.
const readingWPM = 230

var (
	// mdImage is an image (alt text and all), which a reader looks at
	// rather than reads; mdLink a link, whose URL nobody reads.
	mdImage = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	mdLink  = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
)

// readingMinutes is the "N min read" in a post's byline: the markdown
// body's words at readingWPM, rounded, at least 1. Prose counts in full
// (link text without its URL; images not at all) and code in fences counts
// half, since a reader skims it.
func readingMinutes(body string) int {
	var prose, code int
	fence := ""
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			} else {
				code += countWords(trimmed)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		line = mdImage.ReplaceAllString(line, "")
		prose += countWords(mdLink.ReplaceAllString(line, "$1"))
	}
	return max(1, int(math.Round(float64(prose+code/2)/readingWPM)))
}

// countWords counts the whitespace-separated runs in s holding a letter or
// a digit, so markdown punctuation (#, -, >, |) is not a word.
func countWords(s string) int {
	n := 0
	for _, f := range strings.Fields(s) {
		if strings.IndexFunc(f, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) >= 0 {
			n++
		}
	}
	return n
}

// siteDisplayDate is a YYYY-MM-DD date as the pages show it, e.g. "Jul
// 17, 2026"; "" for "".
func siteDisplayDate(date string) string {
	if date == "" {
		return ""
	}
	t, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return date
	}
	return t.Format("Jan 2, 2006")
}

// splitLeadH1 splits rendered site markdown after its leading h1, so a
// post's description and byline can sit between the title and the body.
// Without a leading h1, head is "".
func splitLeadH1(html string) (head, body string) {
	trimmed := strings.TrimLeft(html, " \n")
	if !strings.HasPrefix(trimmed, "<h1") {
		return "", html
	}
	end := strings.Index(trimmed, "</h1>")
	if end < 0 {
		return "", html
	}
	end += len("</h1>")
	return trimmed[:end], trimmed[end:]
}
