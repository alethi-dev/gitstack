package views

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/alethi-dev/gitstack/marketing"
	"github.com/alethi-dev/gitstack/ui/theme"
)

// The public site (the homepage, docs, blog, /changelog and the legal pages)
// renders through SiteLayout in
// site_layout.templ: SiteHead for the <head>, then the page's own body, which
// usually starts with SiteNav and ends with SiteFooter (site_chrome.templ).
// Its stylesheet is ui/styles/site.css and its page script ui/static/site.js.

// DocsHomeHref is the first docs page, the one /docs redirects to. Links
// name it directly so readers and crawlers skip the redirect; "/docs" when
// there are no docs.
func DocsHomeHref() string {
	if docs := marketing.Docs(); len(docs) > 0 {
		return "/docs/" + docs[0].Slug
	}
	return "/docs"
}

type siteBaseKey struct{}

// WithSiteBase sets where SiteHref points the console's links to the
// public site (docs, the changelog, pricing): "" on the hosted service,
// which serves the site itself, and SiteOrigin on a self-host, which does
// not (GITSTACK_HOSTED).
func WithSiteBase(ctx context.Context, base string) context.Context {
	return context.WithValue(ctx, siteBaseKey{}, base)
}

// SiteHref is path (e.g. "/docs/limits") on the public site, as the
// console links it: relative where this server serves the site, on
// SiteOrigin where it does not (WithSiteBase). A path that is not
// server-relative is returned as it is.
func SiteHref(ctx context.Context, path string) string {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return path
	}
	return SiteBase(ctx) + path
}

// SiteBase is the origin SiteHref puts before a path: "" or SiteOrigin.
func SiteBase(ctx context.Context) string {
	base, _ := ctx.Value(siteBaseKey{}).(string)
	return base
}

// SiteOrigin is the canonical origin of the public site. Canonical links,
// Open Graph URLs and RSS links name it whatever host served the page, as
// the React site did, so feed item ids stay stable.
const SiteOrigin = "https://gitstack.sh"

// SiteDefaultImage is the share card for pages without their own.
const SiteDefaultImage = SiteOrigin + "/og-default.png"

// SiteSEO is the per-page part of SiteHead: the tags crawlers and link
// previews read.
type SiteSEO struct {
	// Title is the full <title>, e.g. "Changelog | GitStack".
	Title string
	// SocialTitle is og:title and twitter:title; "" uses Title.
	SocialTitle string
	Description string
	// Path is the page's canonical path on SiteOrigin, e.g. "/changelog".
	Path string
	// Type is og:type; "" is "website".
	Type string
	// Image is the absolute share card URL; "" is SiteDefaultImage.
	Image string
	// Robots is the robots meta; "" omits it.
	Robots string
	// Article adds the article:* tags (docs pages and blog posts).
	Article *SiteArticle
	// JSONLD is marshaled into an application/ld+json block when non-nil.
	JSONLD any
	// Feed adds the RSS <link rel="alternate">.
	Feed *SiteFeed
	// Fonts are extra font files (ui/static/fonts names) to preload, for
	// faces the page shows above the fold.
	Fonts []string
}

// SiteArticle is the article:* Open Graph group.
type SiteArticle struct {
	Published string // YYYY-MM-DD
	Modified  string // YYYY-MM-DD
	Author    string
	Section   string
	Tags      []string
	// TwitterCreator is a twitter:creator handle, "" for none.
	TwitterCreator string
}

// SiteFeed is an RSS feed the page advertises.
type SiteFeed struct {
	Title string
	URL   string // absolute
}

func (s SiteSEO) socialTitle() string {
	if s.SocialTitle != "" {
		return s.SocialTitle
	}
	return s.Title
}

// author is the author meta: the article's byline (a blog post's author),
// else GitStack.
func (s SiteSEO) author() string {
	if s.Article != nil && s.Article.Author != "" {
		return s.Article.Author
	}
	return "GitStack"
}

func (s SiteSEO) ogType() string {
	if s.Type != "" {
		return s.Type
	}
	return "website"
}

func (s SiteSEO) image() string {
	if s.Image != "" {
		return s.Image
	}
	return SiteDefaultImage
}

// jsonLD is the page's structured data as a complete script element. The
// JSON is marshaled with HTML escaping on, so a "</script>" in a title
// cannot end the element early.
func (s SiteSEO) jsonLD() string {
	if s.JSONLD == nil {
		return ""
	}
	b, err := json.Marshal(s.JSONLD)
	if err != nil {
		return ""
	}
	return `<script type="application/ld+json">` + string(b) + `</script>`
}

type siteHandleCtxKey struct{}

// WithSiteHandle returns a ctx carrying the signed-in viewer's handle for
// the site nav, which swaps Sign in for a Console link to /<handle>. ""
// (or no call) renders the signed-out nav.
func WithSiteHandle(ctx context.Context, handle string) context.Context {
	return context.WithValue(ctx, siteHandleCtxKey{}, handle)
}

func siteHandleFrom(ctx context.Context) string {
	h, _ := ctx.Value(siteHandleCtxKey{}).(string)
	return h
}

type siteSourceStarsCtxKey struct{}

// WithSiteSourceStars returns a ctx carrying the GitHub star count of
// GitStack's own repository, which the site's source links show. 0 (or no
// call) shows the GitHub link without a count.
func WithSiteSourceStars(ctx context.Context, stars int) context.Context {
	return context.WithValue(ctx, siteSourceStarsCtxKey{}, stars)
}

func siteSourceStarsFrom(ctx context.Context) int {
	n, _ := ctx.Value(siteSourceStarsCtxKey{}).(int)
	return n
}

type siteLandingCtxKey struct{}

// WithSiteLanding returns a ctx carrying the landing visit's attribution
// as an encoded query (analytics.LandingAttribution): its utm_* tags, or
// ref=<referring domain> for an untagged visit from another site. "" (or
// no call) leaves the site's sign-in links bare.
func WithSiteLanding(ctx context.Context, query string) context.Context {
	return context.WithValue(ctx, siteLandingCtxKey{}, query)
}

// siteSignupHref is the target of the site's Sign up links: /signup
// carrying the landing visit's attribution, which /signup forwards to
// whichever method the visitor picks (a passkey, GitHub, or the server's
// OIDC provider) for the signup event. The site keeps no cookies, so the
// link is what carries it. When nobody can sign up, /signup sends the
// visitor on to /login with the reason. Sign in links use LoginHref, which
// also brings the visitor back to the page.
func siteSignupHref(ctx context.Context) string {
	if q := siteLandingFrom(ctx); q != "" {
		return "/signup?" + q
	}
	return "/signup"
}

func siteLandingFrom(ctx context.Context) string {
	q, _ := ctx.Value(siteLandingCtxKey{}).(string)
	return q
}

// siteHomeHref points a link at a homepage section ("/#pricing") somewhere
// a signed-in viewer reaches it: / sends them to their console, so for them
// it is /marketing, the homepage for everyone. Other hrefs pass through.
func siteHomeHref(ctx context.Context, href string) string {
	if strings.HasPrefix(href, "/#") && siteHandleFrom(ctx) != "" {
		return "/marketing" + href[1:]
	}
	return href
}

// The theme-color meta's values: the site bar's surface,
// --color-console-bg-1, in each theme (dark in ui/styles/theme.css, light
// in base.css's [data-theme="light"] block). TestSiteHead_ThemeColor
// checks them against those files.
const (
	siteThemeColorDark  = "#161a21"
	siteThemeColorLight = "#f4f6f9"
)

// siteThemeColor is the theme-color for the page's theme.
func siteThemeColor(ctx context.Context) string {
	if theme.FromContext(ctx) == theme.Light {
		return siteThemeColorLight
	}
	return siteThemeColorDark
}

// siteButtonClass styles a site button as the console's (ui/styles/
// buttons.css) in the site's sans face: the filled blue primary, the one
// main action of a section, or the raised secondary for everything else.
// large is the homepage's 40px call to action; extra adds utilities.
func siteButtonClass(primary, large bool, extra string) string {
	c := "gs-btn font-sans"
	if primary {
		c += " gs-btn-primary"
	} else {
		c += " gs-btn-secondary"
	}
	if large {
		c += " h-10 px-[18px] text-[13.5px]"
	}
	if extra != "" {
		c += " " + extra
	}
	return c
}
