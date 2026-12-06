package markdown

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Site markdown: the public site's own content (docs, blog posts and
// changelog entries). It is ours, not user input, so it skips the comment
// sanitizer, but like the React renderer it replaced (react-markdown +
// GFM) it drops raw HTML and keeps soft line breaks. On top of plain GFM it adds:
//
//   - ids on h2 and h3, from SiteSlug of the heading's source text with
//     -2, -3, ... for repeats, plus a "#" link to the heading. Deep links
//     and search hits point at these ids, so the rule must not drift
//     (marketing/heading_ids_test.go pins it against the React output).
//   - fenced code highlighted by the same tree-sitter / chroma path as
//     comments, inside a frame with a language chip and a Copy button
//     (site.js wires the button). Shell arguments and JSON keys get their
//     own classes, so the site's code colors match the React site's.
//     templ, which neither highlighter knows, has a scanner of its own
//     (highlightTempl) that emits the same tree-sitter classes.
//   - marked lines: a fence whose info string carries a line list after
//     the language, as in ```go {2,5-7}, wraps each line in a
//     site-code-line span and marks the listed ones, so the CSS can tint
//     them and dim the rest.
//   - callouts: a blockquote opening with [!info], [!tip], [!warn] /
//     [!warning], [!error] / [!caution] or [!note], then an optional title,
//     renders as a colored note; [!details] renders as a collapsed
//     <details>.
//   - tables render twice: a table for wide screens and one card per row
//     for phones; CSS shows one.
//   - external (http/https) links open in a new tab; images load lazily.
//   - themed images: ![alt](/path/name.svg#themed) names a diagram
//     exported twice, name-dark.svg and name-light.svg; both render, and
//     the CSS shows the one that matches the page's theme.
//   - videos: ![alt](/path/name.mp4) (or .webm) renders as a muted,
//     looping <video> labeled by the alt text, with a play / pause button
//     (site-docs.js plays it while it is on screen).
//   - data-minimap on the block landmarks (code, tables, images, callouts,
//     details), which the blog minimap draws as scaled copies.
//
// The class names it emits (site-code*, site-callout*, site-details,
// site-table*, site-heading-anchor) are styled by ui/styles/site.css and
// site-docs.css.
var siteMD = newSiteMD(nil, nil, nil)

// newSiteMD builds the site's goldmark: siteMD, or with parserOpts a parser
// of its own (siteMDSource's), plus extra AST transformers and node
// renderers.
func newSiteMD(parserOpts []parser.Option, transformers, renderers []util.PrioritizedValue) goldmark.Markdown {
	var opts []goldmark.Option
	if parserOpts != nil {
		// First: a parser set later would drop the options below.
		opts = append(opts, goldmark.WithParser(parser.NewParser(parserOpts...)))
	}
	return goldmark.New(append(opts,
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithParserOptions(
			parser.WithASTTransformers(append([]util.PrioritizedValue{util.Prioritized(siteHeadingIDs{}, 100)}, transformers...)...),
		),
		goldmark.WithRendererOptions(
			renderer.WithNodeRenderers(append([]util.PrioritizedValue{util.Prioritized(siteFences{}, 100)}, renderers...)...),
		),
	)...)
}

var (
	siteSlugStrip = regexp.MustCompile(`[^a-z0-9\s-]`)
	siteSlugSpace = regexp.MustCompile(`\s+`)
	siteSlugDash  = regexp.MustCompile(`-+`)
)

// SiteSlug is a heading's anchor id: lowercased, everything but letters,
// digits, whitespace and dashes dropped, whitespace runs turned into one
// dash, repeated dashes collapsed, and leading or trailing dashes trimmed.
// It matches slugify in the React renderer it replaced, so existing links
// keep landing on the same headings.
func SiteSlug(s string) string {
	s = siteSlugStrip.ReplaceAllString(strings.ToLower(s), "")
	s = siteSlugSpace.ReplaceAllString(s, "-")
	s = siteSlugDash.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

// SiteIDs hands out the heading ids of one page. A page that renders
// several documents (the /changelog entries) shares one, so ids stay unique
// across the page, and reserves the ids it sets itself (entry anchors) so no
// heading takes them.
type SiteIDs struct {
	taken map[string]bool
	count map[string]int
}

// NewSiteIDs returns an id registry with reserved already taken.
func NewSiteIDs(reserved ...string) *SiteIDs {
	ids := &SiteIDs{taken: map[string]bool{}, count: map[string]int{}}
	for _, id := range reserved {
		ids.taken[id] = true
	}
	return ids
}

// next is the id for a heading whose slug is base: base itself the first
// time, then base-2, base-3, ... (the React renderer's rule), skipping any id
// already taken.
func (ids *SiteIDs) next(base string) string {
	for {
		ids.count[base]++
		id := base
		if n := ids.count[base]; n > 1 {
			id = base + "-" + strconv.Itoa(n)
		}
		if !ids.taken[id] {
			ids.taken[id] = true
			return id
		}
	}
}

var (
	siteIDsKey      = parser.NewContextKey()
	siteHeadingsKey = parser.NewContextKey()
)

// SiteHeading is an h2 or h3 of a rendered document.
type SiteHeading struct {
	Level int
	ID    string
	// Text is the heading's source text with the emphasis and code markers
	// (* _ `) removed, as the React site's "On this page" list showed it.
	Text string
	// Line is the 1-based source line the heading starts on.
	Line int
}

// SiteDoc is one rendered site document.
type SiteDoc struct {
	HTML     string
	Headings []SiteHeading
}

// siteHeadingIDs stamps an id on every h2 and h3. The slug comes from the
// heading's source text with the emphasis and code markers (* _ `) removed,
// as the React renderer did; the render's SiteIDs makes it unique.
type siteHeadingIDs struct{}

func (siteHeadingIDs) Transform(doc *ast.Document, reader text.Reader, pc parser.Context) {
	source := reader.Source()
	ids, _ := pc.Get(siteIDsKey).(*SiteIDs)
	if ids == nil {
		ids = NewSiteIDs()
	}
	headings, _ := pc.Get(siteHeadingsKey).(*[]SiteHeading)
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		h, ok := n.(*ast.Heading)
		if !entering || !ok || (h.Level != 2 && h.Level != 3) {
			return ast.WalkContinue, nil
		}
		var raw strings.Builder
		lines := h.Lines()
		for i := 0; i < lines.Len(); i++ {
			seg := lines.At(i)
			raw.Write(seg.Value(source))
		}
		text := strings.TrimSpace(strings.NewReplacer("*", "", "_", "", "`", "").Replace(raw.String()))
		id := ids.next(SiteSlug(text))
		h.SetAttributeString("id", []byte(id))
		if headings != nil {
			line := 1
			if lines.Len() > 0 {
				line += bytes.Count(source[:lines.At(0).Start], []byte("\n"))
			}
			*headings = append(*headings, SiteHeading{Level: h.Level, ID: id, Text: text, Line: line})
		}
		return ast.WalkSkipChildren, nil
	})
}

// RenderSite renders one site content document to HTML. See siteMD for
// what it supports. Output is not cached here: callers render a fixed set
// of documents once.
func RenderSite(body string) (string, error) {
	return RenderSiteWith(body, NewSiteIDs())
}

// RenderSiteWith is RenderSite for one of several documents on a page:
// heading ids come from ids, which the page's documents share.
func RenderSiteWith(body string, ids *SiteIDs) (string, error) {
	doc, err := renderSite(body, ids, nil)
	return doc.HTML, err
}

// RenderSiteDoc renders a document that is a page of its own (a docs page,
// a blog post) and lists its h2 and h3 headings, for the page's table of
// contents and search index.
func RenderSiteDoc(body string) (SiteDoc, error) {
	return renderSite(body, NewSiteIDs(), nil)
}

// renderSite renders body; with src, the source-mapped way
// (RenderSiteDocSource).
func renderSite(body string, ids *SiteIDs, src *SiteSource) (SiteDoc, error) {
	if body == "" {
		return SiteDoc{}, nil
	}
	var headings []SiteHeading
	pc := parser.NewContext()
	pc.Set(siteIDsKey, ids)
	pc.Set(siteHeadingsKey, &headings)
	md := siteMD
	if src != nil {
		md = siteMDSource
		pc.Set(siteSourceKey, newSourceSpans([]byte(body), src.LineOffset))
	}
	var buf bytes.Buffer
	if err := md.Convert([]byte(body), &buf, parser.WithContext(pc)); err != nil {
		return SiteDoc{}, err
	}
	doc := SiteDoc{HTML: buf.String(), Headings: headings}
	nodes, err := parseFragment(buf.String())
	if err != nil {
		return doc, nil
	}
	var asset func(string) string
	if src != nil {
		asset = src.Asset
	}
	var out bytes.Buffer
	for _, node := range nodes {
		node = decorateSiteNode(node, asset)
		if err := xhtml.Render(&out, node); err != nil {
			return doc, nil
		}
	}
	doc.HTML = out.String()
	return doc, nil
}

// decorateSiteNode applies the site's HTML touches to n and its subtree and
// returns the node to keep in n's place (a code frame replaces its <pre>, a
// callout its <blockquote>, the desktop and phone forms their <table>).
// asset, when set, names an image's source file (SiteSource.Asset).
func decorateSiteNode(n *xhtml.Node, asset func(string) string) *xhtml.Node {
	for child := n.FirstChild; child != nil; {
		next := child.NextSibling
		if replacement := decorateSiteNode(child, asset); replacement != child {
			// The replacement may hold child itself (a table in its
			// frame), which then has left n already.
			if child.Parent == n {
				n.RemoveChild(child)
			}
			n.InsertBefore(replacement, next)
		}
		child = next
	}
	if n.Type != xhtml.ElementNode {
		return n
	}
	switch n.DataAtom {
	case atom.Pre:
		if frame := siteCodeFrame(n); frame != nil {
			moveSourceLines(n, frame)
			return frame
		}
	case atom.H2, atom.H3:
		if id := attr(n, "id"); id != "" {
			n.AppendChild(siteHeadingAnchor(id, nodeText(n)))
		}
	case atom.A:
		if href := attr(n, "href"); strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") {
			n.Attr = append(n.Attr,
				xhtml.Attribute{Key: "target", Val: "_blank"},
				xhtml.Attribute{Key: "rel", Val: "noopener noreferrer"})
		}
	case atom.Img:
		figure := siteThemedImage(n)
		if figure == nil {
			figure = siteVideo(n)
		}
		if figure == nil {
			n.Attr = append(n.Attr,
				xhtml.Attribute{Key: "loading", Val: "lazy"},
				xhtml.Attribute{Key: "data-minimap", Val: "image"})
			figure = n
		}
		if asset != nil {
			if path := asset(attr(n, "src")); path != "" {
				figure.Attr = append(figure.Attr, xhtml.Attribute{Key: "data-src-asset", Val: path})
			}
		}
		return figure
	case atom.Blockquote:
		if callout := siteCallout(n); callout != nil {
			moveSourceLines(n, callout)
			return callout
		}
	case atom.Table:
		wrap := siteTable(n)
		moveSourceLines(n, wrap)
		return wrap
	}
	return n
}

// siteThemedImage renders a themed image (a src ending .svg#themed) as its
// dark and light variants in one frame, the light one hidden until the page
// is in the light theme. A span, since the image sits inside a <p>. nil for
// any other image.
//
// With #themed-narrow, each variant also has a narrow export
// (name-dark-narrow.svg, name-light-narrow.svg), laid out for a phone
// column: the variant becomes a picture whose source swaps it in at
// siteNarrowMedia, and the theme class moves to the picture.
func siteThemedImage(img *xhtml.Node) *xhtml.Node {
	src := attr(img, "src")
	base, ok := strings.CutSuffix(src, ".svg#themed")
	narrow := false
	if !ok {
		base, narrow = strings.CutSuffix(src, ".svg#themed-narrow")
		if !narrow {
			return nil
		}
	}
	frame := element("span", "class", "site-themed", "data-minimap", "image")
	for _, theme := range []string{"dark", "light"} {
		variant := element("img", "src", base+"-"+theme+".svg", "alt", attr(img, "alt"))
		if title := attr(img, "title"); title != "" {
			variant.Attr = append(variant.Attr, xhtml.Attribute{Key: "title", Val: title})
		}
		variant.Attr = append(variant.Attr, xhtml.Attribute{Key: "loading", Val: "lazy"})
		if !narrow {
			variant.Attr = append([]xhtml.Attribute{{Key: "class", Val: "site-themed-" + theme}}, variant.Attr...)
			frame.AppendChild(variant)
			continue
		}
		picture := element("picture", "class", "site-themed-"+theme)
		picture.AppendChild(element("source", "media", siteNarrowMedia, "srcset", base+"-"+theme+"-narrow.svg"))
		picture.AppendChild(variant)
		frame.AppendChild(picture)
	}
	return frame
}

// siteNarrowMedia is the viewport a #themed-narrow diagram switches to its
// narrow export at: a phone, where the blog column is under about 530px.
const siteNarrowMedia = "(max-width: 560px)"

// siteVideo renders an "image" whose src is a video (.mp4 or .webm) as a
// muted, looping, inline <video> labeled by the alt text, with a play /
// pause button over it. The video has no autoplay: site-docs.js plays it
// while it is on screen (never under reduced motion, where the button
// starts it) and the button toggles it. A span, since the image sits
// inside a <p>. nil for any other image.
func siteVideo(img *xhtml.Node) *xhtml.Node {
	src := attr(img, "src")
	path, _, _ := strings.Cut(src, "#")
	path, _, _ = strings.Cut(path, "?")
	if ext := strings.ToLower(path); !strings.HasSuffix(ext, ".mp4") && !strings.HasSuffix(ext, ".webm") {
		return nil
	}
	frame := element("span", "class", "site-video", "data-site-video", "", "data-minimap", "image")
	video := element("video", "src", src, "muted", "", "loop", "", "playsinline", "", "preload", "metadata")
	if alt := attr(img, "alt"); alt != "" {
		video.Attr = append(video.Attr, xhtml.Attribute{Key: "aria-label", Val: alt})
	}
	if title := attr(img, "title"); title != "" {
		video.Attr = append(video.Attr, xhtml.Attribute{Key: "title", Val: title})
	}
	frame.AppendChild(video)
	if toggle := firstElementNode(siteVideoToggle); toggle != nil {
		frame.AppendChild(toggle)
	}
	return frame
}

// siteVideoToggle covers its video, so a click anywhere on it plays or
// pauses; site-docs.js keeps its label and the frame's data-state current,
// and the CSS shows the matching glyph.
const siteVideoToggle = `<button type="button" class="site-video-toggle" aria-label="Play animation" data-site-video-toggle="">` +
	`<span class="site-video-state site-video-play" aria-hidden="true"><svg width="14" height="14" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="M8 5.5v13a1 1 0 0 0 1.5.86l11-6.5a1 1 0 0 0 0-1.72l-11-6.5A1 1 0 0 0 8 5.5z"></path></svg></span>` +
	`<span class="site-video-state site-video-pause" aria-hidden="true"><svg width="12" height="12" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><rect x="5" y="4" width="5" height="16" rx="1"></rect><rect x="14" y="4" width="5" height="16" rx="1"></rect></svg></span>` +
	`</button>`

// siteHeadingAnchor is the "#" link after a heading's text; site.js copies
// the heading's URL when it is clicked.
func siteHeadingAnchor(id, headingText string) *xhtml.Node {
	a := element("a", "class", "site-heading-anchor", "href", "#"+id,
		"aria-label", `Copy link to "`+strings.TrimSpace(headingText)+`"`, "data-site-heading-anchor", "")
	a.AppendChild(&xhtml.Node{Type: xhtml.TextNode, Data: "#"})
	return a
}

// siteCodeFrame wraps a fenced code block: a header with the language and a
// Copy button over the highlighted code, or just a plain frame when the
// fence names no language. nil for a <pre> that holds no <code>.
func siteCodeFrame(pre *xhtml.Node) *xhtml.Node {
	code := firstElementChild(pre, "code")
	if code == nil {
		return nil
	}
	lang := codeLanguage(code)
	frame := element("div", "class", "site-code", "data-minimap", "code")
	body := element("div", "class", "site-code-body")
	if lang == "" {
		body.AppendChild(markCodeLines(frame, plainPre(nodeText(code)), attr(pre, "data-mark-lines")))
		frame.AppendChild(body)
		return frame
	}
	head := element("div", "class", "site-code-head")
	chip := element("span", "class", "site-code-lang")
	chip.AppendChild(&xhtml.Node{Type: xhtml.TextNode, Data: lang})
	head.AppendChild(chip)
	if copyBtn := firstElementNode(siteCopyButton); copyBtn != nil {
		head.AppendChild(copyBtn)
	}
	frame.AppendChild(head)
	var highlighted *xhtml.Node
	if lang == "templ" {
		highlighted = firstElementNode(`<pre class="chroma"><code>` + highlightTempl(nodeText(code)) + `</code></pre>`)
	} else {
		highlighted = renderHighlightedPre(pre)
	}
	if highlighted == nil {
		highlighted = plainPre(nodeText(code))
	} else {
		if highlighted.Parent != nil {
			highlighted.Parent.RemoveChild(highlighted)
		}
		if out := firstElementChild(highlighted, "code"); out != nil {
			switch {
			case siteShellLangs[lang]:
				markShellArgs(out)
			case lang == "json":
				markJSONKeys(out)
			}
		}
	}
	body.AppendChild(markCodeLines(frame, highlighted, attr(pre, "data-mark-lines")))
	frame.AppendChild(body)
	return frame
}

// plainPre is an unhighlighted <pre><code> holding text.
func plainPre(text string) *xhtml.Node {
	pre := element("pre")
	code := element("code")
	code.AppendChild(&xhtml.Node{Type: xhtml.TextNode, Data: strings.TrimSuffix(text, "\n")})
	pre.AppendChild(code)
	return pre
}

// siteCopyButton carries both of its states; site.js swaps which one shows.
const siteCopyButton = `<button type="button" class="site-code-copy" data-site-copy aria-label="Copy code">` +
	`<span class="site-code-copy-idle"><svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="9" y="9" width="13" height="13" rx="2" ry="2"></rect><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"></path></svg>Copy</span>` +
	`<span class="site-code-copy-done"><svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="20 6 9 17 4 12"></polyline></svg>Copied</span>` +
	`</button>`

func element(tag string, attrs ...string) *xhtml.Node {
	n := &xhtml.Node{Type: xhtml.ElementNode, Data: tag, DataAtom: atom.Lookup([]byte(tag))}
	for i := 0; i+1 < len(attrs); i += 2 {
		n.Attr = append(n.Attr, xhtml.Attribute{Key: attrs[i], Val: attrs[i+1]})
	}
	return n
}

func attr(n *xhtml.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

var siteCalloutRE = regexp.MustCompile(`(?i)^\[!(info|tip|warn|warning|error|caution|note|details)\]\s*(.*)`)

// siteCalloutIcons are the glyphs before a callout's title, by kind.
var siteCalloutIcons = map[string]string{"info": "ℹ", "tip": "✦", "warn": "⚠", "error": "✕"}

// siteCallout turns a blockquote whose first paragraph opens with a
// [!kind] marker into a callout, or into a collapsed <details> for
// [!details]. The marker paragraph supplies the kind and the title and is
// dropped; the rest of the blockquote is the body. nil for a plain
// blockquote.
func siteCallout(bq *xhtml.Node) *xhtml.Node {
	first := bq.FirstChild
	for first != nil && first.Type != xhtml.ElementNode {
		first = first.NextSibling
	}
	if first == nil || first.DataAtom != atom.P {
		return nil
	}
	m := siteCalloutRE.FindStringSubmatch(nodeText(first))
	if m == nil {
		return nil
	}
	kind, title := strings.ToLower(m[1]), strings.TrimSpace(m[2])
	switch kind {
	case "warning":
		kind = "warn"
	case "caution":
		kind = "error"
	case "note":
		kind = "info"
	}
	bq.RemoveChild(first)
	body := element("div")
	for child := bq.FirstChild; child != nil; child = bq.FirstChild {
		bq.RemoveChild(child)
		body.AppendChild(child)
	}

	if kind == "details" {
		if title == "" {
			title = "Details"
		}
		details := element("details", "class", "site-details", "data-minimap", "details")
		summary := element("summary")
		if icon := firstElementNode(siteDetailsChevron); icon != nil {
			summary.AppendChild(icon)
		}
		label := element("span")
		label.AppendChild(textNode(title))
		summary.AppendChild(label)
		details.AppendChild(summary)
		body.Attr = append(body.Attr, xhtml.Attribute{Key: "class", Val: "site-details-body"})
		details.AppendChild(body)
		return details
	}

	if title == "" {
		title = kind
	}
	callout := element("div", "class", "site-callout site-callout-"+kind, "data-minimap", "callout")
	head := element("div", "class", "site-callout-head")
	icon := element("span", "class", "site-callout-icon", "aria-hidden", "true")
	icon.AppendChild(textNode(siteCalloutIcons[kind]))
	label := element("span", "class", "site-callout-title")
	label.AppendChild(textNode(title))
	head.AppendChild(icon)
	head.AppendChild(label)
	callout.AppendChild(head)
	body.Attr = append(body.Attr, xhtml.Attribute{Key: "class", Val: "site-callout-body"})
	callout.AppendChild(body)
	return callout
}

const siteDetailsChevron = `<svg width="10" height="10" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9 18l6-6-6-6"></path></svg>`

// siteTable renders a table in its two forms, both tagged for the minimap
// (which skips the hidden one): the table itself for wide screens, and one
// card per body row for phones, each cell under its column's header.
func siteTable(table *xhtml.Node) *xhtml.Node {
	var headers []string
	var rows [][]*xhtml.Node
	walkElements(table, func(n *xhtml.Node) {
		switch n.DataAtom {
		case atom.Th:
			headers = append(headers, strings.TrimSpace(nodeText(n)))
		case atom.Tr:
			if n.Parent == nil || n.Parent.DataAtom != atom.Tbody {
				return
			}
			var cells []*xhtml.Node
			for td := n.FirstChild; td != nil; td = td.NextSibling {
				if td.Type == xhtml.ElementNode && td.DataAtom == atom.Td {
					cells = append(cells, td)
				}
			}
			if len(cells) > 0 {
				rows = append(rows, cells)
			}
		}
	})

	wrap := element("div", "class", "site-table")
	wide := element("div", "class", "site-table-wide", "data-minimap", "table")
	if table.Parent != nil {
		// A table inside a list item or a callout: the frame takes its
		// place (decorateSiteNode).
		table.Parent.RemoveChild(table)
	}
	wide.AppendChild(table)
	wrap.AppendChild(wide)
	cards := element("div", "class", "site-table-cards", "data-minimap", "table")
	for _, cells := range rows {
		card := element("div", "class", "site-table-card")
		for i, td := range cells {
			cell := element("div", "class", "site-table-cell")
			if i < len(headers) && headers[i] != "" {
				label := element("div", "class", "site-table-label")
				label.AppendChild(textNode(headers[i]))
				cell.AppendChild(label)
			}
			value := element("div", "class", "site-table-value")
			for c := td.FirstChild; c != nil; c = c.NextSibling {
				value.AppendChild(cloneNode(c))
			}
			cell.AppendChild(value)
			card.AppendChild(cell)
		}
		cards.AppendChild(card)
	}
	wrap.AppendChild(cards)
	return wrap
}

// walkElements calls fn on every element under n, in document order.
func walkElements(n *xhtml.Node, fn func(*xhtml.Node)) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode {
			fn(c)
		}
		walkElements(c, fn)
	}
}

// cloneNode deep-copies n, detached.
func cloneNode(n *xhtml.Node) *xhtml.Node {
	out := &xhtml.Node{Type: n.Type, DataAtom: n.DataAtom, Data: n.Data, Namespace: n.Namespace}
	out.Attr = append([]xhtml.Attribute(nil), n.Attr...)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		out.AppendChild(cloneNode(c))
	}
	return out
}

func textNode(s string) *xhtml.Node {
	return &xhtml.Node{Type: xhtml.TextNode, Data: s}
}

// siteShellLangs are the fence languages whose arguments markShellArgs
// colors.
var siteShellLangs = map[string]bool{"bash": true, "sh": true, "shell": true, "zsh": true, "console": true}

// markShellArgs wraps the words a shell command takes in site-sh-arg
// spans. Tree-sitter leaves them as plain text, but the React site's
// highlighter colored them like strings, which is most of what a gs
// command line is. A command starts at a function name and runs to an
// operator, a keyword, or the end of a line not continued with "\".
func markShellArgs(code *xhtml.Node) {
	inCmd := false
	var line strings.Builder
	for child := code.FirstChild; child != nil; {
		next := child.NextSibling
		if child.Type == xhtml.ElementNode {
			class := attr(child, "class")
			text := nodeText(child)
			switch {
			case class == "ts-function":
				inCmd = true
			case class == "ts-keyword":
				inCmd = false
			case class == "ts-operator" && strings.Contains("| || && ; & |&", strings.TrimSpace(text)):
				inCmd = false
			}
			line.WriteString(text)
			child = next
			continue
		}
		if child.Type != xhtml.TextNode {
			child = next
			continue
		}
		var parts []*xhtml.Node
		var plain strings.Builder
		flush := func() {
			if plain.Len() > 0 {
				parts = append(parts, textNode(plain.String()))
				plain.Reset()
			}
		}
		data := child.Data
		for i := 0; i < len(data); {
			c := data[i]
			switch {
			case c == '\n':
				if !strings.HasSuffix(strings.TrimRight(line.String(), " \t"), `\`) {
					inCmd = false
				}
				line.Reset()
				plain.WriteByte(c)
				i++
			case c == ' ' || c == '\t' || !inCmd:
				line.WriteByte(c)
				plain.WriteByte(c)
				i++
			default:
				end := i
				for end < len(data) && data[end] != ' ' && data[end] != '\t' && data[end] != '\n' {
					end++
				}
				flush()
				word := element("span", "class", "site-sh-arg")
				word.AppendChild(textNode(data[i:end]))
				parts = append(parts, word)
				line.WriteString(data[i:end])
				i = end
			}
		}
		flush()
		for _, p := range parts {
			code.InsertBefore(p, child)
		}
		code.RemoveChild(child)
		child = next
	}
}

// markJSONKeys gives an object key (a string followed by ":") the
// site-json-key class in place of ts-string, as the React site colored
// keys apart from values.
func markJSONKeys(code *xhtml.Node) {
	for child := code.FirstChild; child != nil; child = child.NextSibling {
		if child.Type != xhtml.ElementNode || attr(child, "class") != "ts-string" {
			continue
		}
		if next := child.NextSibling; next != nil && next.Type == xhtml.TextNode && strings.HasPrefix(strings.TrimLeft(next.Data, " \t"), ":") {
			setAttr(child, "class", "site-json-key")
		}
	}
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

// siteFences renders a fenced code block as goldmark does, plus the lines
// its info string marks: ```go {2,5-7} puts data-mark-lines="2,5-7" on the
// <pre>, which siteCodeFrame turns into marked lines.
type siteFences struct{}

func (siteFences) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindFencedCodeBlock, renderSiteFence)
}

var siteFenceMarks = regexp.MustCompile(`\{([\d,\s-]+)\}`)

func renderSiteFence(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		_, _ = w.WriteString("</code></pre>\n")
		return ast.WalkContinue, nil
	}
	n := node.(*ast.FencedCodeBlock)
	_, _ = w.WriteString("<pre")
	if n.Info != nil {
		// The list is digits, commas, spaces and dashes: nothing to escape.
		if m := siteFenceMarks.FindSubmatch(n.Info.Segment.Value(source)); m != nil {
			_, _ = w.WriteString(` data-mark-lines="` + string(m[1]) + `"`)
		}
	}
	if n.Attributes() != nil {
		html.RenderAttributes(w, n, nil) // data-src-lines, in dev mode
	}
	_, _ = w.WriteString("><code")
	// A fence with marks and no language (``` {2}) has no language class.
	if lang := n.Language(source); len(lang) > 0 && lang[0] != '{' {
		_, _ = w.WriteString(` class="language-`)
		_, _ = w.Write(util.EscapeHTML(lang))
		_, _ = w.WriteString(`"`)
	}
	_, _ = w.WriteString(">")
	for i := 0; i < n.Lines().Len(); i++ {
		line := n.Lines().At(i)
		_, _ = w.Write(util.EscapeHTML(line.Value(source)))
	}
	return ast.WalkContinue, nil
}

// markCodeLines splits the <code> in pre into one site-code-line span per
// line and adds site-code-line-marked to the lines spec lists ("2,5-7",
// 1-based), then tags frame site-code-marks for the CSS. Line spans are
// joined by the newlines they replace, so the code's text, and so what the
// Copy button copies, is unchanged. pre is returned as is when spec lists
// no line.
func markCodeLines(frame, pre *xhtml.Node, spec string) *xhtml.Node {
	code := firstElementChild(pre, "code")
	marked := parseMarkedLines(spec)
	if code == nil || marked == nil {
		return pre
	}
	lines := splitCodeLines(code)
	if n := len(lines); n > 1 && len(lines[n-1]) == 0 {
		lines = lines[:n-1] // the newline that ends the last line
	}
	for c := code.FirstChild; c != nil; c = code.FirstChild {
		code.RemoveChild(c)
	}
	for i, line := range lines {
		if i > 0 {
			code.AppendChild(textNode("\n"))
		}
		class := "site-code-line"
		if marked(i + 1) {
			class += " site-code-line-marked"
		}
		span := element("span", "class", class)
		for _, part := range line {
			span.AppendChild(part)
		}
		code.AppendChild(span)
	}
	setAttr(frame, "class", attr(frame, "class")+" site-code-marks")
	return pre
}

// parseMarkedLines reads a "2,5-7" line list into a membership test, or
// nil when it lists no line.
func parseMarkedLines(spec string) func(int) bool {
	type span struct{ from, to int }
	var spans []span
	for _, part := range strings.Split(spec, ",") {
		from, to, isRange := strings.Cut(strings.TrimSpace(part), "-")
		a, err := strconv.Atoi(strings.TrimSpace(from))
		if err != nil || a < 1 {
			continue
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(strings.TrimSpace(to)); err != nil || b < a {
				continue
			}
		}
		spans = append(spans, span{a, b})
	}
	if len(spans) == 0 {
		return nil
	}
	return func(line int) bool {
		for _, s := range spans {
			if line >= s.from && line <= s.to {
				return true
			}
		}
		return false
	}
}

// splitCodeLines splits n's content at its newlines: one entry per line,
// holding that line's nodes, detached. An element that runs across a
// newline (chroma's per-line wrappers do) is copied onto each line it
// touches, so every part keeps its classes. The newlines are dropped.
func splitCodeLines(n *xhtml.Node) [][]*xhtml.Node {
	lines := [][]*xhtml.Node{nil}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		var parts [][]*xhtml.Node
		switch c.Type {
		case xhtml.TextNode:
			for _, text := range strings.Split(c.Data, "\n") {
				var part []*xhtml.Node
				if text != "" {
					part = append(part, textNode(text))
				}
				parts = append(parts, part)
			}
		case xhtml.ElementNode:
			for _, inner := range splitCodeLines(c) {
				var part []*xhtml.Node
				if len(inner) > 0 {
					shell := &xhtml.Node{Type: c.Type, DataAtom: c.DataAtom, Data: c.Data, Namespace: c.Namespace}
					shell.Attr = append([]xhtml.Attribute(nil), c.Attr...)
					for _, node := range inner {
						shell.AppendChild(node)
					}
					part = append(part, shell)
				}
				parts = append(parts, part)
			}
		}
		for i, part := range parts {
			if i > 0 {
				lines = append(lines, nil)
			}
			lines[len(lines)-1] = append(lines[len(lines)-1], part...)
		}
	}
	return lines
}
