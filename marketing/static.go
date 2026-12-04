// Package marketing holds the public site's content and the files it serves
// as-is: the docs and blog markdown under content/ (indexed by content.go)
// and public/ (the installer, the favicon, the share cards, the brand
// assets). Every site page is a templ page (ui/server site*.go).
package marketing

import (
	"embed"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// publicFS holds the files under public/, served at the site root.
//
//go:embed public
var publicFS embed.FS

// Handler serves the files under public/: the embedded copy, or in dev mode
// (ServeFromDisk) the checkout's, so a newly exported image shows with no
// restart.
func Handler() http.Handler {
	public, err := fs.Sub(publicFS, "public")
	if err != nil {
		return http.NotFoundHandler()
	}
	embedded := handler(public)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if root := DevRoot(); root != "" {
			handler(os.DirFS(filepath.Join(root, "marketing", "public"))).ServeHTTP(w, r)
			return
		}
		embedded.ServeHTTP(w, r)
	})
}

func handler(public fs.FS) http.Handler {
	files := http.FileServer(http.FS(public))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/og/"):
			// The docs and blog share cards (ui/scripts/og, committed
			// under public/og). Not content-hashed, so a short TTL rather
			// than immutable.
			w.Header().Set("Cache-Control", "public, max-age=3600")
			files.ServeHTTP(w, r)
		case r.URL.Path == "/install.sh":
			// The curl | sh installer. Served as text/plain so it renders
			// inline in a browser instead of prompting a download; sh does
			// not care about the content type.
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "public, max-age=300")
			files.ServeHTTP(w, r)
		case strings.HasPrefix(r.URL.Path, "/assets/"),
			r.URL.Path == "/favicon.svg" || r.URL.Path == "/og-default.png":
			// /assets/ holds the brand marks (public/assets/brand). None of
			// these are content-hashed, so a short TTL like the cards.
			w.Header().Set("Cache-Control", "public, max-age=3600")
			files.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}
