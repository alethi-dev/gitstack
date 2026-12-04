// Package htmltest parses rendered HTML in UI tests and queries it with CSS
// selectors, so a test can assert what a page means (which links, states,
// hooks, and text it carries) instead of pinning its markup byte for byte.
//
// Tests should select by stable hooks: data-* attributes, ids, roles, aria
// labels, hrefs, and htmx attributes. Tailwind utility classes are styling
// and change with every redesign; do not select by them.
//
//	doc := htmltest.Parse(t, html)
//	doc.Assert(`a[href="/acme"][data-nav-namespace="acme"]`)
//	doc.AssertNone(`[data-nav-menu="account"]`)
//	if got := doc.One(`[data-testid="review-stack-lgtm"]`).Text(); got != "LGTM" { ... }
package htmltest

import (
	"bytes"
	"strings"
	"testing"

	"github.com/andybalholm/cascadia"
	"golang.org/x/net/html"
)

// Node is a parsed element (or the whole document) bound to the test that
// parsed it, so query helpers can fail the test directly.
type Node struct {
	t testing.TB
	n *html.Node
}

// Parse parses src as an HTML document. A fragment is fine: the parser wraps
// it in html/head/body the way a browser would.
func Parse(t testing.TB, src string) Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		t.Fatalf("parse HTML: %v", err)
	}
	return Node{t: t, n: doc}
}

func (n Node) matcher(sel string) cascadia.Matcher {
	n.t.Helper()
	m, err := cascadia.ParseGroup(sel)
	if err != nil {
		n.t.Fatalf("bad selector %q: %v", sel, err)
	}
	return m
}

// All returns every descendant matching sel, in document order.
func (n Node) All(sel string) []Node {
	n.t.Helper()
	var out []Node
	for _, m := range cascadia.QueryAll(n.n, n.matcher(sel)) {
		out = append(out, Node{t: n.t, n: m})
	}
	return out
}

// Count returns how many descendants match sel.
func (n Node) Count(sel string) int {
	n.t.Helper()
	return len(n.All(sel))
}

// Has reports whether any descendant matches sel.
func (n Node) Has(sel string) bool {
	n.t.Helper()
	return cascadia.Query(n.n, n.matcher(sel)) != nil
}

// One returns the single descendant matching sel and fails the test now if
// there is not exactly one.
func (n Node) One(sel string) Node {
	n.t.Helper()
	all := n.All(sel)
	if len(all) != 1 {
		n.t.Fatalf("want exactly one %q, got %d\n--- HTML ---\n%s", sel, len(all), n.HTML())
	}
	return all[0]
}

// Assert fails the test (without stopping it) for each selector that
// matches nothing.
func (n Node) Assert(sels ...string) {
	n.t.Helper()
	for _, sel := range sels {
		if !n.Has(sel) {
			n.t.Errorf("missing %q\n--- HTML ---\n%s", sel, n.HTML())
		}
	}
}

// AssertNone fails the test (without stopping it) for each selector that
// matches something.
func (n Node) AssertNone(sels ...string) {
	n.t.Helper()
	for _, sel := range sels {
		if n.Has(sel) {
			n.t.Errorf("unexpected %q\n--- HTML ---\n%s", sel, n.HTML())
		}
	}
}

// AssertText fails the test unless the element matching sel (exactly one)
// has the given whitespace-normalized text.
func (n Node) AssertText(sel, want string) {
	n.t.Helper()
	if got := n.One(sel).Text(); got != want {
		n.t.Errorf("%s text = %q; want %q", sel, got, want)
	}
}

// Attr returns the value of the named attribute, or "" when it is absent.
func (n Node) Attr(name string) string {
	v, _ := n.LookupAttr(name)
	return v
}

// LookupAttr returns the named attribute's value and whether it is present,
// which tells a bare boolean attribute (hidden, open) from a missing one.
func (n Node) LookupAttr(name string) (string, bool) {
	for _, a := range n.n.Attr {
		if a.Key == name {
			return a.Val, true
		}
	}
	return "", false
}

// Text returns the element's text content with runs of whitespace collapsed
// to one space and the ends trimmed.
func (n Node) Text() string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(c *html.Node) {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
		}
		for k := c.FirstChild; k != nil; k = k.NextSibling {
			walk(k)
		}
	}
	walk(n.n)
	return strings.Join(strings.Fields(b.String()), " ")
}

// HTML returns the node's markup as the parser re-serializes it.
func (n Node) HTML() string {
	var buf bytes.Buffer
	if err := html.Render(&buf, n.n); err != nil {
		n.t.Fatalf("render HTML: %v", err)
	}
	return buf.String()
}

// Remove detaches every descendant matching sel from the tree and returns n,
// for scoping a snapshot to the part of a page a test is about.
func (n Node) Remove(sel string) Node {
	n.t.Helper()
	for _, m := range n.All(sel) {
		if m.n.Parent != nil {
			m.n.Parent.RemoveChild(m.n)
		}
	}
	return n
}
