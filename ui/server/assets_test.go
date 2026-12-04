package server_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// requireBuiltCSS skips a test when the Tailwind stylesheets have not been
// built in this checkout: static/css/*.css are gitignored build artifacts, so
// a fresh clone embeds an empty stylesheet until `mage ui build` runs. CI and
// release build the UI before `go test`, so these assertions still gate there;
// a bare local `go test` on an unbuilt tree skips them rather than failing on a
// missing artifact.
func requireBuiltCSS(t *testing.T) {
	t.Helper()
	if ui.AppCSS() == "" || ui.ReviewCSS() == "" {
		t.Skip("static/css/{app,review}.css not built; run `mage ui build` first")
	}
}

// TestAppCSSServed verifies /static/app.css is served unauthenticated as
// text/css and carries both the base styles and the chroma stylesheet, so
// the login page loads without a Basic-auth popup and source is colored.
func TestAppCSSServed(t *testing.T) {
	t.Parallel()
	requireBuiltCSS(t)
	_, hs, _ := testutil.NewTestServer(t)
	res, err := http.Get(hs.URL + "/static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
		t.Errorf("content-type = %q, want text/css", ct)
	}
	body, _ := io.ReadAll(res.Body)
	css := string(body)
	if !strings.Contains(css, ".page-console") {
		t.Errorf("app.css missing base styles")
	}
	if !strings.Contains(css, ".chroma") {
		t.Errorf("app.css missing chroma stylesheet")
	}
	if !strings.Contains(css, "html.gs-console-transition") {
		t.Errorf("app.css missing console transition background guard")
	}
}

// getCSS fetches one of the served stylesheets and checks it is text/css.
func getCSS(t *testing.T, url string) string {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status = %d, want 200", url, res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
		t.Errorf("GET %s: content-type = %q, want text/css", url, ct)
	}
	body, _ := io.ReadAll(res.Body)
	return string(body)
}

// TestReviewCSSSplitFromAppCSS pins the stylesheet split: the review
// surfaces' rules (review chrome, bar, diff viewer, comment threads) ship in
// /static/review.css, which only review surfaces link, and not in the
// app.css every page loads. The nav chrome that used to share comments.css
// stays in app.css, as do the highlighter token colors the code browser
// needs.
func TestReviewCSSSplitFromAppCSS(t *testing.T) {
	t.Parallel()
	requireBuiltCSS(t)
	_, hs, _ := testutil.NewTestServer(t)
	app := getCSS(t, hs.URL+"/static/app.css")
	review := getCSS(t, hs.URL+"/static/review.css")
	for _, sel := range []string{
		".page-review .c__rv-rail",
		".page-review .comment-thread-head",
		".page-review .rv-land",
		".diff-viewer-slot .diff-table",
	} {
		if !strings.Contains(review, sel) {
			t.Errorf("review.css missing %q", sel)
		}
		if strings.Contains(app, sel) {
			t.Errorf("app.css still carries review rule %q", sel)
		}
	}
	for _, sel := range []string{".session-nav-link", ".chroma", ".ts-function", "[data-review-css-gate]"} {
		if !strings.Contains(app, sel) {
			t.Errorf("app.css missing %q", sel)
		}
	}
	if !strings.Contains(review, "[data-review-css-gate]") {
		t.Errorf("review.css does not reveal the gated region")
	}
}

// TestReviewCSSVersionedAndImmutable pins review.css to the page-asset
// table: the URL pages link carries its fingerprint, is cached immutably,
// and answers with that fingerprint as the ETag.
func TestReviewCSSVersionedAndImmutable(t *testing.T) {
	t.Parallel()
	requireBuiltCSS(t)
	_, hs, _ := testutil.NewTestServer(t)
	_, v, ok := ui.Asset("review.css")
	if !ok {
		t.Fatal("review.css is not a registered page asset")
	}
	if got, want := ui.AssetURL("review.css"), "/static/review.css?v="+v; got != want {
		t.Fatalf("AssetURL = %q, want %q", got, want)
	}
	res, err := http.Get(hs.URL + ui.AssetURL("review.css"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if got := res.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("Cache-Control = %q, want immutable", got)
	}
	if got := res.Header.Get("ETag"); got != `"`+v+`"` {
		t.Errorf("ETag = %q, want %q", got, `"`+v+`"`)
	}
	if string(body) != ui.ReviewCSS() {
		t.Errorf("served review.css differs from the built stylesheet")
	}
}

// TestReviewCSSDiffViewerScopedToSlot pins the diff-viewer widget styles to the
// .diff-viewer-slot host wrapper rather than the review page body class. The
// widget is mounted on multiple pages (review, commit detail); scoping its
// rules to .page-review left every other host page rendering the diff as an
// unstyled text dump (issue #116).
func TestReviewCSSDiffViewerScopedToSlot(t *testing.T) {
	t.Parallel()
	requireBuiltCSS(t)
	_, hs, _ := testutil.NewTestServer(t)
	css := getCSS(t, hs.URL+"/static/review.css")
	for _, sel := range []string{
		".diff-viewer-slot .diff-table",
		".diff-viewer-slot .diff-file-header",
		".diff-viewer-slot .diff-syntax-keyword",
	} {
		if !strings.Contains(css, sel) {
			t.Errorf("review.css missing widget-host-scoped rule %q", sel)
		}
	}
	for _, sel := range []string{
		".page-review .diff-table",
		".page-review .diff-file-header",
		".page-review .diff-syntax-keyword",
	} {
		if strings.Contains(css, sel) {
			t.Errorf("review.css still scopes diff-viewer widget rule %q to the review page", sel)
		}
	}
}

func TestAppCSSCarriesTreeSitterTheme(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	res, err := http.Get(hs.URL + "/static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	css := string(body)
	if !strings.Contains(css, ".ts-function") || !strings.Contains(css, ".ts-type") {
		t.Errorf("app.css missing tree-sitter token theme")
	}
}

// TestStaticAssetCaching pins the page-asset cache policy: a URL whose ?v=
// matches the served bytes is immutable, a bare URL keeps the short lifetime,
// and a mismatched ?v= (a rolling deploy in flight) must not be pinned.
func TestStaticAssetCaching(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	versioned := ui.AssetURL("shell.js")
	want, _, _ := ui.Asset("shell.js")
	for _, tc := range []struct {
		path, cache string
	}{
		{versioned, "public, max-age=31536000, immutable"},
		{"/static/shell.js", "public, max-age=300"},
		{"/static/shell.js?v=000000000000", "no-cache"},
	} {
		res, err := http.Get(hs.URL + tc.path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d", tc.path, res.StatusCode)
		}
		if got := res.Header.Get("Cache-Control"); got != tc.cache {
			t.Errorf("GET %s: Cache-Control = %q, want %q", tc.path, got, tc.cache)
		}
		if string(body) != string(want) {
			t.Errorf("GET %s: body differs from the registered shell.js bytes", tc.path)
		}
	}

	// The fingerprint is the ETag, so a revalidation of unchanged bytes is a 304.
	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/static/shell.js", nil)
	_, v, _ := ui.Asset("shell.js")
	req.Header.Set("If-None-Match", `"`+v+`"`)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotModified {
		t.Errorf("revalidation status = %d, want 304", res.StatusCode)
	}
}

// TestShellJSCarriesTourLoader pins that the registered (and so fingerprinted)
// shell.js bytes include the server-appended ui-tour loader.
func TestShellJSCarriesTourLoader(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	res, err := http.Get(hs.URL + ui.AssetURL("shell.js"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "get('tour')") {
		t.Errorf("served shell.js missing the ui-tour loader")
	}
}

// TestDistMissingChunkNotStored pins that a missing /static/dist/ file (a new
// page's chunk URL reaching an old instance mid-deploy) is a 404 marked
// no-store, so the CDN cannot keep serving the 404 after the deploy.
func TestDistMissingChunkNotStored(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	res, err := http.Get(hs.URL + "/static/dist/bootstrap-NOTBUILT.js")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", res.StatusCode)
	}
	if cc := res.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
}

// TestFontsVersionedAndImmutable pins the font URLs: app.css references each
// face by its fingerprinted URL (so the preload in the page head is reused),
// and that URL is served as woff2 with immutable caching.
func TestFontsVersionedAndImmutable(t *testing.T) {
	t.Parallel()
	requireBuiltCSS(t)
	_, hs, _ := testutil.NewTestServer(t)
	res, err := http.Get(hs.URL + ui.AssetURL("app.css"))
	if err != nil {
		t.Fatal(err)
	}
	css, _ := io.ReadAll(res.Body)
	res.Body.Close()
	font := ui.FontURL("IBMPlexSans-Regular.woff2")
	if !strings.Contains(string(css), "url("+font+")") {
		t.Fatalf("app.css does not reference %s", font)
	}
	res, err = http.Get(hs.URL + font)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d", font, res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); ct != "font/woff2" {
		t.Errorf("font Content-Type = %q, want font/woff2", ct)
	}
	if cc := res.Header.Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Errorf("font Cache-Control = %q, want immutable", cc)
	}
	res, err = http.Get(hs.URL + "/static/fonts/nope.woff2")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown font status = %d, want 404", res.StatusCode)
	}
}

// TestSiteCSSServed pins the public site's stylesheet: served as text/css at
// its versioned URL, carrying the site rules, and naming its Inter Tight
// faces by their fingerprinted URLs (the site head preloads one of them).
func TestSiteCSSServed(t *testing.T) {
	t.Parallel()
	if ui.SiteCSS() == "" {
		t.Skip("static/css/site.css not built; run `mage ui build` first")
	}
	_, hs, _ := testutil.NewTestServer(t)
	css := getCSS(t, hs.URL+ui.AssetURL("site.css"))
	for _, want := range []string{".site-prose", ".site-theme-moon", ".legal-doc", "url(" + ui.FontURL("InterTight-SemiBold.woff2") + ")"} {
		if !strings.Contains(css, want) {
			t.Errorf("site.css missing %q", want)
		}
	}
	if strings.Contains(getCSS(t, hs.URL+ui.AssetURL("app.css")), ".site-prose") {
		t.Errorf("app.css carries the site rules; they belong in site.css only")
	}
}

// TestSiteScriptsServed pins the public site's scripts as page assets.
func TestSiteScriptsServed(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	for _, name := range []string{"theme.js", "site.js", "changelog.js"} {
		res, err := http.Get(hs.URL + ui.AssetURL(name))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Errorf("GET %s: status %d", name, res.StatusCode)
		}
		if cc := res.Header.Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
			t.Errorf("%s Cache-Control = %q, want immutable", name, cc)
		}
	}
}
