package ui

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
)

// Page assets served at fixed /static/ paths (the shell and review
// stylesheets, the hand-written scripts, and the fonts) are referenced with a ?v= query naming a fingerprint
// of the exact bytes served at that path. The CDN in front of production
// stretches /static/* browser caching to hours, so a changed URL is the only
// way a deploy reaches returning visitors. Fingerprinting each asset's own
// served bytes (not a build-wide revision: production images build without
// VCS info) means a script's URL changes exactly when that script does, which
// is also what lets a matching ?v= be cached immutably (see ui/server/assets.go).

type servedAsset struct {
	body    []byte
	version string
}

var (
	assetsMu sync.RWMutex
	assets   = map[string]servedAsset{}
)

// pageScripts maps each hand-written page script to its readable source.
var pageScripts = map[string]string{
	"shell.js":            ShellJS,
	"github-cards.js":     GitHubCardsJS,
	"settings.js":         SettingsJS,
	"login.js":            LoginJS,
	"subscribe.js":        SubscribeJS,
	"passkeys.js":         PasskeysJS,
	"login-link.js":       LoginLinkJS,
	"recovery-codes.js":   RecoveryCodesJS,
	"codebrowse.js":       CodeBrowseJS,
	"admin-nav.js":        AdminNavJS,
	"admin-lists.js":      AdminListsJS,
	"admin-server.js":     AdminServerJS,
	"history.js":          HistoryJS,
	"stacks.js":           StacksJS,
	"issues.js":           IssuesJS,
	"review-reviewers.js": ReviewReviewersJS,
	"dashboard-cards.js":  DashboardCardsJS,
	"dashboard-fit.js":    DashboardFitJS,
	"dashboard-live.js":   DashboardLiveJS,
	"pinned.js":           PinnedJS,
	"debug-info.js":       DebugInfoJS,
	"server-error.js":     ServerErrorJS,
	"theme.js":            ThemeJS,
	"site.js":             SiteJS,
	"changelog.js":        ChangelogJS,
	"site-docs.js":        SiteDocsJS,
	"home.js":             HomeJS,
	"home-factory.js":     HomeFactoryJS,
	"import-github.js":    ImportGitHubJS,
	"rewrite.js":          RewriteJS,
}

func init() {
	for name := range pageScripts {
		assets[name] = newServedAsset([]byte(PageScript(name)))
	}
	for _, name := range fontNames() {
		body, err := FontsFS.ReadFile("static/fonts/" + name)
		if err == nil {
			assets["fonts/"+name] = newServedAsset(body)
		}
	}
	// After the fonts: AppCSS rewrites its font URLs with their fingerprints.
	assets["app.css"] = newServedAsset([]byte(AppCSS()))
	assets["review.css"] = newServedAsset([]byte(ReviewCSS()))
	assets["site.css"] = newServedAsset([]byte(SiteCSS()))
	assets["vendor/htmx.min.js"] = newServedAsset([]byte(HtmxJS))
}

// PageScript returns the bytes to serve for the page script at
// static/<name>: the build's minified copy when it is current, else the
// readable source. "" for an unknown name.
func PageScript(name string) string {
	src, ok := pageScripts[name]
	if !ok {
		return ""
	}
	return minified(name, src)
}

func newServedAsset(body []byte) servedAsset {
	return servedAsset{body: body, version: fingerprint(body)}
}

func fingerprint(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])[:12]
}

// SetAsset replaces the bytes served for the page asset at /static/<name>.
// ui/server calls it once at startup for the assets it composes (app.css
// gains the syntax-highlighting rules, shell.js the ui-tour loader), so the
// fingerprint covers what is actually served.
func SetAsset(name string, body []byte) {
	assetsMu.Lock()
	defer assetsMu.Unlock()
	assets[name] = newServedAsset(body)
}

// Asset returns the bytes served at /static/<name> and their fingerprint.
func Asset(name string) (body []byte, version string, ok bool) {
	assetsMu.RLock()
	defer assetsMu.RUnlock()
	a, ok := assets[name]
	return a.body, a.version, ok
}

// PageVersion fingerprints every page asset together, so it changes whenever
// any script, stylesheet, or font a page loads does. pageHead stamps it in a
// gs-page-version meta tag: a boosted navigation swaps only the body and keeps
// the scripts the tab first loaded, so shell.js compares the incoming page's
// version with its own and loads the page in full when a deploy changed them.
func PageVersion() string {
	assetsMu.RLock()
	defer assetsMu.RUnlock()
	names := make([]string, 0, len(assets))
	for name := range assets {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		b.WriteString(name)
		b.WriteByte('=')
		b.WriteString(assets[name].version)
		b.WriteByte('\n')
	}
	return fingerprint([]byte(b.String()))
}

// SitePageVersion is PageVersion for the public site's pages. The site head
// loads different scripts and styles than the console's (site.js and
// site.css in place of shell.js), so a boosted navigation between the two
// must load the page in full; a distinct value makes the page-version check
// in shell.js and site.js do exactly that.
func SitePageVersion() string {
	return fingerprint([]byte("site\n" + PageVersion()))
}

// AssetURL returns the versioned URL of the page asset at /static/<name>,
// e.g. "/static/shell.js?v=0123456789ab". An unknown name gets the bare path.
func AssetURL(name string) string {
	if _, v, ok := Asset(name); ok {
		return "/static/" + name + "?v=" + v
	}
	return "/static/" + name
}
