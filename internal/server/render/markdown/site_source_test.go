package markdown

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"

	"github.com/alethi-dev/gitstack/marketing"
)

// siteSourceFixture is a whole content file: frontmatter, then a body with
// one of each kind of block. Line numbers in the comments of the want list
// below count from the file's first line.
const siteSourceFixture = `---
title: Fixture
draft: true
---

# Fixture

A paragraph
over two lines.

## A *heading*

- one
- two

  two, second paragraph
  - nested
    lazy line
- three

1. first
2. second

> a quote
> over lines
>
> - quoted item

> [!tip] A callout
>
> Its body.

> [!details] More

` + "```go {2}" + `
func main() {

}
` + "```" + `

    indented
    code

Before the table
| a | b |
|---|---|
| 1 | 2 |

<div>raw html</div>

Setext heading
--------------

***

![A diagram](/assets/blog/post/flow.1234abcd.svg#themed)

[ref]: https://example.com

Last line.
`

// The lines each top-level block and list item spans, in document order:
// fence lines included, a container spanning its children, a wrapped block's
// lines on its wrapper, numbered as the file's lines (frontmatter included).
func TestRenderSiteDocSource_Lines(t *testing.T) {
	body := strings.SplitN(siteSourceFixture, "---\n", 3)[2]
	offset := strings.Count(siteSourceFixture[:len(siteSourceFixture)-len(body)], "\n")
	doc, err := RenderSiteDocSource(body, SiteSource{LineOffset: offset})
	if err != nil {
		t.Fatal(err)
	}
	got := sourceTagged(t, doc.HTML)
	want := []string{
		"h1 6-6",
		"p 8-9",
		"h2 11-11",
		"ul 13-19",
		"li 13-13",
		"li 14-18",
		"li 17-18",
		"li 19-19",
		"ol 21-22",
		"li 21-21",
		"li 22-22",
		"blockquote 24-27",
		"li 27-27",
		"div.site-callout 29-31",
		"details.site-details 33-33",
		"div.site-code 35-39",
		"div.site-code 41-42",
		"p 44-44",
		"div.site-table 45-47",
		"h2 51-52",
		"hr 54-54",
		"p 56-56",
		"p 60-60",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("tagged blocks:\n got %q\nwant %q\nhtml:\n%s", got, want, doc.HTML)
	}
	lines := strings.Split(siteSourceFixture, "\n")
	for _, check := range []struct {
		line int
		text string
	}{{35, "```go {2}"}, {39, "```"}, {47, "| 1 | 2 |"}, {52, "--------------"}, {60, "Last line."}} {
		if lines[check.line-1] != check.text {
			t.Errorf("fixture line %d = %q; want %q (the want list is off)", check.line, lines[check.line-1], check.text)
		}
	}
}

// sourceTagged lists the elements carrying data-src-lines, in document
// order, as "tag[.first-class] START-END".
func sourceTagged(t *testing.T, html string) []string {
	t.Helper()
	nodes, err := parseFragment(html)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode {
			if v := attr(n, "data-src-lines"); v != "" {
				name := n.Data
				if class := strings.Fields(attr(n, "class")); len(class) > 0 {
					name += "." + class[0]
				}
				out = append(out, name+" "+v)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return out
}

var sourceAttrs = regexp.MustCompile(` data-src-(lines|asset)="[^"]*"`)

// The source-mapped render is the plain one plus its data-src-* attributes,
// and the plain one carries none.
func TestRenderSiteDocSource_OnlyAddsAttributes(t *testing.T) {
	for _, body := range []string{siteSourceFixture, strings.SplitN(siteSourceFixture, "---\n", 3)[2]} {
		checkOnlyAddsAttributes(t, "fixture", body, SiteSource{LineOffset: 4})
	}
}

// checkOnlyAddsAttributes renders body both ways and compares them; it
// returns the source-mapped HTML.
func checkOnlyAddsAttributes(t *testing.T, name, body string, src SiteSource) string {
	t.Helper()
	plain, err := RenderSiteDoc(body)
	if err != nil {
		t.Fatal(err)
	}
	mapped, err := RenderSiteDocSource(body, src)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain.HTML, "data-src-") {
		t.Errorf("%s: plain render carries data-src-*:\n%s", name, plain.HTML)
	}
	if stripped := sourceAttrs.ReplaceAllString(mapped.HTML, ""); stripped != plain.HTML {
		t.Errorf("%s: mapped render minus its attributes differs:\n got %s\nwant %s", name, stripped, plain.HTML)
	}
	return mapped.HTML
}

// Every real docs page and blog post: the source-mapped render only adds
// attributes, every top-level element and list item names its lines, and
// the lines are inside the file.
func TestRenderSiteDocSource_RealContent(t *testing.T) {
	for _, p := range append(marketing.Docs(), marketing.Blog()...) {
		html := checkOnlyAddsAttributes(t, p.File, p.Body, SiteSource{LineOffset: p.BodyLine - 1})
		fileLines := p.BodyLine - 1 + strings.Count(p.Body, "\n") + 1
		nodes, err := parseFragment(html)
		if err != nil {
			t.Fatal(err)
		}
		check := func(n *xhtml.Node) {
			v := attr(n, "data-src-lines")
			var start, end int
			if _, err := fmt.Sscanf(v, "%d-%d", &start, &end); err != nil || start < p.BodyLine || end < start || end > fileLines {
				t.Errorf("%s: <%s> data-src-lines=%q (body starts line %d, file has %d)", p.File, n.Data, v, p.BodyLine, fileLines)
			}
		}
		for _, n := range nodes {
			if n.Type == xhtml.ElementNode {
				check(n)
			}
			walkElements(n, func(el *xhtml.Node) {
				if el.Data == "li" {
					check(el)
				}
			})
		}
	}
}

// A figure names its source file on the element that renders it, when
// Asset knows one.
func TestRenderSiteDocSource_Assets(t *testing.T) {
	body := "![Diagram](/assets/blog/post/flow.1234abcd.svg#themed)\n\n" +
		"![Shot](/assets/blog/post/shot.png)\n\n" +
		"![Clip](/assets/blog/post/clip.mp4)\n\n" +
		"![Elsewhere](https://example.com/x.png)\n"
	sources := map[string]string{
		"/assets/blog/post/flow.1234abcd.svg#themed": "marketing/content/blog/diagrams/post/flow.excalidraw",
		"/assets/blog/post/shot.png":                 "marketing/public/assets/blog/post/shot.png",
		"/assets/blog/post/clip.mp4":                 "marketing/public/assets/blog/post/clip.mp4",
	}
	doc, err := RenderSiteDocSource(body, SiteSource{Asset: func(src string) string { return sources[src] }})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<span class="site-themed" data-minimap="image" data-src-asset="marketing/content/blog/diagrams/post/flow.excalidraw">`,
		`<img src="/assets/blog/post/shot.png" alt="Shot" loading="lazy" data-minimap="image" data-src-asset="marketing/public/assets/blog/post/shot.png"/>`,
		`data-src-asset="marketing/public/assets/blog/post/clip.mp4"><video`,
		`<img src="https://example.com/x.png" alt="Elsewhere" loading="lazy" data-minimap="image"/>`,
	} {
		if !strings.Contains(doc.HTML, want) {
			t.Errorf("missing %s in:\n%s", want, doc.HTML)
		}
	}
	checkOnlyAddsAttributes(t, "assets", body, SiteSource{Asset: func(src string) string { return sources[src] }})
}
