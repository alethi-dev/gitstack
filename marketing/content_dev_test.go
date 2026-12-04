package marketing

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
)

// writeContent writes a file under root/marketing/content and stamps it
// with mtime, so a rewrite within one clock tick still counts as a change.
func writeContent(t *testing.T, root, rel, body string, mtime time.Time) {
	t.Helper()
	path := filepath.Join(root, "marketing", "content", rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// devContentRoot is a checkout with one doc and one post, served from disk
// for the rest of the test.
func devContentRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	at := time.Unix(1_700_000_000, 0)
	writeContent(t, root, "docs/01-start.md", "---\ntitle: Start\n---\n# Start\n\nFirst version.\n", at)
	writeContent(t, root, "blog/2026-07-01-hello.md", "# Hello\n\nA post.\n", at)
	ServeFromDisk(root)
	t.Cleanup(func() { ServeFromDisk("") })
	return root
}

// In dev mode the content comes from disk and a saved change shows on the
// next call, with a new ContentVersion.
func TestServeFromDisk_Reloads(t *testing.T) {
	root := devContentRoot(t)
	doc, _, ok := FindDoc("start")
	if !ok || doc.Body != "# Start\n\nFirst version.\n" {
		t.Fatalf("doc = %+v, %v", doc, ok)
	}
	before := ContentVersion()
	if before == "" {
		t.Fatal("ContentVersion is empty in dev mode")
	}
	if again := ContentVersion(); again != before {
		t.Errorf("unchanged files: version %q then %q", before, again)
	}

	writeContent(t, root, "docs/01-start.md", "---\ntitle: Start\n---\n# Start\n\nSecond version.\n", time.Unix(1_700_000_100, 0))
	if doc, _, _ := FindDoc("start"); doc.Body != "# Start\n\nSecond version.\n" {
		t.Errorf("after the edit, body = %q", doc.Body)
	}
	if after := ContentVersion(); after == before {
		t.Errorf("version unchanged after an edit: %q", after)
	}

	writeContent(t, root, "blog/2026-08-01-new.md", "# New\n", time.Unix(1_700_000_200, 0))
	if _, _, ok := FindPost("new"); !ok {
		t.Error("a new post did not show up")
	}
}

// Dev mode serves drafts; the embedded content never does.
func TestServeFromDisk_Drafts(t *testing.T) {
	root := devContentRoot(t)
	writeContent(t, root, "blog/2026-09-01-wip.md", "---\ntitle: WIP\ndraft: true\n---\n# WIP\n", time.Unix(1_700_000_300, 0))
	if _, _, ok := FindPost("wip"); !ok {
		t.Error("dev mode hides a draft post")
	}
	ServeFromDisk("")
	if _, _, ok := FindPost("wip"); ok {
		t.Error("the embedded content serves a draft")
	}
}

// Switching back serves the embedded content again.
func TestServeFromDisk_Off(t *testing.T) {
	devContentRoot(t)
	dev := ContentVersion()
	ServeFromDisk("")
	if v := ContentVersion(); v == "" || v == dev {
		t.Errorf("ContentVersion = %q after switching back; want the embedded content's, not \"\" or dev mode's %q", v, dev)
	}
	if _, _, ok := FindDoc("start"); ok {
		t.Error("the disk content is still served")
	}
	if _, _, ok := FindDoc("getting-started"); !ok {
		t.Error("the embedded content is not served")
	}
}

// Every page knows its file's repo path and the line its body starts on,
// so the renderer can number the body's lines as the file's.
func TestPageSource(t *testing.T) {
	devContentRoot(t)
	doc, _, _ := FindDoc("start")
	if doc.Source != "marketing/content/docs/01-start.md" || doc.BodyLine != 4 {
		t.Errorf("doc source %q line %d; want marketing/content/docs/01-start.md line 4", doc.Source, doc.BodyLine)
	}
	post, _, _ := FindPost("hello")
	if post.Source != "marketing/content/blog/2026-07-01-hello.md" || post.BodyLine != 1 {
		t.Errorf("post source %q line %d; want line 1 (no frontmatter)", post.Source, post.BodyLine)
	}
	ServeFromDisk("")
	for _, p := range append(Docs(), Blog()...) {
		if _, err := os.Stat(filepath.Join("..", p.Source)); err != nil {
			t.Errorf("%s: Source %q is not the file: %v", p.Slug, p.Source, err)
		}
	}
}

// In dev mode Handler serves the checkout's public files, so an image
// exported after startup loads.
func TestServeFromDisk_PublicFiles(t *testing.T) {
	root := devContentRoot(t)
	path := filepath.Join(root, "marketing", "public", "assets", "blog", "hello", "new.svg")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("<svg></svg>"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/blog/hello/new.svg", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "<svg></svg>" {
		t.Errorf("dev: GET new.svg = %d %q", rec.Code, rec.Body.String())
	}
	ServeFromDisk("")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/blog/hello/new.svg", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("embedded: GET new.svg = %d; want 404", rec.Code)
	}
}

// An exported diagram's source is its .excalidraw file; any other image is
// its own file under public/.
func TestAssetSource(t *testing.T) {
	const diagram = "/assets/blog/one-page-three-speeds/speeds-map.97ed3c80.svg#themed"
	if got := AssetSource(diagram); got != "" {
		t.Errorf("embedded content: AssetSource = %q; want \"\"", got)
	}
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	ServeFromDisk(root)
	t.Cleanup(func() { ServeFromDisk("") })
	for src, want := range map[string]string{
		diagram: "marketing/content/blog/diagrams/one-page-three-speeds/speeds-map.excalidraw",
		"/assets/blog/one-page-three-speeds/review-page.2132950c.png": "marketing/public/assets/blog/one-page-three-speeds/review-page.2132950c.png",
		"/assets/blog/one-page-three-speeds/instant.ec8a1ad2.mp4":     "marketing/public/assets/blog/one-page-three-speeds/instant.ec8a1ad2.mp4",
		"/assets/blog/one-page-three-speeds/missing.svg":              "",
		"/assets/../content.go":                                       "",
		"https://example.com/a.png":                                   "",
		"//example.com/a.png":                                         "",
	} {
		if got := AssetSource(src); got != want {
			t.Errorf("AssetSource(%q) = %q; want %q", src, got, want)
		}
	}
}

// {{release}} follows SetRelease's answer on the next call, and falls back
// to buildinfo.Release when it has none (the release check is off or has
// not answered) or names no plain version.
func TestSetRelease(t *testing.T) {
	root := devContentRoot(t)
	writeContent(t, root, "docs/02-up.md", "---\ntitle: Up\n---\nRun `curl .../v{{release}}/compose.yaml`.\n", time.Unix(1_700_000_000, 0))
	newest := ""
	SetRelease(func() string { return newest })
	t.Cleanup(func() { SetRelease(nil) })
	body := func() string {
		t.Helper()
		doc, _, ok := FindDoc("up")
		if !ok {
			t.Fatal("no doc up")
		}
		return doc.Body
	}
	for _, c := range []struct{ newest, want string }{
		{"", buildinfo.Release},
		{"9.9.9", "9.9.9"},
		{"9.9.9; rm -rf /", buildinfo.Release},
		{"v9.9.10", buildinfo.Release},
		{"9.9.10", "9.9.10"},
	} {
		newest = c.newest
		if got, want := body(), "/v"+c.want+"/compose.yaml"; !strings.Contains(got, want) {
			t.Errorf("newest %q: body = %q; want it to contain %q", c.newest, got, want)
		}
		if Release() != c.want {
			t.Errorf("newest %q: Release() = %q; want %q", c.newest, Release(), c.want)
		}
	}

	// The embedded content moves with it too.
	ServeFromDisk("")
	newest = "9.9.9"
	before := ContentVersion()
	if again := ContentVersion(); again != before {
		t.Errorf("same release: version %q then %q", before, again)
	}
	newest = "9.9.10"
	if after := ContentVersion(); after == before {
		t.Errorf("version unchanged after the release moved: %q", after)
	}
}
