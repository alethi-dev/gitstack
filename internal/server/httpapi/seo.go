package httpapi

import (
	"encoding/xml"
	"net/http"
	"net/url"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/marketing"
)

// The crawler surface: /robots.txt and /sitemap.xml. Both are part of the
// anonymous marketing surface (mounted in registerMarketingRoutes); a
// self-host serves robots.txt without the Sitemap line, and no sitemap. The
// sitemap lists only pages we curate: the marketing/legal pages, docs,
// blog, and the public demo repos' home pages. User repos stay out on
// purpose: a sitemap entry vouches for a page, which would hand ranking to
// empty or spam repos, and listing them all would scan every repo on each
// anonymous request. Public user repos are still crawlable through links.

// publicBaseURL returns the canonical absolute base for crawler-facing
// URLs: the configured PublicURL when set (already trailing-slash
// trimmed), otherwise reconstructed from the request so self-hosted
// servers without GITSTACK_PUBLIC_URL still emit working URLs.
func (s *Server) publicBaseURL(r *http.Request) string {
	if s.cfg != nil && s.cfg.PublicURL != "" {
		return s.cfg.PublicURL
	}
	scheme := "http"
	if isSecureRequest(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// robotsRules keeps crawlers on the indexable surface (marketing, docs,
// blog, repo home pages, reviews) and off the crawl traps: query-string
// variants (history pagination, filters, diff bases), every commit and
// every rev × path of the code browser, htmx fragments, and signed-in-only
// pages. Code is already crawlable on the GitHub mirrors. Wildcards follow
// RFC 9309 matching (longest rule wins), so the /static/ Allow beats /*?
// and keeps the ?v= asset URLs fetchable for rendering, and /*?utm_ keeps
// social posts' tagged links (and the /go/ short links that redirect to
// them) open to the link-preview bots, which honor robots.txt. Single-segment
// app pages are anchored with $ so they don't shadow namespaces that
// share a prefix (/buy vs /buyer).
const robotsRules = `User-agent: *
Allow: /static/
Allow: /assets/
Allow: /*?utm_
Disallow: /*?
Disallow: /api/
Disallow: /_ingest/
Disallow: /_feedback
Disallow: /auth/
Disallow: /login$
Disallow: /login/
Disallow: /-/
Disallow: /dashboard$
Disallow: /settings$
Disallow: /settings/
Disallow: /admin$
Disallow: /admin/
Disallow: /buy$
Disallow: /buy/
Disallow: /*.git/
Disallow: /*/-/
Disallow: /*/*/history
Disallow: /*/*/commits
Disallow: /*/*/commit/
Disallow: /*/*/tree/
Disallow: /*/*/blob/
Disallow: /*/*/branches/
Disallow: /*/*/stacks
Disallow: /*/*/issues
Disallow: /*/*/settings

User-agent: MJ12bot
Disallow: /
`

func (s *Server) handleRobotsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	body := robotsRules
	if s.hosted() {
		body += "\nSitemap: " + s.publicBaseURL(r) + "/sitemap.xml\n"
	}
	_, _ = w.Write([]byte(body))
}

type sitemapURL struct {
	Loc string `xml:"loc"`
}

type sitemapURLSet struct {
	XMLName xml.Name     `xml:"urlset"`
	Xmlns   string       `xml:"xmlns,attr"`
	URLs    []sitemapURL `xml:"url"`
}

func (s *Server) handleSitemapXML(w http.ResponseWriter, r *http.Request) {
	base := s.publicBaseURL(r)
	set := sitemapURLSet{
		Xmlns: "http://www.sitemaps.org/schemas/sitemap/0.9",
		URLs: []sitemapURL{
			{Loc: base + "/"},
			{Loc: base + "/terms"},
			{Loc: base + "/terms/changelog"},
			{Loc: base + "/privacy"},
			{Loc: base + "/dmca"},
			{Loc: base + "/changelog"},
		},
	}
	// Docs pages and blog posts, from the content the marketing package
	// embeds. /docs itself stays out: it redirects to the first doc, and a
	// sitemap lists only final URLs.
	for _, doc := range marketing.Docs() {
		set.URLs = append(set.URLs, sitemapURL{Loc: base + "/docs/" + url.PathEscape(doc.Slug)})
	}
	if posts := marketing.Blog(); len(posts) > 0 {
		set.URLs = append(set.URLs, sitemapURL{Loc: base + "/blog"})
		for _, post := range posts {
			set.URLs = append(set.URLs, sitemapURL{Loc: base + "/blog/" + url.PathEscape(post.Slug)})
		}
	}
	demos, err := s.repos.ListByNamespace(r.Context(), demoseed.Namespace)
	if err != nil {
		log.WarnContext(r.Context(), "sitemap: list demo repos", "err", err)
	}
	for _, repo := range demos {
		if repo.Visibility != registry.VisibilityPublic {
			continue
		}
		set.URLs = append(set.URLs, sitemapURL{
			Loc: base + "/" + url.PathEscape(repo.Namespace) + "/" + url.PathEscape(repo.Name),
		})
	}

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write([]byte(xml.Header))
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	_ = enc.Encode(set)
	_, _ = w.Write([]byte("\n"))
}
