package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
)

// TestDistCacheControl pins /static/dist/ caching: vite's content-hashed files
// are immutable, unhashed dotfiles revalidate, and a missing chunk (a new
// page's URL reaching an old instance mid-deploy) is never stored.
func TestDistCacheControl(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"bootstrap-8LRv2P3O.js":       {Data: []byte("x")},
		"chunks/shared-Dq9RvOzg.js":   {Data: []byte("x")},
		".vite/manifest.json":         {Data: []byte("{}")},
		".gitkeep":                    {},
		"assets/diff-viewer-abc1.css": {Data: []byte("x")},
	}
	for name, want := range map[string]string{
		"bootstrap-8LRv2P3O.js":       cacheImmutable,
		"/chunks/shared-Dq9RvOzg.js":  cacheImmutable,
		"assets/diff-viewer-abc1.css": cacheImmutable,
		".vite/manifest.json":         cacheRevalidate,
		".gitkeep":                    cacheRevalidate,
		"chunks":                      cacheRevalidate,
		"":                            cacheRevalidate,
		"bootstrap-NEWHASH1.js":       cacheNoStore,
	} {
		if got := distCacheControl(fsys, name); got != want {
			t.Errorf("distCacheControl(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestModulePreloads pins the review page's preload set: each island chunk
// plus its transitive static imports from the vite manifest, deduplicated,
// with unknown or empty URLs skipped.
func TestModulePreloads(t *testing.T) {
	t.Parallel()
	s := &Server{manifest: &manifest{entries: map[string]manifestEntry{
		"_shared-A.js":                 {File: "chunks/shared-A.js"},
		"_mutations-B.js":              {File: "chunks/mutations-B.js", Imports: []string{"_shared-A.js"}},
		"widgets/shared/bootstrap.ts":  {File: "bootstrap-C.js", Imports: []string{"_shared-A.js"}},
		"widgets/diff-viewer/index.ts": {File: "diff-viewer-D.js", Imports: []string{"_shared-A.js", "_mutations-B.js"}},
		"widgets/analytics/index.ts":   {File: "analytics-E.js"},
	}}}
	got := s.modulePreloads(s.bootstrapSrc(), "", s.widgetSrc("diff-viewer"), "/static/dist/unknown.js")
	want := []string{
		"/static/dist/bootstrap-C.js",
		"/static/dist/chunks/shared-A.js",
		"/static/dist/diff-viewer-D.js",
		"/static/dist/chunks/mutations-B.js",
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("modulePreloads = %v, want %v", got, want)
	}
	if got := (&Server{}).modulePreloads("/static/dist/bootstrap-C.js"); got != nil {
		t.Errorf("modulePreloads without a manifest = %v, want nil", got)
	}
}

// The action panel's confirm steps are a lazy chunk (a dynamic import): the
// page must not modulepreload it, and it is served like every hashed chunk,
// immutably.
func TestLazyConfirmsChunkIsNotPreloaded(t *testing.T) {
	t.Parallel()
	s := &Server{manifest: &manifest{entries: map[string]manifestEntry{
		"_shared-A.js":                      {File: "chunks/shared-A.js"},
		"_preload-helper-P.js":              {File: "chunks/preload-helper-P.js"},
		"widgets/action-panel/index.ts":     {File: "action-panel-F.js", Imports: []string{"_shared-A.js", "_preload-helper-P.js"}},
		"widgets/action-panel/confirms.tsx": {File: "chunks/confirms-G.js", Imports: []string{"_shared-A.js"}},
	}}}
	got := strings.Join(s.modulePreloads(s.widgetSrc("action-panel")), " ")
	if strings.Contains(got, "confirms") || !strings.Contains(got, "preload-helper-P.js") {
		t.Errorf("modulePreloads = %s; want the entry and its static imports, never the lazy confirms chunk", got)
	}
	fsys := fstest.MapFS{"chunks/confirms-G.js": {Data: []byte("x")}}
	if cc := distCacheControl(fsys, "chunks/confirms-G.js"); cc != cacheImmutable {
		t.Errorf("confirms chunk Cache-Control = %q; want immutable", cc)
	}
}

// An island that may not be built resolves only when the manifest has it:
// the page mounts nothing rather than a chunk that 404s.
func TestBuiltWidgetSrc(t *testing.T) {
	t.Parallel()
	if got := (&Server{}).builtWidgetSrc("contribution-chart"); got != "" {
		t.Errorf("no manifest: %q, want none", got)
	}
	s := &Server{manifest: &manifest{entries: map[string]manifestEntry{
		"widgets/diff-viewer/index.ts": {File: "diff-viewer-A.js"},
	}}}
	if got := s.builtWidgetSrc("contribution-chart"); got != "" {
		t.Errorf("not in the manifest: %q, want none", got)
	}
	s.manifest.entries["widgets/contribution-chart/index.ts"] = manifestEntry{File: "contribution-chart-B.js"}
	if got := s.builtWidgetSrc("contribution-chart"); got != "/static/dist/contribution-chart-B.js" {
		t.Errorf("built: %q", got)
	}
}

// TestDevAssetsProxy pins the dev-mode /static/dist/ proxy: the prefix is
// stripped before the request reaches vite, and the browser's Host header
// is kept.
func TestDevAssetsProxy(t *testing.T) {
	t.Parallel()
	var gotPath, gotHost string
	vite := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotHost = r.URL.Path, r.Host
	}))
	defer vite.Close()
	target, err := url.Parse(vite.URL)
	if err != nil {
		t.Fatal(err)
	}
	h := (&Server{devProxy: target}).assetsHandler()

	req := httptest.NewRequest(http.MethodGet, "http://gitstack.test/static/dist/src/app.ts?v=1", nil)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if gotPath != "/src/app.ts" {
		t.Errorf("vite saw path %q, want /src/app.ts", gotPath)
	}
	if gotHost != "gitstack.test" {
		t.Errorf("vite saw Host %q, want gitstack.test", gotHost)
	}
}
