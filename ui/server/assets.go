package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httputil"
	"path"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
	"github.com/alethi-dev/gitstack/ui"
)

// appCSS returns the served stylesheet: the Tailwind-built base styles plus
// the chroma and tree-sitter stylesheets for the highlighters' class names,
// one per look (default, light, vivid dark, vivid light).
func appCSS() []byte {
	return []byte(strings.Join([]string{
		ui.AppCSS(),
		ChromaCSS(), ChromaCSSLight(), ChromaCSSVivid(), ChromaCSSVividLight(),
		treesitter.CSS(), treesitter.CSSLight(), treesitter.CSSVivid(), treesitter.CSSVividLight(),
	}, "\n"))
}

// shellJS returns the served page-shell script: ui.PageScript("shell.js")
// plus the ui-tour trigger. shell.js loads site-wide, so this makes the in-page highlight
// framework available on every page without threading a script tag through
// every templ layout. When the URL carries ?tour=<id>, load the ui-tour entry
// (resolved to its hashed chunk via the vite manifest); the entry
// self-registers tours and auto-starts from the query param.
func (s *Server) shellJS() []byte {
	return []byte(ui.PageScript("shell.js") + fmt.Sprintf("\n;(function(){try{if(new URLSearchParams(location.search).get('tour')){var s=document.createElement('script');s.type='module';s.src=%q;document.head.appendChild(s);}}catch(e){}})();\n", s.widgetSrc("ui-tour")))
}

// registerComposedAssets hands package ui the served bytes of the page assets
// this server composes, so their ?v= fingerprints (ui.AssetURL) cover exactly
// what the handlers below serve.
func (s *Server) registerComposedAssets() {
	ui.SetAsset("app.css", appCSS())
	ui.SetAsset("shell.js", s.shellJS())
}

// Cache lifetimes for fingerprinted page assets. A request whose ?v= matches
// the served bytes' fingerprint names those bytes forever, so it is cached
// immutably. A bare URL (an old cached page, a hand-typed link) keeps the
// short lifetime. A mismatched ?v= is a rolling deploy in flight: a new
// page's URL reached an old instance (or the reverse), so the bytes are not
// the ones the URL names; no-cache keeps the CDN and the browser from
// pinning them under that URL.
const (
	cacheImmutable  = "public, max-age=31536000, immutable"
	cacheShort      = "public, max-age=300"
	cacheRevalidate = "no-cache"
	cacheNoStore    = "no-store"
)

// versionedCacheControl picks the Cache-Control for a request to a
// fingerprinted asset whose current fingerprint is version.
func versionedCacheControl(r *http.Request, version string) string {
	switch v := r.URL.Query().Get("v"); v {
	case "":
		return cacheShort
	case version:
		return cacheImmutable
	default:
		return cacheRevalidate
	}
}

// staticAsset serves the page asset registered in package ui as name (see
// ui.AssetURL) at /static/<name>. Public (the auth middleware exempts
// /static/), so every asset loads on the login page before any session
// exists. The fingerprint doubles as the ETag, so a revalidation (bare or
// mismatched ?v=) is a 304 when nothing changed.
func (s *Server) staticAsset(name string) http.HandlerFunc {
	contentType := "text/javascript; charset=utf-8"
	switch path.Ext(name) {
	case ".css":
		contentType = "text/css; charset=utf-8"
	case ".woff2":
		contentType = "font/woff2"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		body, version, ok := ui.Asset(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", versionedCacheControl(r, version))
		w.Header().Set("ETag", `"`+version+`"`)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
	}
}

// manifest is the subset of vite's manifest.json we care about.
// Keyed by source path (e.g. "widgets/diff-viewer/index.ts"); the
// "file" field is the hashed output filename relative to outDir.
//
// Loaded once at startup; never mutated afterward, so no synchronization.
type manifest struct {
	entries map[string]manifestEntry
}

type manifestEntry struct {
	File    string   `json:"file"`
	Src     string   `json:"src,omitempty"`
	Imports []string `json:"imports,omitempty"` // manifest keys of static imports
}

// loadManifest reads ui/static/dist/.vite/manifest.json once at
// startup. Returns nil if missing or malformed; callers handle nil.
func loadManifest() *manifest {
	f, err := ui.StaticFS.Open("static/dist/.vite/manifest.json")
	if err != nil {
		return nil
	}
	defer f.Close()
	var raw map[string]manifestEntry
	if err := json.NewDecoder(f).Decode(&raw); err != nil {
		return nil
	}
	return &manifest{entries: raw}
}

// widgetSrc resolves a widget name (e.g. "diff-viewer") to a public
// URL under /static/dist/. Dev mode bypasses manifest and returns
// the raw vite-dev URL with HMR.
func (s *Server) widgetSrc(name string) string {
	if s.devProxy != nil {
		return "/static/dist/widgets/" + name + "/index.ts"
	}
	if s.manifest == nil {
		return "/static/dist/" + name + ".js"
	}
	key := "widgets/" + name + "/index.ts"
	if e, ok := s.manifest.entries[key]; ok {
		return "/static/dist/" + e.File
	}
	return "/static/dist/" + name + ".js"
}

// builtWidgetSrc is widgetSrc for an island that may not be built yet: ""
// when the vite manifest (or the whole build) lacks it, so the page mounts
// nothing rather than a chunk that 404s. Dev mode serves it from vite.
func (s *Server) builtWidgetSrc(name string) string {
	if s.devProxy == nil {
		if s.manifest == nil {
			return ""
		}
		if _, ok := s.manifest.entries["widgets/"+name+"/index.ts"]; !ok {
			return ""
		}
	}
	return s.widgetSrc(name)
}

// modulePreloads resolves island chunk URLs (as returned by widgetSrc and
// bootstrapSrc; "" entries are skipped) to the full set a page should
// modulepreload: each chunk plus its transitive static imports from the vite
// manifest, deduplicated, in first-seen order. nil in dev mode and when the
// manifest is missing, where the URLs are not built chunks.
func (s *Server) modulePreloads(srcs ...string) []string {
	if s.devProxy != nil || s.manifest == nil {
		return nil
	}
	byFile := make(map[string]string, len(s.manifest.entries))
	for key, e := range s.manifest.entries {
		byFile[e.File] = key
	}
	var out []string
	seen := map[string]bool{}
	var visit func(key string)
	visit = func(key string) {
		e, ok := s.manifest.entries[key]
		if !ok || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, "/static/dist/"+e.File)
		for _, imp := range e.Imports {
			visit(imp)
		}
	}
	for _, src := range srcs {
		if key, ok := byFile[strings.TrimPrefix(src, "/static/dist/")]; ok {
			visit(key)
		}
	}
	return out
}

// distCacheControl picks the Cache-Control for a /static/dist/ path. vite
// names every file it emits by content hash ("[name]-[hash]", see
// ui/vite.config.ts), so a file that exists names its bytes forever and is
// cached immutably. The unhashed dotfiles (.vite/manifest.json, .gitkeep)
// revalidate, and a missing file is not stored at all: during a rolling
// deploy a new page's chunk URL can reach an old instance, and a cached 404
// would outlive the deploy.
func distCacheControl(fsys fs.FS, name string) string {
	name = strings.TrimPrefix(name, "/")
	if name == "" || strings.HasPrefix(name, ".") {
		return cacheRevalidate
	}
	info, err := fs.Stat(fsys, name)
	if err != nil {
		return cacheNoStore
	}
	if info.IsDir() {
		return cacheRevalidate
	}
	return cacheImmutable
}

// assetsHandler returns the http.Handler mounted at /static/dist/.
// Production: serves files from the embedded ui.StaticFS subtree.
// Dev mode (Options.DevDistURL set, pre-parsed in newServer):
// reverse-proxies to vite-dev, preserving WebSocket upgrade for HMR.
func (s *Server) assetsHandler() http.Handler {
	if s.devProxy == nil {
		sub, err := fs.Sub(ui.StaticFS, "static/dist")
		if err != nil {
			// Cannot happen with a valid embed directive — if it
			// fires the binary is misbuilt.
			panic("ui/server: static fs sub failed: " + err.Error())
		}
		files := http.FileServer(http.FS(sub))
		return http.StripPrefix("/static/dist/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cc := distCacheControl(sub, r.URL.Path)
			w.Header().Set("Cache-Control", cc)
			if cc == cacheNoStore {
				// Not files.ServeHTTP: FileServer's error path strips
				// Cache-Control, and the CDN would then cache the 404.
				http.NotFound(w, r)
				return
			}
			files.ServeHTTP(w, r)
		}))
	}

	target := s.devProxy
	return &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		// SetURL points Host at vite; keep the browser's, as the old
		// NewSingleHostReverseProxy did.
		pr.Out.Host = pr.In.Host
		pr.Out.URL.Path = path.Clean("/" + pr.In.URL.Path[len("/static/dist"):])
		pr.Out.URL.RawPath = ""
	}}
}
