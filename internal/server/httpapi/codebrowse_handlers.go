package httpapi

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/theme"
)

// codeBrowsePath extracts the decoded wildcard path from the request and
// validates it. chi hands back the raw (percent-encoded) match for "*",
// so we unescape it — both to support filenames with special characters
// and so the traversal guard sees decoded ".." segments. Returns ok=false
// (after writing the error response) when the path is malformed or unsafe.
func codeBrowsePath(w http.ResponseWriter, r *http.Request) (string, bool) {
	path, err := url.PathUnescape(chi.URLParam(r, "*"))
	if err != nil {
		writeErr(w, 400, "invalid_path", "malformed path")
		return "", false
	}
	if rejectInvalidPath(w, path) {
		return "", false
	}
	return path, true
}

// codeBrowseRev returns the decoded {rev} route param. chi captures params
// from the raw (percent-encoded) path without unescaping, so branch names
// containing a slash (gh-pr/<n>, user/feature) arrive as e.g. "gh-pr%2F7"
// while the git ref resolver needs the literal "gh-pr/7". Mirrors how
// codeBrowsePath unescapes the wildcard segment; without it the tree/blob
// JSON and raw endpoints 404 for every slash-named branch — which breaks
// inline README images on non-default branches (they load via ?raw=1).
func codeBrowseRev(r *http.Request) string {
	raw := chi.URLParam(r, "rev")
	if decoded, err := url.PathUnescape(raw); err == nil {
		return decoded
	}
	return raw
}

// rejectInvalidPath writes a 400 invalid_path error and returns true when
// the request path contains a ".." segment or is absolute. Called before
// any go-git access on tree/blob handlers.
func rejectInvalidPath(w http.ResponseWriter, path string) bool {
	if slices.Contains(strings.Split(path, "/"), "..") {
		writeErr(w, 400, "invalid_path", "path may not contain ..")
		return true
	}
	if strings.HasPrefix(path, "/") {
		writeErr(w, 400, "invalid_path", "path may not be absolute")
		return true
	}
	return false
}

func (s *Server) handleTreeJSON(w http.ResponseWriter, r *http.Request) {
	rec := ctxRepo(r)
	rev := codeBrowseRev(r)
	path, ok := codeBrowsePath(w, r)
	if !ok {
		return
	}
	resp, err := uiserver.LoadTree(r.Context(), s.git, rec.RepoID(), rev, path)
	if err != nil {
		writeCodeBrowseErr(r.Context(), w, err, rev, path)
		return
	}
	etag := uiserver.TreeETag(resp.ResolvedSHA, resp.Path)
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, 200, resp)
}

// handleBlobJSONOrRaw serves the blob JSON body, its raw bytes when the
// request carries ?raw=1, or its rendered markdown with ?render=markdown.
// One route is registered because a chi wildcard (*) must be terminal — a
// "/raw" suffix route is invalid.
func (s *Server) handleBlobJSONOrRaw(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	switch {
	case q.Get("raw") == "1":
		s.handleBlobRaw(w, r)
	case q.Get("render") == "markdown":
		s.handleBlobMarkdown(w, r)
	default:
		s.handleBlobJSON(w, r)
	}
}

// handleBlobMarkdown serves {"html": "..."}: a markdown blob rendered the way
// the blob page's Preview tab shows it, for the review diff's Preview toggle.
// The ETag names the blob and the viewer's theme, which picks the light or
// dark image of a <picture>; the rev and path that shape its relative links
// are already in the URL.
func (s *Server) handleBlobMarkdown(w http.ResponseWriter, r *http.Request) {
	rec := ctxRepo(r)
	rev := codeBrowseRev(r)
	path, ok := codeBrowsePath(w, r)
	if !ok {
		return
	}
	html, blobSHA, err := uiserver.LoadBlobMarkdown(r.Context(), s.git, rec.RepoID(), rev, path)
	if err != nil {
		if errors.Is(err, uiserver.ErrNotMarkdown) {
			writeErr(w, 400, "not_markdown", "path is not a markdown file: "+path)
			return
		}
		writeCodeBrowseErr(r.Context(), w, err, rev, path)
		return
	}
	etag := `"md-` + blobSHA + `-` + theme.FromContext(r.Context()) + `"`
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, 200, map[string]string{"html": html})
}

func (s *Server) handleBlobJSON(w http.ResponseWriter, r *http.Request) {
	rec := ctxRepo(r)
	rev := codeBrowseRev(r)
	path, ok := codeBrowsePath(w, r)
	if !ok {
		return
	}
	resp, err := uiserver.LoadBlob(r.Context(), s.git, rec.RepoID(), rev, path, uiserver.SharedHighlightCache())
	if err != nil {
		writeCodeBrowseErr(r.Context(), w, err, rev, path)
		return
	}
	if resp.Binary {
		http.Redirect(w, r, r.URL.Path+"?raw=1", http.StatusFound)
		return
	}
	etag := `"` + resp.BlobSHA + `"`
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, 200, resp)
}

func (s *Server) handleBlobRaw(w http.ResponseWriter, r *http.Request) {
	// A boosted link to a raw file must not have htmx swap the file into
	// the page; it loads in full instead.
	if uiserver.DeflectHTMX(w, r) {
		return
	}
	rec := ctxRepo(r)
	rev := codeBrowseRev(r)
	path, ok := codeBrowsePath(w, r)
	if !ok {
		return
	}
	body, blobSHA, _, _, err := uiserver.LoadBlobRaw(r.Context(), s.git, rec.RepoID(), rev, path)
	if err != nil {
		writeCodeBrowseErr(r.Context(), w, err, rev, path)
		return
	}
	ctype, body, attachment := rawContentType(path, body, r.URL.Query().Get("inline_image") == "1")
	w.Header().Set("ETag", rawBlobETag(blobSHA, ctype))
	w.Header().Set("Content-Type", ctype)
	// Raw blobs come from private repos and their URLs end in the file's
	// own extension, which a CDN caches by default. privateCacheDefault
	// already sets this; it is repeated here so the endpoint stays private
	// even if the middleware chain changes. The ETag keeps revalidation cheap.
	w.Header().Set("Cache-Control", cachePrivate)
	// Raw blobs are repo-controlled bytes served same-origin. nosniff stops
	// the browser re-sniffing text as HTML, and binary is forced to
	// download — together with rawContentType avoiding executable inline
	// types by default, this stops malicious raw blobs from running script in
	// the app origin.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if strings.HasPrefix(ctype, "image/svg+xml") {
		w.Header().Set("Content-Security-Policy", svgResponseCSP(w.Header().Get("Content-Security-Policy")))
	}
	if attachment {
		w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(filepath.Base(path)))
	}
	w.WriteHeader(200)
	_, _ = w.Write(body)
}

// rawBlobETag names the representation a raw response serves, not just the
// blob: one blob can go out as text/plain or as image/svg+xml (inline_image,
// and the SVG safety check can change between deploys). A cache that
// revalidates a stored copy gets 304 when the ETag matches and keeps the
// stored Content-Type, so a blob-only ETag pinned a once-refused SVG as
// text/plain after the check began admitting it.
func rawBlobETag(blobSHA, ctype string) string {
	mediaType, _, _ := strings.Cut(ctype, ";")
	return `"` + blobSHA + "-" + mediaType + `"`
}

// svgCSPDirectives are layered onto the machine-route policy for an inline
// SVG response. default-src and frame-ancestors are stated here too, so the
// policy is complete whatever the base carries (the merge replaces
// same-named base directives, so they never duplicate). script-src stays
// closed; img-src and font-src allow only data: URIs (the href and CSS url()
// allowlists in looksSafeInlineSVG admit nothing else, and no in-product SVG
// references a same-origin subresource) so a missed external reference still
// cannot beacon off-site; sandbox makes a direct navigation an opaque origin.
var svgCSPDirectives = []string{
	"default-src 'none'",
	"frame-ancestors 'none'",
	"script-src 'none'",
	"img-src data:",
	"font-src data:",
	"style-src 'unsafe-inline'",
	"sandbox",
}

// svgResponseCSP builds the Content-Security-Policy for an inline SVG
// response from the policy the securityHeadersWith middleware already set (any
// base directive the SVG set does not name survives) plus svgCSPDirectives,
// which carry default-src 'none' and frame-ancestors 'none' themselves so
// the result is complete even for an empty base. A directive named in both
// is taken from the SVG set.
func svgResponseCSP(base string) string {
	overridden := map[string]bool{}
	for _, d := range svgCSPDirectives {
		overridden[strings.Fields(d)[0]] = true
	}
	var out []string
	for _, d := range strings.Split(base, ";") {
		d = strings.TrimSpace(d)
		if d == "" || overridden[strings.Fields(d)[0]] {
			continue
		}
		out = append(out, d)
	}
	return strings.Join(append(out, svgCSPDirectives...), "; ")
}

// writeCodeBrowseErr maps the shared loader errors onto the canonical JSON
// error envelope.
func writeCodeBrowseErr(ctx context.Context, w http.ResponseWriter, err error, rev, path string) {
	switch {
	case errors.Is(err, gitserver.ErrInvalidRev):
		writeErr(w, 400, "invalid_ref", "invalid rev")
	case errors.Is(err, uiserver.ErrUnknownRev):
		writeErr(w, 404, "unknown_rev", "rev not found: "+rev)
	case errors.Is(err, uiserver.ErrPathNotFound):
		writeErr(w, 404, "path_not_found", "path not found: "+path)
	case errors.Is(err, uiserver.ErrNotATree):
		writeErr(w, 400, "not_a_tree", "path is not a directory: "+path)
	case errors.Is(err, uiserver.ErrNotABlob):
		writeErr(w, 400, "not_a_blob", "path is not a file: "+path)
	case errors.Is(err, uiserver.ErrBlobTooLarge):
		writeErr(w, 413, "blob_too_large", "file too large to display: "+path)
	default:
		writeInternalErr(ctx, w, "code_browse_load", err)
	}
}

// rawContentType returns a safe MIME type for raw blob bytes, the bytes to
// serve, and whether the response should be forced to download. Known-safe
// raster images are served inline; SVG/HTML and any other text are served
// as text/plain (so they never execute as script); binary defaults to an
// octet-stream attachment. SVG is served inline only for generated README
// image URLs and only after a conservative safety check, with its links
// stripped first (stripSVGLinks); an inline SVG is the one case where the
// served bytes differ from the blob.
func rawContentType(path string, body []byte, inlineImage bool) (ctype string, out []byte, attachment bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png", body, false
	case ".jpg", ".jpeg":
		return "image/jpeg", body, false
	case ".gif":
		return "image/gif", body, false
	case ".webp":
		return "image/webp", body, false
	case ".svg":
		if inlineImage && len(body) <= maxInlineSVGBytes {
			if stripped, ok := stripSVGLinks(body); ok && looksSafeInlineSVG(stripped) {
				return "image/svg+xml; charset=utf-8", stripped, false
			}
		}
	}
	if codesearch.IsBinary(body) {
		return "application/octet-stream", body, true
	}
	return "text/plain; charset=utf-8", body, false
}

// svgNamespace is the only element namespace an inline SVG may use. An
// element outside it (XHTML, or no namespace at all) is not an SVG element
// to the browser, and XHTML in particular brings its own fetching
// attributes (srcset, poster, ...) that the SVG rules do not know about.
const svgNamespace = "http://www.w3.org/2000/svg"

// maxInlineSVGBytes bounds the body looksSafeInlineSVG will parse. Tool
// exports run tens to hundreds of KiB; an order of magnitude of headroom
// keeps the worst-case parse around 100 ms.
const maxInlineSVGBytes = 2 << 20

// maxInlineSVGDepth bounds element nesting. Real exports nest under 50
// levels; nesting depth is what drives the decoder's heap use.
const maxInlineSVGDepth = 256

// looksSafeInlineSVG reports whether an SVG blob may be served inline as
// image/svg+xml. The decision is made on the decoded XML token stream, not
// the raw bytes: an XML parser expands character and entity references
// inside attribute values and text, so a byte-level scan for "javascript:"
// or "https://" misses "&#106;avascript:" and friends. Anything the decoder
// rejects (malformed markup, unknown entities, unsupported encodings) is
// treated as unsafe.
//
// The allowlist is deliberately narrow:
//   - the body is at most maxInlineSVGBytes and elements nest at most
//     maxInlineSVGDepth deep;
//   - the root element must be <svg>, every element must be in the SVG
//     namespace (attribute namespaces such as xlink are untouched), and no
//     <!DOCTYPE>/<!ENTITY> directive or non-xml processing instruction
//     (xml-stylesheet) may appear;
//   - the elements in svgBlockedElements (script, foreignObject, iframe,
//     object, embed, a, handler, and the HTML document/form/media tags) are
//     rejected by local name (rawContentType rewrites SVG <a> elements into
//     groups with stripSVGLinks before this check, so an <a> that is still
//     here is one the rewrite declined);
//   - any attribute whose name starts with "on" (event handlers) or is
//     xml:base is rejected;
//   - href, xlink:href and src attributes must, after decoding and
//     stripping whitespace and control characters, start with "#" (a
//     same-document fragment) or "data:image/" (an inline raster; nested
//     SVG data URIs are rejected). <use> may only reference a fragment;
//   - <animate>/<set> (and the other SMIL elements) may not target href;
//   - every attribute value is checked as CSS (presentation attributes
//     such as fill and filter take url() and honor CSS escapes, and SMIL
//     "to" values can carry them too): no url() other than url(#fragment)
//     or an inline font or raster (url(data:font/...), url(data:image/...),
//     never SVG), and no @import, image-set(), image(), expression(), or
//     backslash escapes (which could spell any of those);
//   - <style> may only contain text (no child elements, so no comment or
//     CDATA split can hide a token); its text is concatenated across all
//     direct children and checked with the same CSS rule when the element
//     closes.
func looksSafeInlineSVG(body []byte) bool {
	if len(body) > maxInlineSVGBytes {
		return false
	}
	if !utf8.Valid(body) || codesearch.IsBinary(body) {
		return false
	}
	d := xml.NewDecoder(bytes.NewReader(body))
	d.Strict = true
	d.Entity = xml.HTMLEntity
	sawRoot := false
	var open []string // stack of open element local names, lowercased
	var styleText strings.Builder
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return false
		}
		switch t := tok.(type) {
		case xml.Directive:
			// <!DOCTYPE ...> and <!ENTITY ...>: entity declarations and
			// external subsets have no place in an inline image.
			return false
		case xml.ProcInst:
			// <?xml ...?> is fine; <?xml-stylesheet href=...?> would pull a
			// stylesheet from wherever it points.
			if !strings.EqualFold(t.Target, "xml") {
				return false
			}
		case xml.StartElement:
			// <style> content is text only; this also rejects a <style>
			// nested inside a <style>.
			if len(open) > 0 && open[len(open)-1] == "style" {
				return false
			}
			if t.Name.Space != svgNamespace {
				return false
			}
			local := strings.ToLower(t.Name.Local)
			if !sawRoot {
				if local != "svg" {
					return false
				}
				sawRoot = true
			}
			if !svgElementSafe(local, t.Attr) {
				return false
			}
			if len(open) >= maxInlineSVGDepth {
				return false
			}
			open = append(open, local)
		case xml.EndElement:
			if len(open) > 0 {
				popped := open[len(open)-1]
				open = open[:len(open)-1]
				if popped == "style" {
					if cssHasExternalRef(styleText.String()) {
						return false
					}
					styleText.Reset()
				}
			}
		case xml.CharData:
			if len(open) > 0 && open[len(open)-1] == "style" {
				styleText.Write(t)
			}
		}
	}
	return sawRoot
}

// svgBlockedElements are element local names rejected outright: script
// carriers, HTML embedding points, hyperlinks, and the HTML tags a browser
// would honor if the file were ever parsed as a document.
var svgBlockedElements = map[string]bool{
	"script": true, "foreignobject": true, "iframe": true, "object": true,
	"embed": true, "a": true, "handler": true, "html": true, "body": true,
	"head": true, "form": true, "input": true, "button": true, "link": true,
	"meta": true, "base": true, "audio": true, "video": true, "source": true,
}

// svgAnimationElements are the SMIL elements that can rewrite another
// element's attribute at runtime; they are allowed unless they target href.
var svgAnimationElements = map[string]bool{
	"animate": true, "set": true, "animatemotion": true, "animatetransform": true,
}

// svgElementSafe applies the per-element and per-attribute rules to one
// decoded start tag.
func svgElementSafe(local string, attrs []xml.Attr) bool {
	if svgBlockedElements[local] {
		return false
	}
	for _, a := range attrs {
		name := strings.ToLower(a.Name.Local)
		switch {
		case strings.HasPrefix(name, "on"):
			return false
		case name == "base":
			// xml:base rewrites how relative URLs resolve.
			return false
		case name == "href" || name == "src":
			if !svgHrefAllowed(a.Value, local == "use") {
				return false
			}
		case name == "attributename" && svgAnimationElements[local]:
			target := strings.ToLower(strings.TrimSpace(a.Value))
			if target == "href" || strings.HasSuffix(target, ":href") || target == "src" {
				return false
			}
		}
		// Every value is checked as CSS, not just style: presentation
		// attributes (fill, filter, cursor, mask, ...) take url() and honor
		// CSS escapes, so fill="u\72l(...)" has no literal "url(" for a
		// targeted check to find; the backslash rule catches it here. SMIL
		// "to"/"values" attributes can carry the same values.
		if cssHasExternalRef(a.Value) {
			return false
		}
	}
	return true
}

// svgHrefAllowed reports whether a decoded href/src value stays inside the
// document (a "#fragment") or inlines a raster image ("data:image/..." other
// than SVG). Whitespace and control characters are stripped first because
// browsers ignore them when parsing URLs, so "java\nscript:" and " #x" both
// normalize the way the browser would see them.
func svgHrefAllowed(value string, fragmentOnly bool) bool {
	var b strings.Builder
	for _, r := range value {
		if r <= ' ' || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	v := strings.ToLower(b.String())
	if strings.HasPrefix(v, "#") {
		return true
	}
	if fragmentOnly {
		return false
	}
	return strings.HasPrefix(v, "data:image/") && !strings.HasPrefix(v, "data:image/svg")
}

// cssHasExternalRef reports whether CSS text (a <style> body or any
// attribute value) could reach outside the document: url() with anything
// but a fragment or an inline font/raster data: URI (the embedded @font-face
// drawing tools such as Excalidraw export), the image-set() and image() functions (which take
// bare URL strings), @import, the legacy expression() script hook, or a
// backslash escape (CSS lets "u\72l(" spell "url(").
func cssHasExternalRef(css string) bool {
	lower := strings.ToLower(css)
	if strings.Contains(lower, "\\") || strings.Contains(lower, "@import") || strings.Contains(lower, "expression(") ||
		strings.Contains(lower, "image-set(") || strings.Contains(lower, "image(") {
		return true
	}
	rest := lower
	for {
		i := strings.Index(rest, "url(")
		if i < 0 {
			return false
		}
		arg := strings.TrimLeft(rest[i+len("url("):], " \t\r\n\f\"'")
		if !strings.HasPrefix(arg, "#") && !strings.HasPrefix(arg, "data:font/") &&
			(!strings.HasPrefix(arg, "data:image/") || strings.HasPrefix(arg, "data:image/svg")) {
			return true
		}
		// Keep scanning from the argument: whatever follows a data: payload
		// is checked like any other CSS text.
		rest = arg
	}
}
