// Package ui exposes embedded build artifacts produced by
// `mage ui build` (templ-generated Go is compiled normally; vite emits
// JS/CSS into static/dist/ and is embedded here). Importers use
// ui.StaticFS for static-asset serving via ui/server/assets.go.
//
// The embed lives at this package level (not under ui/server) so the
// go:embed directive can use a path relative to the package directory
// without a leading "..". Go's embed package rejects "..".
package ui

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"strings"
)

// StaticFS contains everything vite emits into ui/static/dist/. On a
// fresh clone the directory contains only .gitkeep; that's fine —
// go:embed succeeds and downstream FileServer handlers just 404 until
// the first `mage ui build`.
//
//go:embed all:static/dist
var StaticFS embed.FS

// appCSSFS holds the Tailwind-built base stylesheet at static/css/app.css.
// Like the vite bundle under static/dist, this file is a generated artifact
// (`bun run build:css`, run as part of `mage ui build`) that is gitignored,
// not committed — the build writes it and the embed picks it up at compile
// time. On a fresh clone the directory holds only .gitkeep, so the embed
// still succeeds and AppCSS returns "" until the first build.
//
//go:embed all:static/css
var appCSSFS embed.FS

// AppCSS returns the Tailwind-built base stylesheet served at /static/app.css.
// ui/server appends the chroma syntax-highlighting rules at serve time so the
// two stay in sync with the highlighter's emitted classes. It is "" before the
// first `mage ui build` in a given checkout, in which case the served
// stylesheet carries only those appended rules.
//
// Its @font-face URLs carry the fonts' ?v= fingerprints (see FontURL), so a
// versioned stylesheet always points at versioned, immutably cached fonts.
func AppCSS() string {
	b, err := appCSSFS.ReadFile("static/css/app.css")
	if err != nil {
		return ""
	}
	css := string(b)
	for _, name := range fontNames() {
		css = strings.ReplaceAll(css, "/static/fonts/"+name, FontURL(name))
	}
	return css
}

// ReviewCSS returns the Tailwind-built review-surface stylesheet (review
// chrome, diff viewer, comment threads) served at /static/review.css. It is
// split out of AppCSS so pages that never render those surfaces don't ship
// them; only the pages that do link it (views.ReviewStylesheet). Built by the
// same `bun run build:css` into the same gitignored static/css directory, so
// it is likewise "" before the first build.
func ReviewCSS() string {
	b, err := appCSSFS.ReadFile("static/css/review.css")
	if err != nil {
		return ""
	}
	return string(b)
}

// SiteCSS returns the Tailwind-built public-site stylesheet (the site nav
// and footer, /changelog, the legal pages) served at /static/site.css. The
// site pages link it after app.css (views.SiteHead); console pages never
// load it. Built by the same `bun run build:css` into the same gitignored
// static/css directory, so it is "" before the first build. Like AppCSS, its
// @font-face URLs carry the fonts' ?v= fingerprints.
func SiteCSS() string {
	b, err := appCSSFS.ReadFile("static/css/site.css")
	if err != nil {
		return ""
	}
	css := string(b)
	for _, name := range fontNames() {
		css = strings.ReplaceAll(css, "/static/fonts/"+name, FontURL(name))
	}
	return css
}

// FontsFS contains the self-hosted woff2 faces served at
// /static/fonts/*.woff2: IBM Plex Sans + Mono, referenced by @font-face
// rules in app.css for the console-style UI surfaces, and Inter Tight, the
// public site's display face (site.css). The files are subset to the
// characters the UI renders; see ui/scripts/subset-fonts.sh.
//
//go:embed static/fonts
var FontsFS embed.FS

// fontNames lists the file names under static/fonts.
func fontNames() []string {
	entries, err := FontsFS.ReadDir("static/fonts")
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names
}

// FontURL returns the versioned URL of the font static/fonts/<name>, e.g.
// "/static/fonts/IBMPlexSans-Regular.woff2?v=0123456789ab". A <link
// rel=preload> must use exactly this URL to be reused by app.css.
func FontURL(name string) string {
	return AssetURL("fonts/" + name)
}

// minFS holds the build's minified copies of the hand-written page scripts
// below, written to static/min/ by ui/scripts/minify-static.mjs (part of
// `bun run build`). Like static/dist and static/css it is a gitignored build
// artifact; on a fresh clone the directory holds only .gitkeep and every
// script is served from its readable source.
//
//go:embed all:static/min
var minFS embed.FS

// minified returns the build's minified copy of the page script at
// static/<name> when it was built from exactly src (its first line records
// the source digest), else src itself. The digest check keeps a stale
// artifact, left by editing a script without rerunning the build, from
// serving old behavior.
func minified(name, src string) string {
	return minifiedFrom(minFS, name, src)
}

func minifiedFrom(fsys fs.FS, name, src string) string {
	b, err := fs.ReadFile(fsys, "static/min/"+name)
	if err != nil {
		return src
	}
	header, body, ok := strings.Cut(string(b), "\n")
	sum := sha256.Sum256([]byte(src))
	if !ok || header != "/*src:"+hex.EncodeToString(sum[:])[:16]+"*/" {
		return src
	}
	return body
}

// ShellJS is the page-shell behavior script served at /static/shell.js.
// Contains htmx CSRF wiring, body-class sync, console transitions, and
// feedback FAB logic — shared by every SSR page.
//
//go:embed static/shell.js
var ShellJS string

// GitHubCardsJS is the auth/install popup orchestration for the GitHub
// Create/Import cards, served at /static/github-cards.js and referenced
// with a plain <script src> from inside each card (repos_github.templ).
// External + same-origin, so it runs under CSP script-src 'self' with no
// nonce, and htmx re-executes it whenever a card is swapped in.
//
//go:embed static/github-cards.js
var GitHubCardsJS string

// SubscribeJS is the email list's signup forms (the /login page's
// waitlist and the box at the end of every blog post), served at
// /static/subscribe.js and referenced with a plain <script src> from those
// pages. External + same-origin, so it runs under CSP script-src 'self'
// with no nonce; its submit listener is delegated from the document.
//
//go:embed static/subscribe.js
var SubscribeJS string

// LoginJS is the /login page's dev sign-in form, served at
// /static/login.js and referenced with a plain <script src> from the page
// (login.templ). External + same-origin, so it runs under CSP script-src
// 'self' with no nonce, including after a boosted visit swaps the page in;
// its submit listener is delegated from the document.
//
//go:embed static/login.js
var LoginJS string

// PasskeysJS is the passkey ceremonies on the sign-in, re-authentication,
// signup and settings pages, served at /static/passkeys.js and referenced
// with a plain <script src> from each. External + same-origin, so it runs
// under CSP script-src 'self' with no nonce; its listeners are delegated
// from the document, so the settings section's htmx swaps and boosted
// visits keep working.
//
//go:embed static/passkeys.js
var PasskeysJS string

// LoginLinkJS is the recovery link's page (/login/link): it moves the
// link's token from the URL's fragment into the page's form and clears
// it. Served at /static/login-link.js, same-origin, under CSP script-src
// 'self' with no nonce.
//
//go:embed static/login-link.js
var LoginLinkJS string

// RecoveryCodesJS is the recovery codes page (/settings/recovery-codes):
// Download and the "I saved these codes" box in front of Continue.
// Served at /static/recovery-codes.js, same-origin, under CSP script-src
// 'self' with no nonce.
//
//go:embed static/recovery-codes.js
var RecoveryCodesJS string

// SettingsJS is the /settings page behavior, served at /static/settings.js
// and referenced with a plain <script src> from the full-document page
// render (settings.templ): the status rail's smooth jump and scroll-spy,
// and the in-place controls (the "Post to GitHub as me" switch and the
// inline confirm step in front of every revoke).
// External + same-origin, so it runs under CSP script-src 'self' with no
// nonce; its listeners are delegated from the document, so they keep working
// across the sections' htmx fragment swaps, which carry no scripts at all.
//
//go:embed static/settings.js
var SettingsJS string

// CodeBrowseJS is the code browser's scroll-driven chrome, served at
// /static/codebrowse.js and referenced from the code-browse shell
// (tree.templ): the pinned enclosing-scope bar over the source view, the
// outline's section marker, click-a-name references and its hover card,
// and back/forward over line jumps.
// External + same-origin, so it runs under CSP script-src 'self' with no
// nonce; its listeners are delegated from the document, so they keep
// working across the browser's scoped #cb-pane swaps, which carry no
// scripts at all.
//
//go:embed static/codebrowse.js
var CodeBrowseJS string

// AdminNavJS is the "g a" keyboard shortcut to /admin, served at
// /static/admin-nav.js and referenced from pageHead only when the viewer is
// a site admin (ui/views/admin_nav.templ). External + same-origin, so it
// runs under CSP script-src 'self' with no nonce.
//
//go:embed static/admin-nav.js
var AdminNavJS string

// ServerErrorJS is the 500 page's Try again behavior, served at
// /static/server-error.js and referenced from the full-document 500 page
// (server_error.templ). External + same-origin, so it runs under CSP
// script-src 'self' with no nonce.
//
//go:embed static/server-error.js
var ServerErrorJS string

// AdminListsJS is the /admin/users and /admin/repos table behavior
// (auto-submitting filter selects, whole-row clicks), served at
// /static/admin-lists.js and referenced only from those pages. External +
// same-origin, so it runs under CSP script-src 'self', mirroring AdminNavJS.
//
//go:embed static/admin-lists.js
var AdminListsJS string

// AdminServerJS is Admin > Server's Continue on GitHub, which submits the
// manifest form as soon as it is swapped in. Served at
// /static/admin-server.js and referenced only from that page. External +
// same-origin, so it runs under CSP script-src 'self', mirroring
// AdminListsJS.
//
//go:embed static/admin-server.js
var AdminServerJS string

// HistoryJS is the History page behavior (time-zone cookie, copy SHA,
// show more, the jump dropdown's keys), served at /static/history.js and
// referenced only from that page. External + same-origin, so it runs under
// CSP script-src 'self', mirroring AdminListsJS.
//
//go:embed static/history.js
var HistoryJS string

// StacksJS is the live refresh of the pages that show a repo's stacks (the
// stacks page, the repo home, a stack's overview): it reloads their stack
// and check regions when the repo's or the stack's event stream reports a
// change. Served at /static/stacks.js. External + same-origin, so it runs under
// CSP script-src 'self', mirroring HistoryJS.
//
//go:embed static/stacks.js
var StacksJS string

// IssuesJS is the issues pages' behavior (the new-issue form and the label
// and assignee pickers), served at /static/issues.js from the new-issue
// form and the issue page. External + same-origin, so it runs under CSP
// script-src 'self'; its listeners are delegated from the document.
//
//go:embed static/issues.js
var IssuesJS string

// ReviewReviewersJS is the review page's reviewer picker (the header's meta
// row), served at /static/review-reviewers.js to a viewer who may change a
// review's reviewers. External + same-origin, so it runs under CSP
// script-src 'self'; its listeners are delegated from the document.
//
//go:embed static/review-reviewers.js
var ReviewReviewersJS string

// DashboardCardsJS opens the dashboard's Reviews stack cards next to the
// pointer (or under a keyboard-focused title), served at
// /static/dashboard-cards.js and referenced from the dashboard and org home
// pages. External + same-origin, so it runs under CSP script-src 'self';
// its listeners are delegated from the document, so rows swapped in by htmx
// work too.
//
//go:embed static/dashboard-cards.js
var DashboardCardsJS string

// DashboardFitJS sizes the dashboard table's pages to the window: it keeps
// the height the window has for rows in a cookie the server reads, and
// reloads the table region once when the page shown is the wrong size.
// Served at /static/dashboard-fit.js from the dashboard and org home pages.
//
//go:embed static/dashboard-fit.js
var DashboardFitJS string

// DashboardLiveJS redraws the dashboard's Reviews rows whose checks or
// reviews change, from the viewer's own event stream: it fetches just
// those rows and swaps each in by id. Served at /static/dashboard-live.js
// from the dashboard. External + same-origin, so it runs under CSP
// script-src 'self'.
//
//go:embed static/dashboard-live.js
var DashboardLiveJS string

// PinnedJS is the dashboard's Customize popover for pinned repositories:
// filtering, the six-pin cap, reordering, and discarding unsaved edits.
// Served at /static/pinned.js from the dashboard; its listeners are
// delegated from the document, so the section a Save swaps in works too.
//
//go:embed static/pinned.js
var PinnedJS string

// DebugInfoJS is the "Copy debug info" button behavior (the help menu
// footer, the What's new panel), served at /static/debug-info.js and
// referenced from pageHead for signed-in viewers, whose page carries the
// gs-debug-* meta tags it reads. External + same-origin, so it runs under
// CSP script-src 'self'; its listener is delegated from the document, so
// buttons in lazily loaded fragments work too.
//
//go:embed static/debug-info.js
var DebugInfoJS string

// ThemeJS is the theme and palette switch behavior, served at
// /static/theme.js and loaded from both page heads: the console's pageHead
// and the public site's SiteHead. Its listener is delegated from the
// document, so the switches work across hx-boost swaps.
//
//go:embed static/theme.js
var ThemeJS string

// SiteJS is the public site's page behavior (hx-boost history and the
// page-version check, the nav's frosting and menu, copy buttons, heading
// anchors, the scroll-to-top button), served at /static/site.js and loaded
// from SiteHead. The site pages load it instead of shell.js; its listeners
// are delegated from the document, so they survive boosted swaps between
// site pages.
//
//go:embed static/site.js
var SiteJS string

// ChangelogJS is the /changelog page's All / Web app / gs CLI filter,
// served at /static/changelog.js and referenced from that page's body.
// External + same-origin, so it runs under CSP script-src 'self'; its
// listener is delegated and guarded, so a boosted visit that loads it again
// is a no-op.
//
//go:embed static/changelog.js
var ChangelogJS string

// SiteDocsJS is the docs and blog reading frame's behavior (focus mode,
// the "On this page" tracking, the phone doc picker, the copy-markdown
// buttons, the blog rail's tabs), served at /static/site-docs.js and
// referenced from those pages' bodies and /changelog's. Delegated and
// guarded like ChangelogJS.
//
//go:embed static/site-docs.js
var SiteDocsJS string

// HomeJS is the homepage's motion and small behaviors (reveal on scroll,
// the typewriter terminals, the floating index, the live demo frame),
// served at /static/home.js and referenced from that page's body. Its
// listeners are delegated and guarded, so a boosted visit that loads it
// again is a no-op.
//
//go:embed static/home.js
var HomeJS string

// HomeFactoryJS is the software factory homepage's motion and controls (its
// scenes, the agent count, the pricing stepper), served at
// /static/home-factory.js and referenced from that page's body. Guarded
// like HomeJS.
//
//go:embed static/home-factory.js
var HomeFactoryJS string

// ImportGitHubJS is the Import from GitHub page's behavior (Choose's filter,
// selection counts and plan meters, the first-run install wait), served at
// /static/import-github.js and referenced from that page's body. Delegated
// and guarded like ChangelogJS.
//
//go:embed static/import-github.js
var ImportGitHubJS string

// RewriteJS is the history rewrite page's dialog, served at
// /static/rewrite.js and referenced from that page's body. Delegated and
// guarded like ChangelogJS.
//
//go:embed static/rewrite.js
var RewriteJS string

// HtmxJS is the self-hosted htmx minified build served at
// /static/vendor/htmx.min.js. Copied from node_modules by
// ui/scripts/copy-htmx.mjs during `bun run build`.
//
//go:embed static/vendor/htmx.min.js
var HtmxJS string
