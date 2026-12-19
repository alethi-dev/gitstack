package markdown

import (
	"html"
	"regexp"
	"strconv"
	"strings"

	xhtml "golang.org/x/net/html"
)

// ImageSize is what the renderer knows of an image before the browser
// loads it. Width and Height always give the image's aspect ratio; when
// Natural is set they are also its own size in CSS pixels (a raster's
// pixel size, or an SVG root's absolute width and height).
type ImageSize struct {
	Width, Height float64
	Natural       bool
}

// imageLoading sets how a repository document's images load. The first
// image keeps the browser's defaults: it is usually a banner or logo at
// the top of the document, in view and often the page's largest paint, so
// deferring it would only delay it. It is also the one image sized ahead
// of its download (sizeImage). The rest load lazily and decode off the
// main thread, so a long README's diagrams cost nothing until the reader
// scrolls toward them. An author's own loading or decoding attribute wins.
func imageLoading(n *xhtml.Node, first bool, size func(string) (ImageSize, bool)) {
	if first {
		sizeImage(n, size)
		return
	}
	setDefaultAttr(n, "loading", "lazy")
	setDefaultAttr(n, "decoding", "async")
}

// sizeImage reserves the image's box before it loads, so the text below it
// does not jump when it arrives. With a width the author chose (a length or
// a percentage), the height follows from the image's aspect ratio; with
// none, the image's own size is spelled out as width and height, which is
// the size it would load at. "auto" lets the loaded image's own ratio win
// over the guess. An author's height is left alone. A picture's img size
// would apply to every source the browser picks, so a picture is sized only
// by ratio under an author width.
func sizeImage(n *xhtml.Node, size func(string) (ImageSize, bool)) {
	if size == nil || hasAttr(n, "height") {
		return
	}
	src := attr(n, "src")
	if src == "" {
		return
	}
	s, ok := size(src)
	if !ok || !(s.Width > 0 && s.Height > 0 && s.Width <= maxImageSide && s.Height <= maxImageSide) {
		return
	}
	if hasAttr(n, "width") {
		ratio := "aspect-ratio: auto " + cssNumberString(s.Width) + " / " + cssNumberString(s.Height) + ";"
		if style := strings.TrimSpace(attr(n, "style")); style != "" {
			setAttr(n, "style", style+" "+ratio)
		} else {
			setAttr(n, "style", ratio)
		}
		return
	}
	if s.Natural && !inThemedPicture(n) {
		setAttr(n, "width", strconv.Itoa(int(s.Width+0.5)))
		setAttr(n, "height", strconv.Itoa(int(s.Height+0.5)))
	}
}

// maxImageSide bounds the sides sizeImage writes. No real image or viewBox
// needs more, and it keeps the int conversion and the style string sane.
const maxImageSide = 1e5

// inThemedPicture reports whether n is the img of a <picture> with a
// source, whose other variants may have sizes of their own.
func inThemedPicture(n *xhtml.Node) bool {
	p := n.Parent
	if p == nil || p.Type != xhtml.ElementNode || p.Data != "picture" {
		return false
	}
	for c := p.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode && c.Data == "source" {
			return true
		}
	}
	return false
}

func cssNumberString(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// hasAttr reports whether n carries key. The HTML parser lowercases
// attribute names, so keys compare exactly, as attr's do.
func hasAttr(n *xhtml.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func setDefaultAttr(n *xhtml.Node, key, val string) {
	if !hasAttr(n, key) {
		n.Attr = append(n.Attr, xhtml.Attribute{Key: key, Val: val})
	}
}

// ThemePictureSources points the light/dark <picture> sources of rendered
// repository markdown at GitStack's theme rather than the OS color scheme,
// the way GitHub's themed images follow its appearance setting. A source
// whose media names prefers-color-scheme gets a query that is false when
// its scheme is not theme ("not all") and otherwise keeps its other
// conditions ("all" when none are left); its original query moves to
// data-gs-media, which theme.js reads when the reader switches theme.
//
// Rendered markdown is cached without the viewer's theme, so this runs on
// the cached HTML for each page. Doing it here rather than only in
// theme.js matters: the browser picks a picture's image as it parses, so
// an OS-scheme query that theme.js rewrote afterwards meant both variants
// downloaded whenever the OS and GitStack disagreed.
func ThemePictureSources(rendered, theme string) string {
	if !strings.Contains(rendered, "prefers-color-scheme") {
		return rendered
	}
	return sourceTagRe.ReplaceAllStringFunc(rendered, func(tag string) string {
		m := sourceMediaRe.FindStringSubmatchIndex(tag)
		if m == nil {
			return tag
		}
		query := html.UnescapeString(tag[m[2]:m[3]])
		if !strings.Contains(strings.ToLower(query), "prefers-color-scheme") {
			return tag
		}
		media, ok := schemeMedia(query, theme)
		if !ok {
			return tag
		}
		return tag[:m[0]] + ` media="` + html.EscapeString(media) + `" data-gs-media="` + html.EscapeString(query) + `"` + tag[m[1]:]
	})
}

// sourceTagRe and sourceMediaRe find a <source> tag and its media
// attribute in sanitized HTML, which always double-quotes and escapes
// attribute values.
var (
	sourceTagRe   = regexp.MustCompile(`<source\b[^>]*>`)
	sourceMediaRe = regexp.MustCompile(`\smedia="([^"]*)"`)
	schemeFeature = regexp.MustCompile(`(?i)^\(\s*prefers-color-scheme\s*:\s*(dark|light)\s*\)$`)
	queryListRe   = regexp.MustCompile(`(?i),|\bnot\b|\bor\b`)
	queryAndRe    = regexp.MustCompile(`(?i)\s+and\s+`)
)

// schemeMedia is theme.js's gsSchemeMedia: it understands one query of
// "and"-joined conditions; a list, "not" or "or" is left as written
// (ok false), and so is a color-scheme condition it cannot read.
func schemeMedia(query, theme string) (string, bool) {
	if queryListRe.MatchString(query) {
		return "", false
	}
	var rest []string
	matches := true
	for _, part := range queryAndRe.Split(strings.TrimSpace(query), -1) {
		part = strings.TrimSpace(part)
		if m := schemeFeature.FindStringSubmatch(part); m != nil {
			matches = matches && strings.EqualFold(m[1], theme)
		} else if strings.Contains(strings.ToLower(part), "prefers-color-scheme") {
			return "", false
		} else {
			rest = append(rest, part)
		}
	}
	if !matches {
		return "not all", true
	}
	if len(rest) == 0 {
		return "all", true
	}
	return strings.Join(rest, " and "), true
}
