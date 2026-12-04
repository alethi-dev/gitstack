package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/a-h/templ"
	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/changelog"
	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
	"github.com/alethi-dev/gitstack/marketing"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The public site's templ pages: the homepage (site_home.go), /changelog
// (with its RSS feed), the legal pages, and the docs and blog
// (site_docs.go).

// registerSiteRoutes mounts the site pages. Each path is registered
// exactly, so it outranks the /{ns} and /{ns}/{name} patterns below it
// (chi matches static segments first). /changelog claims only the exact
// path: a /changelog/* pattern would shadow the repos of a namespace named
// "changelog", and entries are #anchors on the one page.
//
// Only the hosted service serves the site (Options.Hosted); a self-host
// mounts / alone (handleRoot).
func (s *Server) registerSiteRoutes(r chi.Router) {
	r.Get("/", s.handleRoot)
	if !s.opts.Hosted {
		return
	}
	s.registerHomeRoutes(r)
	r.Get("/changelog", s.sitePage(s.handleChangelogPage))
	r.Get("/changelog.xml", s.handleChangelogFeed)
	for _, p := range views.LegalPages {
		r.Get(p.Path, s.sitePage(s.legalPageHandler(p)))
	}
	s.registerDocsRoutes(r)
	r.Get("/go/{code}", s.handleShortLink)
}

// withSiteBase points the console's links to the public site at
// views.SiteOrigin on a server that does not serve it (views.SiteHref).
func (s *Server) withSiteBase(next http.Handler) http.Handler {
	if s.opts.Hosted {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(views.WithSiteBase(r.Context(), views.SiteOrigin)))
	})
}

// handleShortLink forwards a social post's short link, /go/<code>, to its
// tagged site page (marketing/links.txt). The landing URL keeps the utm_*
// tags, so the page view and a sign-in from it are attributed as if the
// post had linked the long URL. An unknown code goes to the homepage. 302,
// not 301: a cached permanent redirect could never be corrected.
func (s *Server) handleShortLink(w http.ResponseWriter, r *http.Request) {
	target, ok := marketing.ShortLink(chi.URLParam(r, "code"))
	if !ok {
		target = "/"
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// sitePage wraps a site page handler with what SiteLayout reads from the
// context: the viewer's handle for the nav's Console link, the request's
// campaign tags for og:url, the landing attribution its Sign up and Sign in
// links carry, and the analytics config. Unlike page it skips the console's nav data (no top
// bar here), so an anonymous page view costs no store reads beyond the
// session lookup.
func (s *Server) sitePage(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, _, signedIn := s.currentUser(r)
		ctx := views.WithSignedIn(r.Context(), signedIn)
		if signedIn {
			ctx = views.WithSiteHandle(ctx, u.Handle)
		}
		ctx = views.WithShareCampaign(ctx, analytics.UTMQuery(r.URL.Query()))
		ctx = views.WithSiteLanding(ctx, analytics.LandingAttribution(r))
		ctx = views.WithLoginNext(ctx, r.URL.RequestURI())
		ctx = views.WithSiteSourceStars(ctx, s.siteSourceStars(ctx))
		if key := s.opts.AhrefsAnalyticsKey; key != "" {
			ctx = views.WithAhrefsKey(ctx, key)
			allowConnect(w.Header(), views.AhrefsOrigin)
		}
		if s.opts.Analytics.Enabled() {
			info := views.AnalyticsInfo{
				Key:   s.opts.Analytics.Key(),
				Src:   s.widgetSrc("analytics"),
				Route: routePattern(r),
			}
			if signedIn {
				info.UserULID = u.ULID
				info.UserHandle = u.Handle
			} else {
				info.Country = analytics.VisitorCountry(r)
			}
			ctx = views.WithAnalytics(ctx, info)
		}
		next(w, r.WithContext(ctx))
	}
}

// allowConnect adds origin to the response's connect-src, so a third-party
// script the page loads can send its beacons home. The global policy always
// carries connect-src 'self'; without one there is nothing to amend.
func allowConnect(h http.Header, origin string) {
	if cur := h.Get("Content-Security-Policy"); strings.Contains(cur, "connect-src 'self'") {
		h.Set("Content-Security-Policy", strings.Replace(cur, "connect-src 'self'", "connect-src 'self' "+origin, 1))
	}
}

// writeSitePage renders a site page. The page carries the viewer's theme
// and session state, so it is private and revalidated on every visit:
// served from a cache, a page loaded after a theme switch or a sign-in
// would show the old one.
func writeSitePage(w http.ResponseWriter, r *http.Request, page templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-cache")
	_ = page.Render(r.Context(), w)
}

// legalPageHandler serves one legal page, with the search island the bar's
// search trigger opens.
func (s *Server) legalPageHandler(p views.LegalPageData) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeSitePage(w, r, views.LegalPage(p, s.siteIslands(false)))
	}
}

// handleChangelogPage serves /changelog.
func (s *Server) handleChangelogPage(w http.ResponseWriter, r *http.Request) {
	d := changelogPage(s.opts.Changelog, s.changelogBodies())
	d.Docs = docsNav("")
	d.Docs.ChangelogActive = true
	d.Islands = s.siteIslands(false)
	writeSitePage(w, r, views.ChangelogPage(d))
}

// changelogBodies returns each entry's body rendered for the site, by
// slug, rendered once: the entries are fixed for the process's life. The
// bodies all land on one page, so their heading ids come from one registry
// that already holds the page's own anchors (entry slugs, gs-<version>).
func (s *Server) changelogBodies() map[string]string {
	s.changelogBodiesOnce.Do(func() {
		s.changelogBodyHTML = make(map[string]string, len(s.opts.Changelog))
		reserved := []string{"stack-logo-top"}
		for _, e := range s.opts.Changelog {
			reserved = append(reserved, e.Slug, changelogDayID(e))
			if v := changelogVersion(e); v != "" {
				reserved = append(reserved, "gs-"+v)
			}
		}
		ids := markdown.NewSiteIDs(reserved...)
		for _, e := range s.opts.Changelog {
			html, err := markdown.RenderSiteWith(e.Body, ids)
			if err != nil {
				continue
			}
			s.changelogBodyHTML[e.Slug] = html
		}
	})
	return s.changelogBodyHTML
}

// changelogPage builds the /changelog page from entries (newest first):
// one card per day, each naming the gs releases whose newest entry it
// holds.
func changelogPage(entries []changelog.Entry, bodies map[string]string) views.ChangelogPageData {
	anchored := map[string]bool{}
	var d views.ChangelogPageData
	for _, e := range entries {
		pe := views.ChangelogPageEntry{
			Slug:      e.Slug,
			Title:     e.Title,
			Summary:   e.Summary,
			BodyHTML:  bodies[e.Slug],
			Web:       e.Web(),
			CLI:       e.CLI(),
			GSVersion: changelogVersion(e),
			Fix:       e.Fix,
			Link:      e.Link,
			LinkLabel: e.LinkLabel,
		}
		if n := len(d.Days); n == 0 || d.Days[n-1].ISODate != e.DateString() {
			d.Days = append(d.Days, views.ChangelogDay{
				ID:      changelogDayID(e),
				ISODate: e.DateString(),
				Date:    e.Date.Format("Jan 2, 2006"),
			})
		}
		day := &d.Days[len(d.Days)-1]
		// The newest entry of each gs release also answers to gs-<version>,
		// which the gs upgrade nudge links to; its day shipped the release.
		if v := pe.GSVersion; v != "" && !anchored[v] {
			anchored[v] = true
			pe.VersionAnchor = "gs-" + v
			day.Releases = append(day.Releases, v)
		}
		day.Entries = append(day.Entries, pe)
	}
	return d
}

// changelogDayID is the anchor of the day card holding e.
func changelogDayID(e changelog.Entry) string {
	return "day-" + e.DateString()
}

// changelogVersion is the gs release an entry names: its gs_version, except
// on a web-only entry, which ships in no release.
func changelogVersion(e changelog.Entry) string {
	if !e.CLI() {
		return ""
	}
	return e.GSVersion
}

// handleChangelogFeed serves /changelog.xml, the changelog's RSS feed. Its
// item links and guids are the entries' /changelog#<slug> URLs on
// views.SiteOrigin, the same ones the feed has always carried, so readers
// don't see old entries as new.
func (s *Server) handleChangelogFeed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write([]byte(changelogRSS(s.opts.Changelog)))
}

// changelogRSS renders the feed. It is written out by hand, line for line
// the document the marketing build used to emit.
func changelogRSS(entries []changelog.Entry) string {
	esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
	date := func(e changelog.Entry) string { return e.Date.UTC().Format(http.TimeFormat) }
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom">` + "\n")
	b.WriteString("  <channel>\n")
	b.WriteString("    <title>GitStack Changelog</title>\n")
	b.WriteString("    <link>" + views.SiteOrigin + "/changelog</link>\n")
	b.WriteString("    <description>" + esc(views.ChangelogDescription) + "</description>\n")
	b.WriteString("    <language>en-us</language>\n")
	b.WriteString(`    <atom:link href="` + views.SiteOrigin + `/changelog.xml" rel="self" type="application/rss+xml" />` + "\n")
	if len(entries) > 0 {
		b.WriteString("    <lastBuildDate>" + date(entries[0]) + "</lastBuildDate>\n")
	}
	for _, e := range entries {
		link := views.SiteOrigin + "/changelog#" + e.Slug
		title := e.Title
		if v := changelogVersion(e); v != "" {
			title += " (gs " + v + ")"
		}
		category := "web"
		switch e.Surface {
		case changelog.SurfaceCLI:
			category = "cli"
		case changelog.SurfaceBoth:
			category = "web, cli"
		}
		b.WriteString("    <item>\n")
		b.WriteString("      <title>" + esc(title) + "</title>\n")
		b.WriteString("      <link>" + esc(link) + "</link>\n")
		b.WriteString(`      <guid isPermaLink="true">` + esc(link) + "</guid>\n")
		b.WriteString("      <description>" + esc(e.Summary) + "</description>\n")
		b.WriteString("      <pubDate>" + date(e) + "</pubDate>\n")
		b.WriteString("      <category>" + category + "</category>\n")
		b.WriteString("    </item>\n")
	}
	b.WriteString("  </channel>\n")
	b.WriteString("</rss>\n")
	return b.String()
}

// siteSourceStars is the GitHub star count of GitStack's own repository
// (alethi-dev/gitstack), for the site's source links: the count its GitHub
// link records, once GitHub lists it as public. A server without that repo
// (any self-hosted one) gets 0, and the link shows no count. The registry
// read is memoized, so a site page view stays cheap.
func (s *Server) siteSourceStars(ctx context.Context) int {
	if s.opts.Repos == nil {
		return 0
	}
	rec, ok := s.opts.Repos.Get(ctx, "alethi-dev", "gitstack")
	if !ok || rec == nil {
		return 0
	}
	return githubRepoStars(rec.GitHubLink)
}
