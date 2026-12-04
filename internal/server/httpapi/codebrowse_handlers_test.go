package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// newCodeBrowseServer builds a server owning alice/site (registered to
// alice) and seeds the on-disk bare repo with the code-browse fixture.
func newCodeBrowseServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	alice := aliceUser()
	rec := registry.Repo{
		ID:         repotest.ID("alice", "site"),
		Namespace:  "alice",
		Name:       "site",
		OwnerULID:  alice.ULID,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Visibility: registry.VisibilityPrivate,
	}
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, []registry.Repo{rec})
	mustSeedCodeBrowseFixture(t, srv, "alice", "site")
	return srv, ts
}

// mustSeedCodeBrowseFixture wipes and re-seeds the on-disk bare repo for
// ns/name via the committed fixture script, returning the bare path.
func mustSeedCodeBrowseFixture(t *testing.T, srv *Server, ns, name string) string {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	// internal/server/httpapi -> repo root is three levels up.
	repoRoot := filepath.Join(filepath.Dir(here), "..", "..", "..")
	script := filepath.Join(repoRoot, "ui", "testdata", "codebrowse-fixture.sh")
	bare := registeredBare(t, srv, ns, name)
	if out, err := exec.Command("rm", "-rf", bare).CombinedOutput(); err != nil {
		t.Fatalf("rm bare: %v\n%s", err, out)
	}
	if out, err := exec.Command(script, bare).CombinedOutput(); err != nil {
		t.Fatalf("seed fixture: %v\n%s", err, out)
	}
	return bare
}

// doAuthGETWithHeader is doAuthGET plus a single extra header.
func doAuthGETWithHeader(t *testing.T, ts *httptest.Server, path, tok, hk, hv string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", ts.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set(hk, hv)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestTreeJSONRoot(t *testing.T) {
	t.Parallel()
	_, ts := newCodeBrowseServer(t)
	res := doAuthGET(t, ts, "/api/v1/repos/alice/site/tree/main/", aliceToken)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if res.Header.Get("ETag") == "" {
		t.Errorf("ETag header missing")
	}
	var body uiserver.TreeResponse
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Rev != "main" {
		t.Errorf("rev = %q, want main", body.Rev)
	}
	if body.ResolvedSHA == "" {
		t.Errorf("resolved_sha empty")
	}
	if len(body.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(body.Entries))
	}
	if body.Entries[0].Name != "src" || body.Entries[0].Kind != uiserver.TreeEntryKindTree {
		t.Errorf("entry[0] = %+v", body.Entries[0])
	}
	if body.Entries[1].Name != "README.md" || body.Entries[1].Kind != uiserver.TreeEntryKindBlob {
		t.Errorf("entry[1] = %+v", body.Entries[1])
	}
}

func TestTreeJSONSubdir(t *testing.T) {
	t.Parallel()
	_, ts := newCodeBrowseServer(t)
	res := doAuthGET(t, ts, "/api/v1/repos/alice/site/tree/main/src", aliceToken)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status = %d", res.StatusCode)
	}
	var body uiserver.TreeResponse
	_ = json.NewDecoder(res.Body).Decode(&body)
	if body.Path != "src" {
		t.Errorf("path = %q, want src", body.Path)
	}
	names := []string{}
	for _, e := range body.Entries {
		names = append(names, e.Name)
	}
	if len(names) != 2 || names[0] != "bar" || names[1] != "foo.go" {
		t.Errorf("entries = %v, want [bar foo.go]", names)
	}
}

func TestTreeJSONUnknownRev(t *testing.T) {
	t.Parallel()
	_, ts := newCodeBrowseServer(t)
	res := doAuthGET(t, ts, "/api/v1/repos/alice/site/tree/no-such-branch/", aliceToken)
	defer res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatalf("status = %d, want 404", res.StatusCode)
	}
	body := readJSON(t, res)
	errObj, _ := body["error"].(map[string]any)
	if errObj == nil || errObj["code"] != "unknown_rev" {
		t.Errorf("err = %+v, want code=unknown_rev", body)
	}
}

func TestTreeJSONIfNoneMatch(t *testing.T) {
	t.Parallel()
	_, ts := newCodeBrowseServer(t)
	res := doAuthGET(t, ts, "/api/v1/repos/alice/site/tree/main/", aliceToken)
	etag := res.Header.Get("ETag")
	res.Body.Close()

	res2 := doAuthGETWithHeader(t, ts, "/api/v1/repos/alice/site/tree/main/", aliceToken, "If-None-Match", etag)
	defer res2.Body.Close()
	if res2.StatusCode != 304 {
		t.Errorf("conditional GET = %d, want 304", res2.StatusCode)
	}
}

func TestTreeJSONPathTraversal(t *testing.T) {
	t.Parallel()
	srv, _ := newCodeBrowseServer(t)
	// Drive the handler chain directly so a ".." segment survives to the
	// guard. Through a real HTTP client, net/http path-cleaning collapses
	// a literal "..", so we set RawPath with %2e%2e (chi decodes per
	// segment) to exercise the guard rather than the cleaner.
	req := httptest.NewRequest("GET", "/api/v1/repos/alice/site/tree/main/x", nil)
	req.URL.Path = "/api/v1/repos/alice/site/tree/main/../etc/passwd"
	req.URL.RawPath = "/api/v1/repos/alice/site/tree/main/%2e%2e/etc/passwd"
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400 (body: %s)", rec.Code, rec.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	errObj, _ := body["error"].(map[string]any)
	if errObj == nil || errObj["code"] != "invalid_path" {
		t.Errorf("err = %+v, want code=invalid_path", body)
	}
}

func TestRejectInvalidPath(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path string
		want bool
	}{
		{"src/foo.go", false},
		{"", false},
		{"../etc", true},
		{"a/../b", true},
		{"/abs", true},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		if got := rejectInvalidPath(rec, tc.path); got != tc.want {
			t.Errorf("rejectInvalidPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestBlobJSONUTF8(t *testing.T) {
	t.Parallel()
	_, ts := newCodeBrowseServer(t)
	res := doAuthGET(t, ts, "/api/v1/repos/alice/site/blob/main/src/foo.go", aliceToken)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status = %d", res.StatusCode)
	}
	var body uiserver.BlobResponse
	_ = json.NewDecoder(res.Body).Decode(&body)
	if body.Binary {
		t.Errorf("binary = true, want false")
	}
	if body.ContentHTML == "" {
		t.Errorf("content_html empty")
	}
	if body.Lang == "" {
		t.Errorf("lang empty")
	}
	// The ETag names the blob. Go's client asks for gzip on its own, and a
	// gzipped response carries the weak form (compressResponses).
	want := `"` + body.BlobSHA + `"`
	if res.Uncompressed {
		want = "W/" + want
	}
	if etag := res.Header.Get("ETag"); etag != want {
		t.Errorf("etag = %q, want %q", etag, want)
	}
}

func TestBlobJSONIfNoneMatch(t *testing.T) {
	t.Parallel()
	_, ts := newCodeBrowseServer(t)
	res1 := doAuthGET(t, ts, "/api/v1/repos/alice/site/blob/main/src/foo.go", aliceToken)
	etag := res1.Header.Get("ETag")
	res1.Body.Close()

	res2 := doAuthGETWithHeader(t, ts, "/api/v1/repos/alice/site/blob/main/src/foo.go", aliceToken, "If-None-Match", etag)
	defer res2.Body.Close()
	if res2.StatusCode != 304 {
		t.Errorf("conditional GET = %d, want 304", res2.StatusCode)
	}
}

func TestBlobJSONNotFound(t *testing.T) {
	t.Parallel()
	_, ts := newCodeBrowseServer(t)
	res := doAuthGET(t, ts, "/api/v1/repos/alice/site/blob/main/no-such-file", aliceToken)
	defer res.Body.Close()
	if res.StatusCode != 404 {
		t.Errorf("status = %d, want 404", res.StatusCode)
	}
}

func TestBlobMarkdownRender(t *testing.T) {
	t.Parallel()
	_, ts := newCodeBrowseServer(t)
	res := doAuthGET(t, ts, "/api/v1/repos/alice/site/blob/main/README.md?render=markdown", aliceToken)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status = %d", res.StatusCode)
	}
	var body struct {
		HTML string `json:"html"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body.HTML, "<h1") || !strings.Contains(body.HTML, "fixture") {
		t.Errorf("html = %q, want a rendered heading", body.HTML)
	}
	etag := res.Header.Get("ETag")
	if etag == "" {
		t.Fatal("ETag missing")
	}
	res2 := doAuthGETWithHeader(t, ts, "/api/v1/repos/alice/site/blob/main/README.md?render=markdown", aliceToken, "If-None-Match", etag)
	defer res2.Body.Close()
	if res2.StatusCode != 304 {
		t.Errorf("conditional GET = %d, want 304", res2.StatusCode)
	}
}

func TestBlobMarkdownRenderRejectsNonMarkdown(t *testing.T) {
	t.Parallel()
	_, ts := newCodeBrowseServer(t)
	res := doAuthGET(t, ts, "/api/v1/repos/alice/site/blob/main/src/foo.go?render=markdown", aliceToken)
	defer res.Body.Close()
	if res.StatusCode != 400 {
		t.Errorf("status = %d, want 400", res.StatusCode)
	}
}

func TestBlobRaw(t *testing.T) {
	t.Parallel()
	_, ts := newCodeBrowseServer(t)
	res := doAuthGET(t, ts, "/api/v1/repos/alice/site/blob/main/src/foo.go?raw=1", aliceToken)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain", ct)
	}
	if nosniff := res.Header.Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", nosniff)
	}
	buf, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(buf), "package foo") {
		t.Errorf("raw body missing 'package foo': %q", buf)
	}
}

// TestBlobRawDeflectsHTMX pins that an htmx request for a raw file (a
// boosted click on a link to it) gets none of the file's bytes, which htmx
// would swap into the page as markup, but a 204 with HX-Redirect to the
// same URL, which loads it in full. A plain request still gets the file,
// and both vary on HX-Request so a cached copy never answers the other.
func TestBlobRawDeflectsHTMX(t *testing.T) {
	t.Parallel()
	_, ts := newCodeBrowseServer(t)
	const path = "/api/v1/repos/alice/site/blob/main/src/foo.go?raw=1"
	res := doAuthGETWithHeader(t, ts, path, aliceToken, "HX-Request", "true")
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent || res.Header.Get("HX-Redirect") != path || len(body) != 0 {
		t.Fatalf("htmx raw = %d, HX-Redirect %q, body %q; want 204 to %s and no body", res.StatusCode, res.Header.Get("HX-Redirect"), body, path)
	}
	if !strings.Contains(res.Header.Get("Vary"), "HX-Request") {
		t.Errorf("htmx raw Vary = %q, want HX-Request", res.Header.Get("Vary"))
	}

	res = doAuthGET(t, ts, path, aliceToken)
	body, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), "package foo") {
		t.Fatalf("plain raw = %d %q, want 200 with the file", res.StatusCode, body)
	}
	if !strings.Contains(res.Header.Get("Vary"), "HX-Request") {
		t.Errorf("plain raw Vary = %q, want HX-Request", res.Header.Get("Vary"))
	}
}

// Branch names that contain a slash (gh-pr/<n>, user/feature) arrive
// percent-escaped in chi's {rev} param (chi routes against the raw path and
// does not unescape captured params). The code-browse API handlers must
// unescape rev before resolving the git ref. The raw-blob endpoint is what
// serves inline README images, so without this every embedded image 404s on
// non-default branches. The page handlers already cover this
// (TestTreePageResolvesSlashBranch); this pins the API side.
func TestCodeBrowseAPIResolvesSlashBranch(t *testing.T) {
	t.Parallel()
	srv, ts := newCodeBrowseServer(t)
	bare := registeredBare(t, srv, "alice", "site")
	if out, err := exec.Command("git", "--git-dir", bare, "branch", "gh-pr/7", "main").CombinedOutput(); err != nil {
		t.Fatalf("create slash branch: %v\n%s", err, out)
	}
	for _, path := range []string{
		"/api/v1/repos/alice/site/tree/gh-pr%2F7/",
		"/api/v1/repos/alice/site/blob/gh-pr%2F7/src/foo.go",
		"/api/v1/repos/alice/site/blob/gh-pr%2F7/src/foo.go?raw=1",
	} {
		res := doAuthGET(t, ts, path, aliceToken)
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Errorf("GET %s status = %d, want 200\n%s", path, res.StatusCode, body)
		}
	}
}

// TestRawContentType pins the XSS-hardening rule: raw blobs do not get
// executable inline types by default. SVG/HTML are served as text/plain,
// binary downloads as an octet-stream attachment, and only raster images
// stay inline. Rendered README image URLs may opt into safe inline SVG.
func TestRawContentType(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		path       string
		body       []byte
		inline     bool
		wantType   string
		wantAttach bool
	}{
		{"svg default is text", "icon.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), false, "text/plain; charset=utf-8", false},
		{"safe svg inline opt-in", "icon.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><path d="M0 0h10v10z"/></svg>`), true, "image/svg+xml; charset=utf-8", false},
		{"unsafe svg inline opt-in is text", "icon.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), true, "text/plain; charset=utf-8", false},
		{"linked svg inline opt-in", "icon.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><a href="https://x"><rect/></a></svg>`), true, "image/svg+xml; charset=utf-8", false},
		{"linked svg with unsafe child is text", "icon.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><a href="https://x"><script/></a></svg>`), true, "text/plain; charset=utf-8", false},
		{"html served as text", "page.html", []byte("<html><script>alert(1)</script></html>"), false, "text/plain; charset=utf-8", false},
		{"go source text", "main.go", []byte("package main"), false, "text/plain; charset=utf-8", false},
		{"png inline (case-insensitive)", "logo.PNG", []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a}, false, "image/png", false},
		{"binary downloads", "blob.bin", []byte{0x00, 0x01, 0x02, 0x03}, false, "application/octet-stream", true},
	}
	for _, tc := range cases {
		ct, _, att := rawContentType(tc.path, tc.body, tc.inline)
		if ct != tc.wantType || att != tc.wantAttach {
			t.Errorf("%s: rawContentType(%q) = (%q, %v), want (%q, %v)",
				tc.name, tc.path, ct, att, tc.wantType, tc.wantAttach)
		}
	}
}

// TestLooksSafeInlineSVG pins the decoded-token safety check (#257). The
// unsafe cases include character-reference spellings that a byte-level scan
// of the raw markup would miss but an XML parser decodes before the browser
// ever sees the attribute value.
func TestLooksSafeInlineSVG(t *testing.T) {
	t.Parallel()
	const ns = `xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"`
	cases := []struct {
		name string
		body string
		safe bool
	}{
		{"plain circle", `<svg ` + ns + `><circle cx="5" cy="5" r="4"/></svg>`, true},
		{"xml declaration and comment", `<?xml version="1.0" encoding="UTF-8"?><!-- logo --><svg ` + ns + `><rect width="1" height="1"/></svg>`, true},
		{"named html entity in text", `<svg ` + ns + `><text>a&nbsp;b &copy;</text></svg>`, true},
		{"use fragment and data raster image", `<svg ` + ns + `><defs><g id="d"/></defs><use href="#d"/><use xlink:href="#d"/><image href="data:image/png;base64,iVBORw0KGgo="/></svg>`, true},
		{"fill url fragment in style", `<svg ` + ns + `><style>.a{fill:url(#g)} .b{fill:url( "#g" )}</style><rect style="fill:url('#g')"/></svg>`, true},
		{"animate non-href attribute", `<svg ` + ns + `><rect><animate attributeName="opacity" from="0" to="1"/></rect></svg>`, true},

		{"empty", ``, false},
		{"not svg root", `<html><svg ` + ns + `/></html>`, false},
		{"malformed", `<svg ` + ns + `><rect></svg>`, false},
		{"unknown entity", `<svg ` + ns + `><text>&evil;</text></svg>`, false},
		{"doctype", `<!DOCTYPE svg><svg ` + ns + `/>`, false},
		{"entity declaration", `<!DOCTYPE svg [<!ENTITY x "javascript:alert(1)">]><svg ` + ns + `><a href="&x;"/></svg>`, false},
		{"xml-stylesheet pi", `<?xml-stylesheet href="https://evil/x.css" type="text/css"?><svg ` + ns + `/>`, false},
		{"script", `<svg ` + ns + `><script>alert(1)</script></svg>`, false},
		{"script with case", `<svg ` + ns + `><SCRIPT/></svg>`, false},
		{"foreignObject", `<svg ` + ns + `><foreignObject><div/></foreignObject></svg>`, false},
		{"iframe", `<svg ` + ns + `><iframe/></svg>`, false},
		{"embed", `<svg ` + ns + `><embed src="#x"/></svg>`, false},
		{"object", `<svg ` + ns + `><object/></svg>`, false},
		{"anchor", `<svg ` + ns + `><a href="https://x"><rect/></a></svg>`, false},
		{"onload", `<svg ` + ns + ` onload="alert(1)"><rect/></svg>`, false},
		{"onclick nested", `<svg ` + ns + `><rect onclick="alert(1)"/></svg>`, false},
		{"xlink href encoded https", `<svg ` + ns + `><image xlink:href="&#104;ttps://evil/p.png"/></svg>`, false},
		{"href encoded javascript", `<svg ` + ns + `><image href="&#106;avascript:alert(1)"/></svg>`, false},
		{"href hex encoded", `<svg ` + ns + `><image href="&#x68;ttps://evil/p.png"/></svg>`, false},
		{"href external https", `<svg ` + ns + `><image href="https://evil/p.png"/></svg>`, false},
		{"href protocol relative", `<svg ` + ns + `><image href="//evil/p.png"/></svg>`, false},
		{"href relative path", `<svg ` + ns + `><image href="other.png"/></svg>`, false},
		{"href whitespace split scheme", "<svg " + ns + `><image href="java&#10;script:alert(1)"/></svg>`, false},
		{"href data svg", `<svg ` + ns + `><image href="data:image/svg+xml;base64,PHN2Zy8+"/></svg>`, false},
		{"href data html", `<svg ` + ns + `><image href="data:text/html,x"/></svg>`, false},
		{"use external", `<svg ` + ns + `><use href="https://evil/s.svg#a"/></svg>`, false},
		{"use data", `<svg ` + ns + `><use href="data:image/png;base64,AA=="/></svg>`, false},
		{"animate href", `<svg ` + ns + `><image href="#a"><animate attributeName="href" to="https://evil/p.png"/></image></svg>`, false},
		{"set xlink href", `<svg ` + ns + `><image xlink:href="#a"><set attributeName="xlink:href" to="https://evil/p.png"/></image></svg>`, false},
		{"style element external url", `<svg ` + ns + `><style>.a{fill:url(https://evil/p.png)}</style></svg>`, false},
		{"style element import", `<svg ` + ns + `><style>@import "https://evil/x.css";</style></svg>`, false},
		{"style element encoded url", `<svg ` + ns + `><style>.a{fill:url(&#104;ttps://evil/p.png)}</style></svg>`, false},
		{"style element css escape", `<svg ` + ns + `><style>.a{fill:u\72l(https://evil/p.png)}</style></svg>`, false},
		{"style attribute external url", `<svg ` + ns + `><rect style="fill:url(https://evil/p.png)"/></svg>`, false},
		{"style attribute expression", `<svg ` + ns + `><rect style="width:expression(alert(1))"/></svg>`, false},
		{"xml base", `<svg ` + ns + ` xml:base="https://evil/"><image href="#a"/></svg>`, false},
		{"binary", "<svg\x00/>", false},

		// Style text is concatenated across comment/CDATA boundaries and may
		// not contain child elements; presentation and SMIL attributes are
		// checked as CSS; every element must be in the SVG namespace; the
		// body has size and depth caps.
		{"style comment split", `<svg ` + ns + `><style>u<!-- -->rl(https://evil/x)</style></svg>`, false},
		{"style cdata split", `<svg ` + ns + `><style>u<![CDATA[rl(https://evil/x)]]></style></svg>`, false},
		{"style child element", `<svg ` + ns + `><style>@imp<b/>ort "https://evil/x.css";</style></svg>`, false},
		{"style nested in style", `<svg ` + ns + `><style>u<style>x</style>rl(https://evil/x)</style></svg>`, false},
		{"fill attribute external url", `<svg ` + ns + `><rect fill="url(https://evil/x.svg#g)"/></svg>`, false},
		{"filter attribute external url", `<svg ` + ns + `><rect filter="url(https://evil/x.svg#f)"/></svg>`, false},
		{"cursor attribute external url", `<svg ` + ns + `><rect cursor="url(https://evil/c.cur)"/></svg>`, false},
		{"fill attribute css escape", `<svg ` + ns + `><rect fill="u\72l(https://evil/x.svg#g)"/></svg>`, false},
		{"animate to external url", `<svg ` + ns + `><rect><animate attributeName="fill" to="url(https://evil/x.svg#g)"/></rect></svg>`, false},
		{"xhtml img srcset", `<svg ` + ns + `><h:img xmlns:h="http://www.w3.org/1999/xhtml" srcset="https://evil/x.png 1x"/></svg>`, false},
		{"xhtml namespaced root", `<svg xmlns="http://www.w3.org/1999/xhtml"><rect/></svg>`, false},
		{"no namespace root", `<svg><rect/></svg>`, false},
		{"over size cap", `<svg ` + ns + `><!--` + strings.Repeat("x", maxInlineSVGBytes) + `--></svg>`, false},
		{"over depth cap", `<svg ` + ns + `>` + strings.Repeat("<g>", maxInlineSVGDepth) + strings.Repeat("</g>", maxInlineSVGDepth) + `</svg>`, false},
		{"style attribute image-set", `<svg ` + ns + `><rect style="cursor:image-set('https://evil/c.png' 1x)"/></svg>`, false},
		{"style attribute image-set encoded quotes", `<svg ` + ns + `><rect style="mask:image-set(&quot;https://evil/m.png&quot; 1x)"/></svg>`, false},
		{"style element image function", `<svg ` + ns + `><style>.a{background:image("https://evil/b.png")}</style></svg>`, false},

		{"two style elements fragment urls", `<svg ` + ns + `><style>.a{fill:url(#g)}</style><style>.b{fill:url(#h)}</style></svg>`, true},
		{"fill attribute fragment url", `<svg ` + ns + `><rect fill="url(#g)"/><rect><animate attributeName="fill" to="url(#h)"/></rect></svg>`, true},
		{"under depth cap", `<svg ` + ns + `>` + strings.Repeat("<g>", 100) + strings.Repeat("</g>", 100) + `</svg>`, true},

		// Inline data: fonts and rasters in CSS stay inside the file, the way
		// Excalidraw exports embed their @font-face. SVG data, other types,
		// and anything after the payload are still checked.
		{"style font-face data font", `<svg ` + ns + `><defs><style class="style-fonts">
      @font-face { font-family: Excalifont; src: url(data:font/woff2;base64,d09GMgABAAAAABr0AA4+/=); }</style></defs><text font-family="Excalifont">x</text></svg>`, true},
		{"style quoted data font and raster", `<svg ` + ns + `><style>@font-face{src:url("data:font/woff;base64,AA==")} .a{fill:url('data:image/png;base64,iVBORw0KGgo=')}</style></svg>`, true},
		{"style data svg", `<svg ` + ns + `><style>.a{fill:url(data:image/svg+xml;base64,PHN2Zy8+)}</style></svg>`, false},
		{"style data html", `<svg ` + ns + `><style>@font-face{src:url(data:text/html,x)}</style></svg>`, false},
		{"style data font then external url", `<svg ` + ns + `><style>@font-face{src:url(data:font/woff2;base64,AA==), url(https://evil/f.woff2)}</style></svg>`, false},
		{"attribute data font then external url", `<svg ` + ns + `><rect style="fill:url(data:font/woff2,x)url(https://evil/p.png)"/></svg>`, false},
	}
	for _, tc := range cases {
		if got := looksSafeInlineSVG([]byte(tc.body)); got != tc.safe {
			t.Errorf("%s: looksSafeInlineSVG = %v, want %v", tc.name, got, tc.safe)
		}
	}
}

// TestStripSVGLinks pins the <a> rewrite that lets diagrams with linked
// nodes render inline: each SVG anchor becomes a <g> (a <tspan> inside
// text) that keeps its styling attributes and children and loses every
// link attribute, and every other byte stays as it was. Anchors the rewrite
// cannot carry over safely refuse the whole file, which then fails the
// safety check as before.
func TestStripSVGLinks(t *testing.T) {
	t.Parallel()
	const ns = `xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"`
	cases := []struct {
		name string
		body string
		want string // "" with ok=false means refused
		ok   bool
	}{
		{"no anchor is unchanged", `<svg ` + ns + `><rect width="1"/></svg>`, `<svg ` + ns + `><rect width="1"/></svg>`, true},
		{"anchor becomes group", `<svg ` + ns + `><a href="https://example.com/runbooks"><rect/></a></svg>`, `<svg ` + ns + `><g><rect/></g></svg>`, true},
		{"styling attributes kept", `<svg ` + ns + `><a xlink:href="https://x" target="_blank" transform="translate(1 2)" class="n" fill="#f00"><rect/></a></svg>`,
			`<svg ` + ns + `><g transform="translate(1 2)" class="n" fill="#f00"><rect/></g></svg>`, true},
		{"attribute values re-escaped", `<svg ` + ns + `><a href="#x" id="a&amp;b" style="font-family:&quot;Inter&quot;"><rect/></a></svg>`,
			`<svg ` + ns + `><g id="a&amp;b" style="font-family:&#34;Inter&#34;"><rect/></g></svg>`, true},
		{"xml space kept", `<svg ` + ns + `><a href="#x" xml:space="preserve"><rect/></a></svg>`, `<svg ` + ns + `><g xml:space="preserve"><rect/></g></svg>`, true},
		{"self-closing anchor", `<svg ` + ns + `><a href="https://x"/></svg>`, `<svg ` + ns + `><g></g></svg>`, true},
		{"nested anchors", `<svg ` + ns + `><a href="https://x"><a href="https://y"><rect/></a></a></svg>`, `<svg ` + ns + `><g><g><rect/></g></g></svg>`, true},
		{"anchor in text becomes tspan", `<svg ` + ns + `><text>see <a href="https://x">docs</a></text></svg>`, `<svg ` + ns + `><text>see <tspan>docs</tspan></text></svg>`, true},
		{"prefixed svg anchor", `<s:svg xmlns:s="http://www.w3.org/2000/svg"><s:a href="https://x"><s:rect/></s:a></s:svg>`, `<s:svg xmlns:s="http://www.w3.org/2000/svg"><g><s:rect/></g></s:svg>`, true},
		{"non-svg anchor left alone", `<svg ` + ns + `><h:a xmlns:h="http://www.w3.org/1999/xhtml" href="https://x"/></svg>`, `<svg ` + ns + `><h:a xmlns:h="http://www.w3.org/1999/xhtml" href="https://x"/></svg>`, true},

		{"anchor declares namespace", `<svg ` + ns + `><a xmlns:k="urn:k" href="https://x"><rect k:v="1"/></a></svg>`, "", false},
		{"anchor declares default namespace", `<svg ` + ns + `><a xmlns="http://www.w3.org/2000/svg" href="https://x"><rect/></a></svg>`, "", false},
		{"anchor other namespaced attribute", `<svg ` + ns + ` xmlns:k="urn:k"><a k:v="1" href="https://x"><rect/></a></svg>`, "", false},
		{"malformed", `<svg ` + ns + `><a href="https://x"><rect></a></svg>`, "", false},
	}
	for _, tc := range cases {
		got, ok := stripSVGLinks([]byte(tc.body))
		if ok != tc.ok || string(got) != tc.want {
			t.Errorf("%s: stripSVGLinks = (%q, %v), want (%q, %v)", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

// seedBlobBranch commits a single file onto a fresh branch of the bare repo
// (no parent) so a test can fetch it through the raw endpoint.
func seedBlobBranch(t *testing.T, bare, branch, name string, body []byte) {
	t.Helper()
	run := func(stdin []byte, args ...string) string {
		cmd := newGitCmd(bare, args...)
		cmd.Env = append(cmd.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		if stdin != nil {
			cmd.Stdin = strings.NewReader(string(stdin))
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	blob := run(body, "hash-object", "-w", "--stdin")
	tree := run([]byte("100644 blob "+blob+"\t"+name+"\n"), "mktree")
	commit := run(nil, "commit-tree", tree, "-m", "seed "+name)
	run(nil, "update-ref", "refs/heads/"+branch, commit)
}

// TestBlobRawSVGHeaders pins the response headers on an inline SVG (#257):
// the middleware's frame-ancestors 'none' must survive the handler's CSP
// amendment, the sandbox directive must be present, img-src must not admit
// https: (so a missed external href cannot beacon), and nosniff stays set.
// An SVG that fails the safety check is served as text/plain instead.
func TestBlobRawSVGHeaders(t *testing.T) {
	t.Parallel()
	srv, ts := newCodeBrowseServer(t)
	bare := registeredBare(t, srv, "alice", "site")
	seedBlobBranch(t, bare, "safe-svg", "logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`))
	seedBlobBranch(t, bare, "unsafe-svg", "logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="&#104;ttps://evil/p.png"/></svg>`))
	seedBlobBranch(t, bare, "linked-svg", "logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><a href="https://example.com/runbooks"><circle r="4"/></a></svg>`))

	res := doAuthGET(t, ts, "/api/v1/repos/alice/site/blob/safe-svg/logo.svg?raw=1&inline_image=1", aliceToken)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/svg+xml") {
		t.Errorf("Content-Type = %q, want image/svg+xml", ct)
	}
	if got := res.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := res.Header.Get("Cache-Control"); got != cachePrivate {
		t.Errorf("Cache-Control = %q, want %q so a CDN never stores a private blob", got, cachePrivate)
	}
	csp := res.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "frame-ancestors 'none'", "script-src 'none'", "img-src data:", "font-src data:", "sandbox"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP missing %q: %s", want, csp)
		}
	}
	if strings.Contains(csp, "https:") {
		t.Errorf("CSP img-src still admits https: %s", csp)
	}
	inlineETag := res.Header.Get("ETag")

	// The same blob served as text has its own ETag, so a cache holding one
	// representation never revalidates into the other.
	res = doAuthGET(t, ts, "/api/v1/repos/alice/site/blob/safe-svg/logo.svg?raw=1", aliceToken)
	res.Body.Close()
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("non-inline Content-Type = %q, want text/plain", ct)
	}
	if textETag := res.Header.Get("ETag"); inlineETag == "" || textETag == inlineETag {
		t.Errorf("inline ETag %q and text ETag %q must both be set and differ", inlineETag, textETag)
	}

	// A linked diagram renders inline with its links stripped; the plain
	// raw view still serves the blob's own bytes.
	res = doAuthGET(t, ts, "/api/v1/repos/alice/site/blob/linked-svg/logo.svg?raw=1&inline_image=1", aliceToken)
	linked, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/svg+xml") {
		t.Errorf("linked Content-Type = %q, want image/svg+xml", ct)
	}
	if want := `<svg xmlns="http://www.w3.org/2000/svg"><g><circle r="4"/></g></svg>`; string(linked) != want {
		t.Errorf("linked body = %q, want %q", linked, want)
	}
	res = doAuthGET(t, ts, "/api/v1/repos/alice/site/blob/linked-svg/logo.svg?raw=1", aliceToken)
	plain, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(plain), `href="https://example.com/runbooks"`) {
		t.Errorf("plain raw body = %q, want the blob unchanged", plain)
	}

	res = doAuthGET(t, ts, "/api/v1/repos/alice/site/blob/unsafe-svg/logo.svg?raw=1&inline_image=1", aliceToken)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("unsafe status = %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("unsafe Content-Type = %q, want text/plain", ct)
	}
	if csp := res.Header.Get("Content-Security-Policy"); csp != "default-src 'none'; frame-ancestors 'none'" {
		t.Errorf("unsafe CSP = %q, want the untouched machine-route policy", csp)
	}
}

func TestSVGResponseCSP(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, base, want string
	}{
		{"machine policy", "default-src 'none'; frame-ancestors 'none'",
			"default-src 'none'; frame-ancestors 'none'; script-src 'none'; img-src data:; font-src data:; style-src 'unsafe-inline'; sandbox"},
		{"empty base", "",
			"default-src 'none'; frame-ancestors 'none'; script-src 'none'; img-src data:; font-src data:; style-src 'unsafe-inline'; sandbox"},
		{"base directive overridden", "default-src 'none'; img-src 'self' https:; frame-ancestors 'none'",
			"default-src 'none'; frame-ancestors 'none'; script-src 'none'; img-src data:; font-src data:; style-src 'unsafe-inline'; sandbox"},
	}
	for _, tc := range cases {
		if got := svgResponseCSP(tc.base); got != tc.want {
			t.Errorf("%s: svgResponseCSP(%q)\n got %q\nwant %q", tc.name, tc.base, got, tc.want)
		}
	}
}

// TestCacheControlThroughRouter checks the policy on the real middleware
// chain: an anonymous request refused before any handler runs, a private
// raw image, and a public route that opts back into shared caching.
func TestCacheControlThroughRouter(t *testing.T) {
	t.Parallel()
	srv, ts := newCodeBrowseServer(t)
	bare := registeredBare(t, srv, "alice", "site")
	seedBlobBranch(t, bare, "png", "logo.png", []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a})
	const pngURL = "/api/v1/repos/alice/site/blob/png/logo.png?raw=1"

	res := doAuthGET(t, ts, pngURL, aliceToken)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("png status = %d", res.StatusCode)
	}
	if got := res.Header.Get("Cache-Control"); got != cachePrivate {
		t.Errorf("png Cache-Control = %q, want %q", got, cachePrivate)
	}

	anon, err := http.Get(ts.URL + pngURL)
	if err != nil {
		t.Fatal(err)
	}
	anon.Body.Close()
	if anon.StatusCode == 200 {
		t.Fatalf("anonymous raw blob status = 200, want a refusal")
	}
	if got := anon.Header.Get("Cache-Control"); got != cachePrivate {
		t.Errorf("anonymous refusal Cache-Control = %q, want %q", got, cachePrivate)
	}

	robots, err := http.Get(ts.URL + "/robots.txt")
	if err != nil {
		t.Fatal(err)
	}
	robots.Body.Close()
	if got := robots.Header.Get("Cache-Control"); got != "public, max-age=3600" {
		t.Errorf("robots.txt Cache-Control = %q, want its public policy", got)
	}
}

// A tree listing names each entry's object id, so a client holding a copy
// of a file (gs repo commit) can tell whether it changed without
// downloading it.
func TestTreeJSONListsObjectIDs(t *testing.T) {
	t.Parallel()
	f := newCommitsFixture(t)
	res := doAuthGET(t, f.ts, "/api/v1/repos/alice/site/tree/main/", aliceToken)
	var tree struct {
		Entries []struct{ Name, SHA string }
	}
	if err := json.NewDecoder(res.Body).Decode(&tree); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	want := map[string]string{"README.md": f.git(t, "rev-parse", "main:README.md"), "src": f.git(t, "rev-parse", "main:src")}
	got := map[string]string{}
	for _, e := range tree.Entries {
		got[e.Name] = e.SHA
	}
	for name, sha := range want {
		if got[name] != sha {
			t.Errorf("%s sha = %q; want %q", name, got[name], sha)
		}
	}
}
