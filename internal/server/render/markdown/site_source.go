package markdown

import (
	"sort"
	"strconv"

	"github.com/yuin/goldmark/ast"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	xhtml "golang.org/x/net/html"
)

// Source-mapped site markdown: the dev mode render that lets an editor
// overlay (redline) map the page back to the file. On top of RenderSiteDoc's
// HTML it tags every top-level block and every list item with
// data-src-lines="START-END", the 1-based, inclusive lines of the source file
// the block came from. A block the site wraps (a code frame, a callout, a
// table's two forms) carries it on the outermost element. A raw HTML block
// has no element (the site drops raw HTML), so it carries nothing.
//
// An image or video whose source is a file of its own (an Excalidraw
// diagram, say) also carries data-src-asset with that file's repo path, on
// the element that renders it (the themed pair's frame, the video's frame,
// or the <img>).
//
// The production render never takes this path, so its HTML is unchanged.

// SiteSource is where a document's body sits in its source file.
type SiteSource struct {
	// LineOffset is how many lines of the file come before the body: the
	// frontmatter's, or 0.
	LineOffset int
	// Asset maps an image's src, as written in the markdown, to the repo
	// path of the file it is made from, or "" when it has none; nil for
	// none at all.
	Asset func(src string) string
}

// RenderSiteDocSource is RenderSiteDoc with the source line tags.
func RenderSiteDocSource(body string, src SiteSource) (SiteDoc, error) {
	return renderSite(body, NewSiteIDs(), &src)
}

// siteMDSource is siteMD with every block parser wrapped to record the
// lines each block spans, and the transformer that turns those into
// data-src-lines.
var siteMDSource = newSiteMD(
	[]parser.Option{
		parser.WithBlockParsers(sourceBlockParsers()...),
		parser.WithInlineParsers(parser.DefaultInlineParsers()...),
		parser.WithParagraphTransformers(parser.DefaultParagraphTransformers()...),
	},
	[]util.PrioritizedValue{util.Prioritized(siteSourceLines{}, 200)},
	[]util.PrioritizedValue{util.Prioritized(siteSourceRenderers{}, 100)},
)

var siteSourceKey = parser.NewContextKey()

// sourceBlockParsers are goldmark's block parsers, each wrapped in a
// sourceParser.
func sourceBlockParsers() []util.PrioritizedValue {
	defaults := parser.DefaultBlockParsers()
	out := make([]util.PrioritizedValue, len(defaults))
	for i, v := range defaults {
		out[i] = util.Prioritized(sourceParser{v.Value.(parser.BlockParser)}, v.Priority)
	}
	return out
}

// sourceSpans collects, per block, the source lines its parser consumed.
// goldmark keeps the text lines of a leaf block (Lines), but not the lines
// that open or close one (a code fence, a setext underline) nor a
// container's own lines (a list item's marker, a blockquote's ">"), so the
// parsers report every line they take.
type sourceSpans struct {
	// lineStarts is the byte offset each source line starts at.
	lineStarts []int
	spans      map[ast.Node][2]int
	offset     int
}

func newSourceSpans(source []byte, offset int) *sourceSpans {
	s := &sourceSpans{lineStarts: []int{0}, spans: map[ast.Node][2]int{}, offset: offset}
	for i, c := range source {
		if c == '\n' && i+1 < len(source) {
			s.lineStarts = append(s.lineStarts, i+1)
		}
	}
	return s
}

// line is the 0-based line holding byte offset off.
func (s *sourceSpans) line(off int) int {
	return sort.Search(len(s.lineStarts), func(i int) bool { return s.lineStarts[i] > off }) - 1
}

// take records that n's parser consumed the line holding offset off.
func (s *sourceSpans) take(n ast.Node, off int) {
	l := s.line(off)
	span, ok := s.spans[n]
	if !ok {
		s.spans[n] = [2]int{l, l}
		return
	}
	s.spans[n] = [2]int{min(span[0], l), max(span[1], l)}
}

// sourceParser wraps a block parser to report the lines it consumes: the
// line it opens a block on, and every line it continues the block on. A
// line that closes a block counts when the parser consumed it (a closing
// code fence does; the blank line that ends a paragraph does not).
type sourceParser struct {
	parser.BlockParser
}

func (p sourceParser) Open(parent ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	_, pos := reader.Position()
	node, state := p.BlockParser.Open(parent, reader, pc)
	if s, ok := pc.Get(siteSourceKey).(*sourceSpans); ok && node != nil {
		s.take(node, pos.Start)
	}
	return node, state
}

func (p sourceParser) Continue(node ast.Node, reader text.Reader, pc parser.Context) parser.State {
	line, pos := reader.Position()
	state := p.BlockParser.Continue(node, reader, pc)
	if s, ok := pc.Get(siteSourceKey).(*sourceSpans); ok {
		if state&parser.Close == 0 {
			s.take(node, pos.Start)
		} else if afterLine, afterPos := reader.Position(); afterLine != line || afterPos != pos {
			s.take(node, pos.Start)
		}
	}
	return state
}

// SetOption passes options to the wrapped parser, as goldmark would.
func (p sourceParser) SetOption(name parser.OptionName, value any) {
	if so, ok := p.BlockParser.(parser.SetOptioner); ok {
		so.SetOption(name, value)
	}
}

// rangeOf is the 0-based, inclusive lines n spans: the lines its parser
// consumed, its text lines and its children's, without trailing blank lines
// (a list item takes the blank line before its next sibling). ok is false
// for a block that has no lines.
func (s *sourceSpans) rangeOf(n ast.Node, source []byte) (start, end int, ok bool) {
	add := func(a, b int) {
		if !ok {
			start, end, ok = a, b, true
			return
		}
		start, end = min(start, a), max(end, b)
	}
	// A paragraph's parser runs on past the lines it keeps: a table, or a
	// setext heading, takes over the lines it parsed, so a paragraph is its
	// text lines alone.
	if span, found := s.spans[n]; found && n.Kind() != ast.KindParagraph {
		add(span[0], span[1])
	}
	if n.Type() == ast.TypeBlock {
		lines := n.Lines()
		for i := 0; i < lines.Len(); i++ {
			seg := lines.At(i)
			add(s.line(seg.Start), s.line(max(seg.Start, seg.Stop-1)))
		}
	}
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if c.Type() != ast.TypeBlock {
			continue
		}
		if a, b, found := s.rangeOf(c, source); found {
			add(a, b)
			// The delimiter row under a table's header has no node.
			if c.Kind() == east.KindTableHeader {
				add(b+1, b+1)
			}
		}
	}
	for ok && end > start && util.IsBlank(s.text(end, source)) {
		end--
	}
	return start, end, ok
}

// text is line l of source.
func (s *sourceSpans) text(l int, source []byte) []byte {
	if l < 0 || l >= len(s.lineStarts) {
		return nil
	}
	stop := len(source)
	if l+1 < len(s.lineStarts) {
		stop = s.lineStarts[l+1]
	}
	return source[s.lineStarts[l]:stop]
}

// attr is n's data-src-lines value: 1-based lines of the whole file.
func (s *sourceSpans) attr(n ast.Node, source []byte) (string, bool) {
	start, end, ok := s.rangeOf(n, source)
	if !ok {
		return "", false
	}
	return strconv.Itoa(start+1+s.offset) + "-" + strconv.Itoa(end+1+s.offset), true
}

// siteSourceLines sets data-src-lines on every top-level block and every
// list item, from the lines the parsers recorded.
type siteSourceLines struct{}

func (siteSourceLines) Transform(doc *ast.Document, reader text.Reader, pc parser.Context) {
	s, ok := pc.Get(siteSourceKey).(*sourceSpans)
	if !ok {
		return
	}
	source := reader.Source()
	tag := func(n ast.Node) {
		if v, ok := s.attr(n, source); ok {
			n.SetAttributeString("data-src-lines", []byte(v))
		}
	}
	for c := doc.FirstChild(); c != nil; c = c.NextSibling() {
		tag(c)
	}
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && n.Kind() == ast.KindListItem {
			tag(n)
		}
		return ast.WalkContinue, nil
	})
}

// siteSourceRenderers render the blocks whose goldmark renderer drops
// their attributes or lays them out differently once they have some, as
// goldmark renders them without, plus the attributes:
//
//   - an indented code block, whose renderer drops them;
//   - a blockquote, whose renderer leaves out the newline after
//     <blockquote ...> when it has attributes, which would add a whitespace
//     difference to the dev render.
type siteSourceRenderers struct{}

func (siteSourceRenderers) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindCodeBlock, func(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			_, _ = w.WriteString("</code></pre>\n")
			return ast.WalkContinue, nil
		}
		_, _ = w.WriteString("<pre")
		if n.Attributes() != nil {
			html.RenderAttributes(w, n, nil)
		}
		_, _ = w.WriteString("><code>")
		for i := 0; i < n.Lines().Len(); i++ {
			line := n.Lines().At(i)
			_, _ = w.Write(util.EscapeHTML(line.Value(source)))
		}
		return ast.WalkContinue, nil
	})
	reg.Register(ast.KindBlockquote, func(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			_, _ = w.WriteString("</blockquote>\n")
			return ast.WalkContinue, nil
		}
		_, _ = w.WriteString("<blockquote")
		if n.Attributes() != nil {
			html.RenderAttributes(w, n, html.BlockquoteAttributeFilter)
		}
		_, _ = w.WriteString(">\n")
		return ast.WalkContinue, nil
	})
}

// moveSourceLines moves from's data-src-lines onto to, the element that now
// renders from's block. A no-op when from has none, as outside dev mode.
func moveSourceLines(from, to *xhtml.Node) {
	for i, a := range from.Attr {
		if a.Key == "data-src-lines" {
			from.Attr = append(from.Attr[:i], from.Attr[i+1:]...)
			to.Attr = append(to.Attr, a)
			return
		}
	}
}
