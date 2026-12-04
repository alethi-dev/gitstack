package server_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/marketing"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// siteDevCheckout is a checkout with one doc, one post with a diagram, and
// a draft post, which the site serves from disk for the rest of the test.
// write rewrites a file under marketing/content, stamped one second later
// than the last write so the change counts even within one clock tick.
func siteDevCheckout(t *testing.T) (root string, write func(rel, body string)) {
	t.Helper()
	root = t.TempDir()
	stamp := time.Unix(1_700_000_000, 0)
	write = func(rel, body string) {
		t.Helper()
		path := filepath.Join(root, "marketing", "content", rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		stamp = stamp.Add(time.Second)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	write("docs/01-start.md", "---\ntitle: Start\ndescription: Where to start.\n---\n\n# Start\n\nFirst version.\n\n- one\n- two\n")
	write("blog/2026-07-01-hello.md", "---\ntitle: Hello\ndescription: A post.\n---\n\n# Hello\n\nIntro.\n\n![Flow](/assets/blog/hello/flow.abcdef12.svg#themed)\n")
	write("blog/diagrams/hello/flow.excalidraw", "{}")
	write("blog/2026-08-01-wip.md", "---\ntitle: Work in progress\ndescription: Not yet.\ndraft: true\n---\n\n# Work in progress\n\nDraft text.\n")
	marketing.ServeFromDisk(root)
	t.Cleanup(func() { marketing.ServeFromDisk("") })
	return root, write
}

// In dev mode a post names its file on the prose, its blocks their lines
// (frontmatter counted) and its diagram the .excalidraw source.
func TestSiteDevMode_BlogPost(t *testing.T) {
	siteDevCheckout(t)
	_, hs, _ := testutil.NewTestServer(t)
	resp, body := siteGet(t, hs.URL+"/blog/hello", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d:\n%s", resp.StatusCode, body)
	}
	doc := htmltest.Parse(t, body)
	doc.Assert(
		`[data-site-article] .site-prose[data-src-file="marketing/content/blog/2026-07-01-hello.md"]`,
		`.site-prose > h1[data-src-lines="6-6"]`,
		`.site-prose > p[data-src-lines="8-8"]`,
		`.site-prose > p[data-src-lines="10-10"] .site-themed[data-src-asset="marketing/content/blog/diagrams/hello/flow.excalidraw"]`,
	)
}

// A docs page carries the same tags, list items included.
func TestSiteDevMode_DocsPage(t *testing.T) {
	siteDevCheckout(t)
	_, hs, _ := testutil.NewTestServer(t)
	resp, body := siteGet(t, hs.URL+"/docs/start", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d:\n%s", resp.StatusCode, body)
	}
	doc := htmltest.Parse(t, body)
	doc.Assert(
		`[data-site-article] .site-prose[data-src-file="marketing/content/docs/01-start.md"]`,
		`.site-prose > h1[data-src-lines="6-6"]`,
		`.site-prose > ul[data-src-lines="10-11"] > li[data-src-lines="10-10"]`,
		`.site-prose > ul > li[data-src-lines="11-11"]`,
	)
}

// A saved edit shows on the next request, with no restart.
func TestSiteDevMode_Reload(t *testing.T) {
	_, write := siteDevCheckout(t)
	_, hs, _ := testutil.NewTestServer(t)
	if _, body := siteGet(t, hs.URL+"/docs/start", ""); !strings.Contains(body, "First version.") {
		t.Fatalf("first render lacks the text:\n%s", body)
	}
	write("docs/01-start.md", "---\ntitle: Start\ndescription: Where to start.\n---\n\n# Start\n\nSecond version.\n")
	_, body := siteGet(t, hs.URL+"/docs/start", "")
	if !strings.Contains(body, "Second version.") || strings.Contains(body, "First version.") {
		t.Errorf("after the edit the page still shows the old text:\n%s", body)
	}
}

// Dev mode serves a draft post and lists it; the embedded site does
// neither.
func TestSiteDevMode_Drafts(t *testing.T) {
	siteDevCheckout(t)
	_, hs, _ := testutil.NewTestServer(t)
	if resp, body := siteGet(t, hs.URL+"/blog/wip", ""); resp.StatusCode != http.StatusOK || !strings.Contains(body, "Draft text.") {
		t.Errorf("dev mode: /blog/wip = %d", resp.StatusCode)
	}
	if _, body := siteGet(t, hs.URL+"/blog", ""); !strings.Contains(body, `href="/blog/wip"`) {
		t.Error("dev mode: the blog index does not list the draft")
	}
	marketing.ServeFromDisk("")
	if resp, _ := siteGet(t, hs.URL+"/blog/wip", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("embedded: /blog/wip = %d; want 404", resp.StatusCode)
	}
}

// Outside dev mode no page carries a data-src-* attribute.
func TestSitePages_NoSourceTags(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	paths := []string{"/blog"}
	for _, p := range marketing.Docs() {
		paths = append(paths, "/docs/"+p.Slug)
	}
	for _, p := range marketing.Blog() {
		paths = append(paths, "/blog/"+p.Slug)
	}
	for _, path := range paths {
		_, body := siteGet(t, hs.URL+path, "")
		for _, attr := range []string{"data-src-file", "data-src-lines", "data-src-asset"} {
			if strings.Contains(body, attr) {
				t.Errorf("%s carries %s", path, attr)
			}
		}
	}
}

// A docs page's {{release}} names the release marketing.SetRelease reports
// (the server's newest published release), from the request after it
// moves, in the page and in its markdown.
func TestSiteDocsRelease(t *testing.T) {
	_, write := siteDevCheckout(t)
	write("docs/02-up.md", "---\ntitle: Up\n---\n\n# Up\n\nRun `curl -O .../v{{release}}/compose.yaml`.\n")
	newest := "9.9.9"
	marketing.SetRelease(func() string { return newest })
	t.Cleanup(func() { marketing.SetRelease(nil) })
	_, hs, _ := testutil.NewTestServer(t)
	for _, v := range []string{"9.9.9", "9.9.10"} {
		newest = v
		for _, path := range []string{"/docs/up", "/docs/up.md"} {
			resp, body := siteGet(t, hs.URL+path, "")
			if resp.StatusCode != http.StatusOK || !strings.Contains(body, "/v"+v+"/compose.yaml") || strings.Contains(body, marketing.ReleasePlaceholder) {
				t.Errorf("release %s: %s = %d, want it to name /v%s/compose.yaml:\n%s", v, path, resp.StatusCode, v, body)
			}
		}
	}
}
