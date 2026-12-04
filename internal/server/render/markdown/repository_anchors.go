package markdown

import (
	"bytes"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

	xhtml "golang.org/x/net/html"
)

// headingIDPrefix namespaces every id a repository file puts on the page,
// as GitHub does, so a README cannot name an id the page's own markup or
// scripts look up (DOM clobbering). Links into the file get the same prefix.
const headingIDPrefix = "user-content-"

// githubSlug is the anchor GitHub gives a heading with text s: lowercased,
// every character but letters, numbers, "-" and "_" dropped, and each space
// turned into "-" (runs are not collapsed). Repository docs are written
// against GitHub, so their links use exactly these slugs.
func githubSlug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// stampHeadingIDs gives every h1-h6 in nodes a prefixed GitHub slug id. A
// repeated slug takes -1, -2, ... in document order, as on GitHub.
func stampHeadingIDs(nodes []*xhtml.Node) {
	seen := map[string]int{}
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && isHeading(n.Data) {
			if slug := githubSlug(nodeText(n)); slug != "" {
				id := slug
				if c := seen[slug]; c > 0 {
					id = slug + "-" + strconv.Itoa(c)
				}
				seen[slug]++
				setAttr(n, "id", headingIDPrefix+id)
			}
			return
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
}

// dropUnprefixedIDs removes every id that stampHeadingIDs did not set.
// bluemonday's UGCPolicy allows an id on any element, and its rules only
// add to each other, so the sanitizer alone would let raw HTML in a README
// or comment name an id the page itself uses.
func dropUnprefixedIDs(in string) string {
	nodes, err := parseFragment(in)
	if err != nil {
		return in
	}
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode {
			n.Attr = slices.DeleteFunc(n.Attr, func(a xhtml.Attribute) bool {
				return strings.EqualFold(a.Key, "id") && !strings.HasPrefix(a.Val, headingIDPrefix)
			})
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	var out bytes.Buffer
	for _, n := range nodes {
		walk(n)
		if err := xhtml.Render(&out, n); err != nil {
			return in
		}
	}
	return out.String()
}

func isHeading(tag string) bool {
	return len(tag) == 2 && tag[0] == 'h' && tag[1] >= '1' && tag[1] <= '6'
}

// prefixHeadingFragment points a link at the prefixed heading id: "#x" in
// the same file, or "other.md#x" in another markdown file. Other links,
// including line anchors like "main.go#L12" and absolute URLs, are left as
// they are.
func prefixHeadingFragment(href string) string {
	before, fragment, ok := strings.Cut(href, "#")
	if !ok || fragment == "" || strings.HasPrefix(fragment, headingIDPrefix) {
		return href
	}
	if before != "" {
		u, err := url.Parse(before)
		if err != nil || u.Scheme != "" || u.Host != "" {
			return href
		}
		switch strings.ToLower(path.Ext(u.Path)) {
		case ".md", ".markdown":
		default:
			return href
		}
	}
	return before + "#" + headingIDPrefix + fragment
}
