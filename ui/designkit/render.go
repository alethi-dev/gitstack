package designkit

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io/fs"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/andybalholm/cascadia"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/alethi-dev/gitstack/ui/theme"
)

// markerRE is the first line every preview must carry: the claude.ai/design
// pane indexes cards by it.
var markerRE = regexp.MustCompile(`^<!-- @dsCard group="([A-Z][A-Za-z ]*)" -->$`)

// CardGroup returns the group named by a preview's @dsCard marker, its
// first line, and whether that line is a valid marker.
func CardGroup(preview []byte) (string, bool) {
	first, _, _ := bytes.Cut(preview, []byte("\n"))
	m := markerRE.FindSubmatch(first)
	if m == nil {
		return "", false
	}
	return string(m[1]), true
}

// knownSheets are the stylesheets a preview may link, in cascade order.
var knownSheets = []string{"app.css", "review.css", "site.css"}

// page is the part of a rendered page a card keeps: the <html> attributes
// that select the theme and palette, the body class that scopes the page's
// rules, and the stylesheets it links.
type page struct {
	htmlAttrs []xhtml.Attribute
	bodyClass string
	sheets    []string
}

func renderCard(c Card, fetch Fetch, src fs.FS) ([]Preview, error) {
	if c.Generate != nil {
		body, err := c.Generate(src)
		if err != nil {
			return nil, err
		}
		p := page{bodyClass: c.BodyClass, sheets: c.Sheets}
		return []Preview{preview(c, "both", p, body)}, nil
	}
	var out []Preview
	for _, th := range Themes {
		var (
			p    page
			body string
			err  error
		)
		switch {
		case c.Component != nil:
			body, err = renderComponent(c, th)
			p = page{
				htmlAttrs: []xhtml.Attribute{{Key: "data-theme", Val: th}},
				bodyClass: c.BodyClass,
				sheets:    c.Sheets,
			}
		case c.Page != "":
			p, body, err = cutPage(c, fetch, th)
		default:
			err = fmt.Errorf("no Page, Component or Generate")
		}
		if err != nil {
			return nil, err
		}
		out = append(out, preview(c, th, p, body))
	}
	return out, nil
}

func renderComponent(c Card, th string) (string, error) {
	var buf bytes.Buffer
	if err := c.Component().Render(theme.WithTheme(context.Background(), th), &buf); err != nil {
		return "", err
	}
	n, err := parseFragment(buf.String())
	if err != nil {
		return "", err
	}
	return finish(c, n)
}

// cutPage fetches the card's page in th and returns the element it selects,
// with the page facts its preview needs.
func cutPage(c Card, fetch Fetch, th string) (page, string, error) {
	raw, err := fetch(c.Page, th)
	if err != nil {
		return page{}, "", err
	}
	doc, err := xhtml.Parse(bytes.NewReader(raw))
	if err != nil {
		return page{}, "", err
	}
	var p page
	if h := cascadia.Query(doc, cascadia.MustCompile("html")); h != nil {
		for _, a := range h.Attr {
			if a.Key == "data-theme" || a.Key == "data-palette" {
				p.htmlAttrs = append(p.htmlAttrs, a)
			}
		}
	}
	if b := cascadia.Query(doc, cascadia.MustCompile("body")); b != nil {
		p.bodyClass = attr(b, "class")
	}
	for _, l := range cascadia.QueryAll(doc, cascadia.MustCompile(`link[rel="stylesheet"]`)) {
		u, err := url.Parse(attr(l, "href"))
		if err != nil {
			continue
		}
		p.sheets = append(p.sheets, path.Base(u.Path))
	}
	sel, err := cascadia.Compile(c.Select)
	if err != nil {
		return page{}, "", fmt.Errorf("select %q: %w", c.Select, err)
	}
	n := cascadia.Query(doc, sel)
	if n == nil {
		return page{}, "", fmt.Errorf("%s (%s) has no %q", c.Page, th, c.Select)
	}
	if c.Within != "" {
		if n, err = keepAncestors(n, c.Within); err != nil {
			return page{}, "", fmt.Errorf("%s (%s): %w", c.Page, th, err)
		}
	}
	n.Parent.RemoveChild(n)
	body, err := finish(c, n)
	return p, body, err
}

// keepAncestors returns n's nearest ancestor matching sel, with every
// element between them pruned to the one child on the path to n.
func keepAncestors(n *xhtml.Node, sel string) (*xhtml.Node, error) {
	m := cascadia.MustCompile(sel)
	for child, p := n, n.Parent; p != nil; child, p = p, p.Parent {
		for c := p.FirstChild; c != nil; {
			next := c.NextSibling
			if c != child {
				p.RemoveChild(c)
			}
			c = next
		}
		if m.Match(p) {
			return p, nil
		}
	}
	return nil, fmt.Errorf("no ancestor matches %q", sel)
}

// finish applies the card's Open and Drop lists to n, strips what needs a
// script to mean anything, and serializes it.
func finish(c Card, n *xhtml.Node) (string, error) {
	for _, s := range c.Drop {
		for _, m := range queryAll(n, s) {
			m.Parent.RemoveChild(m)
		}
	}
	for _, s := range c.Open {
		ms := queryAll(n, s)
		if len(ms) == 0 {
			return "", fmt.Errorf("nothing to open at %q", s)
		}
		for _, m := range ms {
			if m.DataAtom == atom.Details {
				setAttr(m, "open", "")
			} else {
				removeAttr(m, "hidden")
			}
		}
	}
	stripScripts(n)
	var buf bytes.Buffer
	if err := xhtml.Render(&buf, n); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// queryAll matches sel in n's subtree, n included.
func queryAll(n *xhtml.Node, sel string) []*xhtml.Node {
	m := cascadia.MustCompile(sel)
	out := cascadia.QueryAll(n, m)
	if m.Match(n) {
		out = append([]*xhtml.Node{n}, out...)
	}
	return out
}

// stripScripts removes scripts (island props, page scripts, module
// preloads): a preview is static and loads nothing but its stylesheets.
func stripScripts(n *xhtml.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == xhtml.ElementNode && (c.DataAtom == atom.Script || c.DataAtom == atom.Noscript ||
			(c.DataAtom == atom.Link && attr(c, "rel") == "modulepreload")) {
			n.RemoveChild(c)
		} else {
			stripScripts(c)
		}
		c = next
	}
}

func parseFragment(s string) (*xhtml.Node, error) {
	ctx := &xhtml.Node{Type: xhtml.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := xhtml.ParseFragment(strings.NewReader(s), ctx)
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		ctx.AppendChild(n)
	}
	setAttr(ctx, "class", "dk-component")
	return ctx, nil
}

// preview composes a card's standalone HTML file. The first line is the
// @dsCard marker; the second says what the card shows and where it comes
// from.
func preview(c Card, th string, p page, body string) Preview {
	file := "previews/" + c.Slug()
	title := c.Name
	if th != "both" {
		file += "-" + th
		title += " (" + th + ")"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- @dsCard group=%q -->\n", c.Group)
	fmt.Fprintf(&b, "<!-- %s. %s Source: %s. -->\n", commentSafe(title), commentSafe(c.Doc), commentSafe(c.Source))
	b.WriteString("<!DOCTYPE html>\n<html lang=\"en\"")
	for _, a := range p.htmlAttrs {
		fmt.Fprintf(&b, " %s=%q", a.Key, html.EscapeString(a.Val))
	}
	b.WriteString(">\n<head>\n<meta charset=\"utf-8\">\n")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n")
	fmt.Fprintf(&b, "<title>%s · GitStack kit</title>\n", html.EscapeString(title))
	var sheets []string
	for _, s := range knownSheets {
		for _, have := range p.sheets {
			if s == have {
				sheets = append(sheets, s)
				fmt.Fprintf(&b, "<link rel=\"stylesheet\" href=\"../css/%s\">\n", s)
				break
			}
		}
	}
	b.WriteString("<link rel=\"stylesheet\" href=\"../css/kit.css\">\n</head>\n")
	fmt.Fprintf(&b, "<body class=\"%s\">\n", html.EscapeString(strings.TrimSpace(p.bodyClass+" dk-card")))
	var style []string
	if c.Width > 0 {
		style = append(style, fmt.Sprintf("width:%dpx", c.Width))
	}
	if c.MinHeight > 0 {
		style = append(style, fmt.Sprintf("min-height:%dpx", c.MinHeight))
	}
	if c.PadTop > 0 {
		style = append(style, fmt.Sprintf("padding-top:%dpx", c.PadTop))
	}
	fmt.Fprintf(&b, "<div class=\"%s\"", strings.TrimSpace("dk-frame "+c.FrameClass))
	if len(style) > 0 {
		fmt.Fprintf(&b, " style=\"%s\"", strings.Join(style, ";"))
	}
	b.WriteString(">\n")
	b.WriteString(body)
	b.WriteString("\n</div>\n</body>\n</html>\n")
	return Preview{
		Path:      file + ".html",
		Group:     c.Group,
		Name:      c.Name,
		Theme:     th,
		Width:     c.Width,
		MinHeight: c.MinHeight,
		PadTop:    c.PadTop,
		HTML:      []byte(b.String()),
		sheets:    sheets,
	}
}

// commentSafe keeps text from ending an HTML comment early.
func commentSafe(s string) string {
	return strings.ReplaceAll(s, "--", "-")
}

func attr(n *xhtml.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func setAttr(n *xhtml.Node, key, val string) {
	for i, a := range n.Attr {
		if a.Key == key {
			n.Attr[i].Val = val
			return
		}
	}
	n.Attr = append(n.Attr, xhtml.Attribute{Key: key, Val: val})
}

func removeAttr(n *xhtml.Node, key string) {
	out := n.Attr[:0]
	for _, a := range n.Attr {
		if a.Key != key {
			out = append(out, a)
		}
	}
	n.Attr = out
}
