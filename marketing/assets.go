package marketing

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// diagramExport is an exported Excalidraw diagram as the blog links it:
// /assets/blog/<slug>/<name>.<hash>.svg (with #themed for the dark and
// light pair).
var diagramExport = regexp.MustCompile(`^/assets/blog/([^/]+)/([^/]+?)(?:\.[0-9a-f]{6,})?\.svg$`)

// AssetSource is the repo path of the file an image or video in the
// content is made from, for dev mode's data-src-asset: an exported diagram
// comes from content/blog/diagrams/<slug>/<name>.excalidraw when that file
// exists, and any other file under public/ is its own source. "" outside
// dev mode, and for a src off the site or with no file behind it.
func AssetSource(src string) string {
	root := DevRoot()
	if root == "" {
		return ""
	}
	p, _, _ := strings.Cut(src, "#")
	p, _, _ = strings.Cut(p, "?")
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || path.Clean(p) != p {
		return ""
	}
	exists := func(rel string) bool {
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		return err == nil && !info.IsDir()
	}
	if m := diagramExport.FindStringSubmatch(p); m != nil {
		if rel := path.Join("marketing/content/blog/diagrams", m[1], m[2]+".excalidraw"); exists(rel) {
			return rel
		}
	}
	if rel := path.Join("marketing/public", p); exists(rel) {
		return rel
	}
	return ""
}
