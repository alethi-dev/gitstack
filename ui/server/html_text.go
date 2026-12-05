package server

import (
	"strings"

	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// htmlTextBreaks are the elements whose end separates words.
var htmlTextBreaks = map[string]bool{
	"p": true, "br": true, "li": true, "div": true, "pre": true, "blockquote": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"td": true, "th": true, "tr": true,
}

// htmlText is rendered, sanitized HTML as plain text: its text nodes
// joined, a space after each block, whitespace runs collapsed to one space. It is for showing a
// rendered line where markup cannot go, such as inside a link (a link in
// the text would nest one anchor in another). "" when html does not parse.
func htmlText(html string) string {
	if html == "" {
		return ""
	}
	nodes, err := xhtml.ParseFragment(strings.NewReader(html), &xhtml.Node{
		Type: xhtml.ElementNode, Data: "div", DataAtom: atom.Div,
	})
	if err != nil {
		return ""
	}
	var b strings.Builder
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == xhtml.ElementNode && htmlTextBreaks[n.Data] {
			b.WriteByte(' ')
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}
