package markdown

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// RefLink is what a reference in rendered text links to: href, a path on
// this server, and a tooltip ("" for none).
type RefLink struct {
	Href, Title string
}

// refWordRe is a word that may name something: an issue ("I12", "#12",
// "ENG-12", "gh#4"), a review ("R24") or a person ("@robin"). A word is
// letters, digits, "_", "-" and "#", ending in a letter or digit, with an
// optional "#" or "@" in front.
var refWordRe = regexp.MustCompile(`[#@]?[\p{L}\p{N}_](?:[\p{L}\p{N}_#-]*[\p{L}\p{N}_])?`)

// LinkRefs turns the words of rendered, sanitized HTML that resolve names
// into links: resolve answers each candidate word (as typed: "I12", "#12",
// "@robin") with its link, or false to leave it as text. Text inside a
// link, code or a code block is left alone, and so is a word glued to the
// text before it ("foo#12", "a@b"). It runs after the render's cache, so
// links follow what words resolve to now (a renamed prefix, a new
// account); the output is the input with <a> elements added, so it stays
// as safe as the sanitized input as long as resolve answers paths on this
// server.
func LinkRefs(in string, resolve func(word string) (RefLink, bool)) string {
	if in == "" || resolve == nil || !strings.ContainsAny(in, "#@0123456789") {
		return in
	}
	nodes, err := parseFragment(in)
	if err != nil {
		return in
	}
	changed := false
	for _, n := range nodes {
		changed = linkNode(n, resolve) || changed
	}
	if !changed {
		return in
	}
	var b strings.Builder
	for _, n := range nodes {
		if err := xhtml.Render(&b, n); err != nil {
			return in
		}
	}
	return b.String()
}

// linkNode links the words under n, skipping links and code; it reports
// whether it added any.
func linkNode(n *xhtml.Node, resolve func(string) (RefLink, bool)) bool {
	if n.Type == xhtml.ElementNode {
		switch n.DataAtom {
		case atom.A, atom.Code, atom.Pre, atom.Kbd, atom.Script, atom.Style:
			return false
		}
	}
	if n.Type == xhtml.TextNode {
		return false
	}
	changed := false
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == xhtml.TextNode {
			if repl := linkText(c.Data, resolve); repl != nil {
				for _, r := range repl {
					n.InsertBefore(r, c)
				}
				n.RemoveChild(c)
				changed = true
			}
		} else if linkNode(c, resolve) {
			changed = true
		}
		c = next
	}
	return changed
}

// linkText splits text into text and link nodes, or nil when no word in it
// resolves.
func linkText(text string, resolve func(string) (RefLink, bool)) []*xhtml.Node {
	var out []*xhtml.Node
	last := 0
	for _, m := range refWordRe.FindAllStringIndex(text, -1) {
		word := text[m[0]:m[1]]
		if m[0] > 0 {
			before, _ := utf8.DecodeLastRuneInString(text[:m[0]])
			if glued(before) {
				continue
			}
		}
		if m[1] < len(text) {
			after, _ := utf8.DecodeRuneInString(text[m[1]:])
			if after == '@' || after == '#' {
				continue
			}
		}
		if !strings.ContainsAny(word, "0123456789") && word[0] != '@' {
			continue // every reference but a person's carries a number
		}
		link, ok := resolve(word)
		if !ok {
			continue
		}
		if m[0] > last {
			out = append(out, &xhtml.Node{Type: xhtml.TextNode, Data: text[last:m[0]]})
		}
		a := &xhtml.Node{Type: xhtml.ElementNode, Data: "a", DataAtom: atom.A,
			Attr: []xhtml.Attribute{{Key: "href", Val: link.Href}, {Key: "class", Val: "gs-ref"}}}
		if link.Title != "" {
			a.Attr = append(a.Attr, xhtml.Attribute{Key: "title", Val: link.Title})
		}
		a.AppendChild(&xhtml.Node{Type: xhtml.TextNode, Data: word})
		out = append(out, a)
		last = m[1]
	}
	if out == nil {
		return nil
	}
	if last < len(text) {
		out = append(out, &xhtml.Node{Type: xhtml.TextNode, Data: text[last:]})
	}
	return out
}

// glued reports whether a word right after r is part of a longer token
// (an email address, a path, a URL), not a reference of its own.
func glued(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_-#@/.:=&?%+~", r)
}
