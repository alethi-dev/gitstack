package server_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// newCodeBrowsePage spins up a ui/server test server with alice/site
// registered to alice, the bare repo seeded from the fixture, and an
// authenticated session cookie. Returns the httptest server and a client
// that carries the cookie and does not follow redirects.
func newCodeBrowsePage(t *testing.T) (*httptest.Server, *http.Client) {
	t.Helper()
	hs, client, _ := newCodeBrowsePageWithBare(t)
	return hs, client
}

func newCodeBrowsePageWithBare(t *testing.T) (*httptest.Server, *http.Client, string) {
	t.Helper()
	_, hs, opts := testutil.NewTestServer(t)

	uid, _ := ulid.New()
	u := users.User{
		ULID:        uid,
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	if err := opts.Users.Add(context.Background(), u); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "alice", "site", uid)
	seedFixtureInto(t, bare)

	sid := sessionID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	jar := &cookieClient{sid: sid}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     jar,
	}
	return hs, client, bare
}

// cookieClient attaches the session cookie to every request.
type cookieClient struct{ sid string }

func (c *cookieClient) RoundTrip(r *http.Request) (*http.Response, error) {
	r.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: c.sid})
	return http.DefaultTransport.RoundTrip(r)
}

func sessionID(t *testing.T) string {
	t.Helper()
	id, err := ulid.New()
	if err != nil {
		t.Fatalf("NewULID: %v", err)
	}
	return id
}

// seedFixtureInto replaces the (empty) bare repo with a copy of the
// committed code-browse fixture.
func seedFixtureInto(t *testing.T, bare string) {
	t.Helper()
	if err := os.RemoveAll(bare); err != nil {
		t.Fatalf("rm bare: %v", err)
	}
	codeBrowseFixture.CopyTo(t, bare)
}

func getBody(t *testing.T, client *http.Client, url string) (*http.Response, string) {
	t.Helper()
	res, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, string(b)
}

func TestTreePageRenders(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	res, body := getBody(t, client, hs.URL+"/alice/site/tree/main/")
	if res.StatusCode != 200 {
		t.Fatalf("status = %d\n%s", res.StatusCode, body)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("content-type = %q", ct)
	}
	for _, want := range []string{
		`page-console page-tree`,
		// The branch switcher names the branch and loads its list when
		// it first opens.
		`aria-label="Switch branch"`,
		`hx-get="/alice/site/-/branch-menu?kind=tree&amp;path=&amp;rev=main"`,
		`hx-trigger="toggle once from:closest details"`,
		// The header offers a permalink pinned to the resolved commit.
		`data-copy-href="/alice/site/tree/`,
		`/static/codebrowse.js`,
		`href="/alice/site/tree/main/src"`,
		`href="/alice/site/blob/main/README.md"`,
		"README.md",
		`csrf-fixture-token`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
	// At the root, the one crumb is the page itself, read as the repo name.
	htmltest.Parse(t, body).One(`nav[aria-label="path"]`).AssertText(`[aria-current="page"]`, "site")
	if strings.Contains(body, `data-cb-rail`) {
		t.Errorf("directory pages should not get the outline rail")
	}
	// The root opens on the README, not a second copy of the sidebar's
	// listing.
	if !strings.Contains(body, `<section aria-label="README">`) {
		t.Errorf("root tree should render the README")
	}
	if strings.Contains(body, `>name</span>`) {
		t.Errorf("root tree should not render the directory listing")
	}
}

// The code browser hides the file tree on narrow screens; a hamburger toggle
// must be present so a blob/tree view still has an avenue back to the tree.
func TestCodeBrowseTreeToggleControl(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	_, body := getBody(t, client, hs.URL+"/alice/site/tree/main/")
	for _, want := range []string{
		`id="tree-toggle"`,  // the CSS-only toggle checkbox
		`for="tree-toggle"`, // the hamburger label that flips it
		`c__cb-tree-toggle`, // hamburger control hook
	} {
		if !strings.Contains(body, want) {
			t.Errorf("code browser missing tree-toggle markup %q", want)
		}
	}
}

// The branch switcher's list links every branch to the page's path there,
// the current one marked, and carries the pane's scoped-swap attributes
// (the menu body it loads into overrides them). A commit rev marks none
// and the chip shows only the SHA.
func TestCodeBrowseBranchMenu(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	res, body := getBody(t, client, hs.URL+"/alice/site/-/branch-menu?kind=blob&path=src/foo.go&rev=main")
	if res.StatusCode != 200 {
		t.Fatalf("status = %d\n%s", res.StatusCode, body)
	}
	for _, want := range []string{
		`data-nav-filter`,
		`href="/alice/site/blob/main/src/foo.go" data-nav-item data-nav-name="main" aria-current="true"`,
		`href="/alice/site/blob/main/src/foo.go?branch=docs" data-nav-item data-nav-name="docs"`,
		`hx-select="#cb-pane"`,
		`data-nav-empty`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("menu missing %q\n%s", want, body)
		}
	}
	if strings.Contains(body, `<body`) {
		t.Errorf("menu should be a fragment")
	}

	for _, bad := range []string{"kind=raw&path=&rev=main", "kind=tree&path=src/../..&rev=main"} {
		if res, _ := getBody(t, client, hs.URL+"/alice/site/-/branch-menu?"+bad); res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", bad, res.StatusCode)
		}
	}

	_, page := getBody(t, client, hs.URL+"/alice/site/tree/main/")
	sha := regexp.MustCompile(`data-copy-href="/alice/site/tree/([0-9a-f]{40})/"`).FindStringSubmatch(page)
	if sha == nil {
		t.Fatalf("no permalink on the tree page")
	}
	_, page = getBody(t, client, hs.URL+"/alice/site/tree/"+sha[1]+"/")
	if strings.Contains(page, `font-medium">`+sha[1]) || strings.Contains(page, `truncate font-medium">main<`) {
		t.Errorf("a commit rev should show no branch name on the chip")
	}
	_, body = getBody(t, client, hs.URL+"/alice/site/-/branch-menu?kind=tree&path=&rev="+sha[1])
	if strings.Contains(body, `aria-current="true"`) {
		t.Errorf("no branch is current on a commit rev:\n%s", body)
	}
}

func TestTreePageBranchSwitchRedirects(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	res, _ := getBody(t, client, hs.URL+"/alice/site/tree/main/?branch=docs")
	if res.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", res.StatusCode)
	}
	if loc := res.Header.Get("Location"); loc != "/alice/site/tree/docs/" {
		t.Errorf("Location = %q, want docs tree", loc)
	}
}

// The sidebar has no server-side notion of "collapsed" — it only ever
// renders the ancestor spine of the active path (see codeSidebarRows /
// codeSidebarChildRows). Client-side collapse JS (shell.js) needs three
// hooks in the markup: a repo/active-path scope on the #cb-sidebar <nav>
// (the node scoped navigations refresh out-of-band) so it can re-expand a
// folder the user navigates into, a path on every row so it can hide
// descendants of a collapsed folder, and a toggle control only on rows
// that actually have rendered children (the "v" glyph state) — a not-yet-
// expanded sibling has nothing to collapse. The scroll container itself is
// the data-cb-tree <aside>, which scoped swaps leave in place — that, not
// script bookkeeping, is what preserves the sidebar's scroll position.
func TestTreeSidebarCollapseAttributesAtRoot(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	_, body := getBody(t, client, hs.URL+"/alice/site/tree/main/")

	for _, want := range []string{
		`data-cb-tree`,
		`data-cb-repo="alice/site"`,
		`data-cb-active-path=""`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("sidebar missing %q", want)
		}
	}

	doc := htmltest.Parse(t, body)
	if got := doc.One(`summary[aria-label="Switch branch"]`).Text(); !strings.HasPrefix(got, "main") {
		t.Errorf("branch switcher summary = %q; want it to name main", got)
	}
	// "src" is a top-level dir but not an ancestor of the (empty) active
	// path, so it's rendered collapsed (">") with no children in the DOM;
	// it must stay a plain link, not grow a toggle button.
	doc.Assert(`a[href="/alice/site/tree/main/src"][data-cb-row][data-cb-path="src"]:not([aria-current])`)
	if strings.Contains(body, `data-cb-toggle`) {
		t.Errorf("root sidebar should have no expanded (toggleable) directories:\n%s", body)
	}

	if !strings.Contains(body, `data-cb-path="README.md"`) {
		t.Errorf("file row missing data-cb-path")
	}
}

func TestTreeSidebarCollapseAttributesExpanded(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	_, body := getBody(t, client, hs.URL+"/alice/site/tree/main/src/bar")

	if !strings.Contains(body, `data-cb-active-path="src/bar"`) {
		t.Errorf("aside missing active-path scope for src/bar:\n%s", body)
	}

	// "src" and "src/bar" are both on the active path's ancestor chain, so
	// both must render as a toggleable disclosure row (div wrapper + button)
	// rather than a plain link.
	for _, path := range []string{"src", "src/bar"} {
		want := `data-cb-row data-cb-path="` + path + `"`
		if !strings.Contains(body, want) {
			t.Errorf("expanded dir %q missing %q:\n%s", path, want, body)
		}
	}
	if got := strings.Count(body, `data-cb-toggle`); got != 2 {
		t.Errorf("data-cb-toggle count = %d, want 2 (src, src/bar expanded)\n%s", got, body)
	}
	if !strings.Contains(body, `aria-expanded="true"`) {
		t.Errorf("toggle button missing aria-expanded=\"true\"")
	}

	// Files never get a toggle, only a path to hide them by.
	for _, path := range []string{"README.md", "src/foo.go", "src/bar/baz.go"} {
		want := `data-cb-path="` + path + `"`
		if !strings.Contains(body, want) {
			t.Errorf("file row missing %q:\n%s", want, body)
		}
	}
}

func getBodyWithExpanded(t *testing.T, client *http.Client, url, expanded string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("NewRequest %s: %v", url, err)
	}
	req.Header.Set("X-Cb-Expanded", expanded)
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, string(b)
}

// The server only expands the active path's ancestor chain by itself, so a
// navigation used to fold every other folder shut when the sidebar rows were
// re-rendered. shell.js now replays the user's open folders as X-Cb-Expanded
// (comma-separated, URL-escaped paths) and those directories render expanded
// — children in the DOM plus a disclosure toggle — even off the chain.
func TestTreeSidebarHeaderExpandsDirs(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)

	// Root page, so nothing is on the active chain; "src" and "src/bar"
	// come from the header alone.
	res, body := getBodyWithExpanded(t, client, hs.URL+"/alice/site/tree/main/", "src,src%2Fbar")
	if res.StatusCode != 200 {
		t.Fatalf("status = %d\n%s", res.StatusCode, body)
	}
	for _, want := range []string{
		`data-cb-path="src/foo.go"`,
		`data-cb-path="src/bar/baz.go"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("expanded-dir child row missing %q:\n%s", want, body)
		}
	}
	if got := strings.Count(body, `data-cb-toggle`); got != 2 {
		t.Errorf("data-cb-toggle count = %d, want 2 (src, src/bar)\n%s", got, body)
	}

	// Stale or bogus paths must degrade to plain collapsed rows, never fail
	// the page: a file, a dir that doesn't exist on this rev (docs/ is only
	// on the docs branch), traversal, and garbage escaping.
	res, body = getBodyWithExpanded(t, client, hs.URL+"/alice/site/tree/main/", "README.md,docs,src%2F..%2Fsrc,%zz")
	if res.StatusCode != 200 {
		t.Fatalf("status with stale paths = %d\n%s", res.StatusCode, body)
	}
	if strings.Contains(body, `data-cb-toggle`) {
		t.Errorf("stale expanded paths must not render toggles:\n%s", body)
	}
}

// Scoped code-browse navigation (#156): boosted links in the sidebar and
// the content pane swap only #cb-pane and refresh #cb-sidebar (and the top
// bar search's rev field) out-of-band,
// leaving the <aside> scroll container (and the narrow-screen drawer
// checkbox) in place — that is what preserves the sidebar's scroll position
// across navigation. Both regions carry the same htmx scoping quartet, and
// shell.js keys its cb-pane fallback and drawer-close behavior on the ids.
// Blob pages render through the same shell, so one page is representative.
func TestCodeBrowseScopedSwapAttributes(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	_, body := getBody(t, client, hs.URL+"/alice/site/tree/main/src")

	for _, want := range []string{`id="cb-sidebar"`, `id="cb-pane"`} {
		if got := strings.Count(body, want); got != 1 {
			t.Errorf("%q count = %d, want exactly 1", want, got)
		}
	}
	for _, want := range []string{
		`hx-target="#cb-pane"`,
		`hx-select="#cb-pane"`,
		`hx-select-oob="#cb-sidebar,#global-search-rev"`,
		`hx-swap="outerHTML show:none"`,
	} {
		if got := strings.Count(body, want); got != 2 {
			t.Errorf("%q count = %d, want 2 (sidebar nav + content pane)", want, got)
		}
	}
}

func getWithHeaders(t *testing.T, client *http.Client, url string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("NewRequest %s: %v", url, err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, string(b)
}

// A scoped navigation (htmx targeting #cb-pane) keeps only the pane, the
// sidebar rows and the search's rev field, so the server answers with just
// those plus the title, not the whole page. A history restore, which
// swaps a whole page back in, and a plain htmx request still get the full
// page.
func TestCodeBrowseScopedNavRendersPaneOnly(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	scoped := map[string]string{"HX-Request": "true", "HX-Boosted": "true", "HX-Target": "cb-pane"}

	for _, tc := range []struct{ url, title string }{
		{"/alice/site/blob/main/src/foo.go", "alice/site: src/foo.go"},
		{"/alice/site/tree/main/src", "alice/site: src"},
		{"/alice/site/blob/docs/src/foo.go", "alice/site: src/foo.go"}, // not on docs
	} {
		res, body := getWithHeaders(t, client, hs.URL+tc.url, scoped)
		if res.StatusCode != 200 {
			t.Fatalf("%s: status = %d\n%s", tc.url, res.StatusCode, body)
		}
		if !strings.HasPrefix(body, "<title>"+tc.title+" · gitstack</title>") {
			t.Errorf("%s: fragment should open with its title:\n%.300s", tc.url, body)
		}
		for _, want := range []string{
			`id="cb-sidebar"`,
			`id="cb-pane"`,
			`<input type="hidden" id="global-search-rev" name="rev" value="`,
		} {
			if got := strings.Count(body, want); got != 1 {
				t.Errorf("%s: %q count = %d, want 1", tc.url, want, got)
			}
		}
		for _, unwanted := range []string{`<body`, `<html`, `id="tree-toggle"`, `data-cb-tree`, `/static/codebrowse.js`} {
			if strings.Contains(body, unwanted) {
				t.Errorf("%s: fragment carries page chrome %q", tc.url, unwanted)
			}
		}
		if vary := strings.Join(res.Header.Values("Vary"), ","); !strings.Contains(vary, "HX-Target") {
			t.Errorf("%s: Vary = %q, want HX-Target", tc.url, vary)
		}
	}

	for name, headers := range map[string]map[string]string{
		"history restore": {"HX-Request": "true", "HX-Target": "cb-pane", "HX-History-Restore-Request": "true"},
		"other target":    {"HX-Request": "true", "HX-Target": "main"},
	} {
		_, body := getWithHeaders(t, client, hs.URL+"/alice/site/blob/main/src/foo.go", headers)
		if !strings.Contains(body, `<body`) || !strings.Contains(body, `id="cb-pane"`) {
			t.Errorf("%s: want the full page", name)
		}
	}
}

func TestTreePageSubdirBreadcrumbAndLinks(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	res, body := getBody(t, client, hs.URL+"/alice/site/tree/main/src")
	if res.StatusCode != 200 {
		t.Fatalf("status = %d\n%s", res.StatusCode, body)
	}
	for _, want := range []string{
		`href="/alice/site/tree/main/"`,
		`href="/alice/site/tree/main/src/bar"`,
		`href="/alice/site/blob/main/src/foo.go"`,
		// "src" is the active directory, on its own ancestor chain, so it
		// renders as a sticky disclosure header (wrapper + toggle button +
		// link) marked current, with its children in a group under it.
		`data-cb-row data-cb-path="src"`,
		`data-cb-toggle`,
		`href="/alice/site/tree/main/src" aria-current="page">src</a>`,
		`role="group" aria-label="src"`,
		`href="/alice/site/tree/main/src/bar" data-cb-row data-cb-path="src/bar"`,
		`href="/alice/site/blob/main/src/foo.go" data-cb-row data-cb-path="src/foo.go"`,
		"foo.go",
		"bar/",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
	// The path bar: the root crumb links to the tree root under the repo's
	// name, and the current directory is the unlinked last crumb.
	crumbs := htmltest.Parse(t, body).One(`nav[aria-label="path"]`)
	crumbs.AssertText(`a[data-cb-crumb-root][href="/alice/site/tree/main/"]`, "site")
	crumbs.AssertText(`[aria-current="page"]`, "src")
}

func TestTreePageMissingRevAndPathAre404(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	for _, path := range []string{
		"/alice/site/tree/no-such-branch/",
		"/alice/site/tree/main/no/such/path",
	} {
		res, _ := getBody(t, client, hs.URL+path)
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404", path, res.StatusCode)
		}
	}
}

// Branch names that contain a slash (e.g. GitHub-imported gh-pr/<n>, or
// user/feature conventions) arrive percent-escaped in the chi {rev} param
// (chi routes against the raw path and does not unescape captured params).
// The handler must unescape rev before resolving the git ref, or the tree
// and blob pages 404 for every such branch.
func TestTreePageResolvesSlashBranch(t *testing.T) {
	t.Parallel()
	hs, client, bare := newCodeBrowsePageWithBare(t)
	mustGit(t, "git", "--git-dir", bare, "branch", "gh-pr/7", "main")

	res, body := getBody(t, client, hs.URL+"/alice/site/tree/gh-pr%2F7/")
	if res.StatusCode != 200 {
		t.Fatalf("tree status = %d, want 200\n%s", res.StatusCode, body)
	}
	if !strings.Contains(body, "README.md") {
		t.Errorf("slash-branch tree did not render the branch files")
	}

	res, body = getBody(t, client, hs.URL+"/alice/site/blob/gh-pr%2F7/README.md")
	if res.StatusCode != 200 {
		t.Fatalf("blob status = %d, want 200\n%s", res.StatusCode, body)
	}
}

func TestBlobPageRenders(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	res, body := getBody(t, client, hs.URL+"/alice/site/blob/main/src/foo.go")
	if res.StatusCode != 200 {
		t.Fatalf("status = %d\n%s", res.StatusCode, body)
	}
	// chroma wraps each token in its own <span>, so "package foo" is not a
	// contiguous substring — assert the individual tokens survive instead.
	if !strings.Contains(body, "package") || !strings.Contains(body, "Foo") {
		t.Errorf("missing source tokens")
	}
	if !strings.Contains(body, "<pre") {
		t.Errorf("missing highlighted markup")
	}
	// The last-change bar loads after the page, from a fragment URL pinned
	// to the page's commit (see TestCodeBrowserLastChange for its content).
	if strings.Contains(body, `data-testid="cb-last-change"`) {
		t.Errorf("the last-change bar should load lazily, not with the page")
	}
	if !regexp.MustCompile(`hx-get="/alice/site/-/last-change\?branch=main&amp;path=src%2Ffoo.go&amp;rev=[0-9a-f]{40}"`).MatchString(body) {
		t.Errorf("missing the last-change loader")
	}
	for _, want := range []string{
		`page-console page-tree`,
		`href="/alice/site/tree/main/src"`,
		`href="/alice/site/blob/main/src/foo.go" data-cb-row data-cb-path="src/foo.go" aria-current="page"`,
		`href="/api/v1/repos/alice/site/blob/main/src/foo.go?raw=1"`,
		`Go · 3 lines · `,
		`aria-label="Copy file contents"`,
		`data-cb-scroll`,
		// The outline rail lists foo.go's one declaration, linked to its
		// line anchor.
		`data-cb-rail`,
		`role="tab" id="cb-rail-tab-outline" aria-selected="true"`,
		`href="#L3" data-cb-outline-line="3" data-cb-outline-name="Foo" title="Function Foo, line 3"`,
		// Names in the source look up references at the page's commit.
		`data-cb-refs-url="/alice/site/-/references"`,
		`data-cb-path="src/foo.go"`,
		`data-cb-blob-href="/alice/site/blob/main/"`,
		// The References tab shows from the start, its panel idle until
		// a name is clicked.
		`aria-selected="false" aria-controls="cb-rail-refs" data-cb-rail-tab="refs">References</button>`,
		`data-cb-refs data-cb-refs-idle hidden`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
	doc := htmltest.Parse(t, body)
	doc.AssertText(`nav[aria-label="path"] [aria-current="page"]`, "foo.go")
	// The page renders in the console shell, not the old light navbar.
	doc.Assert(`header[data-console-topbar]`)
}

// The last-change fragment is gated like the page and refuses a path that
// climbs out of the tree or a rev that names nothing.
func TestLastChangeFragmentRejects(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	for _, tc := range []struct {
		query string
		want  int
	}{
		{"rev=main&path=src/../README.md", http.StatusBadRequest},
		{"rev=no-such-rev&path=README.md", http.StatusNotFound},
	} {
		res, body := getBody(t, client, hs.URL+"/alice/site/-/last-change?"+tc.query)
		if res.StatusCode != tc.want {
			t.Errorf("%s: status = %d, want %d\n%s", tc.query, res.StatusCode, tc.want, body)
		}
	}
	anon := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, _ := getBody(t, anon, hs.URL+"/alice/site/-/last-change?rev=main&path=README.md")
	if res.StatusCode == http.StatusOK {
		t.Errorf("signed-out request on a private repo: status 200")
	}
}

func TestBlobPageRendersMarkdownPreview(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	res, body := getBody(t, client, hs.URL+"/alice/site/blob/main/README.md")
	if res.StatusCode != 200 {
		t.Fatalf("status = %d\n%s", res.StatusCode, body)
	}
	doc := htmltest.Parse(t, body)
	views := doc.One(`nav[aria-label="markdown view"]`)
	views.AssertText(`a[data-blob-view="preview"][href="/alice/site/blob/main/README.md"][aria-current="page"]`, "Preview")
	views.AssertText(`a[data-blob-view="source"][href="/alice/site/blob/main/README.md?view=source"]:not([aria-current])`, "Source")
	doc.AssertText(`[data-blob-markdown] h1`, "fixture")
	// The preview renders no source block and gets no outline rail.
	doc.AssertNone(`[data-blob-source]`, `[data-cb-rail]`)

	res, body = getBody(t, client, hs.URL+"/alice/site/blob/main/README.md?view=source")
	if res.StatusCode != 200 {
		t.Fatalf("source status = %d\n%s", res.StatusCode, body)
	}
	doc = htmltest.Parse(t, body)
	doc.Assert(
		`a[data-blob-view="source"][href="/alice/site/blob/main/README.md?view=source"][aria-current="page"]`,
		`a[data-blob-view="preview"][href="/alice/site/blob/main/README.md"]:not([aria-current])`,
		`[data-blob-source]`,
	)
}

func TestBlobPageRendersImagesAndBinaryRawOnly(t *testing.T) {
	t.Parallel()
	hs, client, bare := newCodeBrowsePageWithBare(t)
	addBinaryFixtures(t, bare)

	res, body := getBody(t, client, hs.URL+"/alice/site/blob/main/assets/logo.png")
	if res.StatusCode != 200 {
		t.Fatalf("image status = %d\n%s", res.StatusCode, body)
	}
	htmltest.Parse(t, body).Assert(`[data-blob-image] img[src="/api/v1/repos/alice/site/blob/main/assets/logo.png?raw=1"][alt="assets/logo.png"]`)
	for _, want := range []string{
		// The size comes from the object header; the image is not read.
		`>12 B</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("image body missing %q", want)
		}
	}

	res, body = getBody(t, client, hs.URL+"/alice/site/blob/main/assets/archive.bin")
	if res.StatusCode != 200 {
		t.Fatalf("binary status = %d\n%s", res.StatusCode, body)
	}
	htmltest.Parse(t, body).AssertText(`a[data-blob-raw][href="/api/v1/repos/alice/site/blob/main/assets/archive.bin?raw=1"]`, "View raw")
	for _, unwanted := range []string{
		`Binary file.`,
		`View raw.`,
	} {
		if strings.Contains(body, unwanted) {
			t.Errorf("binary body unexpectedly contains %q", unwanted)
		}
	}
}

func TestBlobPageMissingPathRendersBlankState(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	res, body := getBody(t, client, hs.URL+"/alice/site/blob/docs/src/foo.go")
	if res.StatusCode != 200 {
		t.Fatalf("status = %d\n%s", res.StatusCode, body)
	}
	for _, want := range []string{
		`hx-get="/alice/site/-/branch-menu?kind=blob&amp;path=src%2Ffoo.go&amp;rev=docs"`,
		`aria-label="path"`,
		`File is not present on docs.`,
		`href="/alice/site/tree/docs/docs"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
	doc := htmltest.Parse(t, body)
	doc.AssertText(`nav[aria-label="path"] [aria-current="page"]`, "foo.go")
	doc.AssertText(`[data-blob-missing]`, "not on docs")
	if strings.Contains(body, `?raw=1`) {
		t.Errorf("missing blob page should not render raw link")
	}
	if strings.Contains(body, `data-copy-href`) {
		t.Errorf("missing blob page should not offer a permalink")
	}
	if strings.Contains(body, `missing-name`) {
		t.Errorf("missing blob page should not repeat a struck-through filename in the empty state")
	}
}

func addBinaryFixtures(t *testing.T, bare string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	mustGit(t, "git", "clone", "--branch", "main", bare, work)
	mustGit(t, "git", "-C", work, "config", "user.name", "GitStack Test")
	mustGit(t, "git", "-C", work, "config", "user.email", "gitstack@example.test")
	assets := filepath.Join(work, "assets")
	if err := os.MkdirAll(assets, 0o755); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assets, "logo.png"), []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}, 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assets, "archive.bin"), []byte{0x00, 0x01, 0x02, 0x03}, 0o644); err != nil {
		t.Fatalf("write bin: %v", err)
	}
	mustGit(t, "git", "-C", work, "add", "assets")
	mustGit(t, "git", "-C", work, "commit", "-m", "add binary fixtures")
	mustGit(t, "git", "-C", work, "push", "origin", "main")
}

func TestTreePageRequiresAuth(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	res, err := client.Get(hs.URL + "/alice/site/tree/main/?plain=1")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", res.StatusCode)
	}
	// The sign-in returns to the page, query and all.
	if loc, want := res.Header.Get("Location"), "/login?next=%2Falice%2Fsite%2Ftree%2Fmain%2F%3Fplain%3D1"; loc != want {
		t.Errorf("Location = %q, want %q", loc, want)
	}
}

func TestBlobPageMissingRepoIs404(t *testing.T) {
	t.Parallel()
	hs, client := newCodeBrowsePage(t)
	res, _ := getBody(t, client, hs.URL+"/alice/ghost/blob/main/x")
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", res.StatusCode)
	}
}
