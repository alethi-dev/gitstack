// Package markdown renders comment bodies to HTML using goldmark (GFM
// extensions, hard wraps, raw HTML emitted) and sanitizes the result with
// bluemonday (UGCPolicy tightened: no images, exact highlighter class
// allowlist on pre/code/span, http/https/mailto links only, rel=noreferrer;
// plus benign structural tags details/summary/kbd and align/start attrs).
// Raw HTML is emitted by goldmark and then gated entirely by the sanitizer,
// so the allowlist is the security boundary. Output is cached in a bounded
// per-process LRU keyed by (comment_id, sha256(body)); editor previews
// (RenderPreview) bypass it.
//
// Render is a pure function: same input → same output, no side effects
// beyond the cache write.
package markdown

import (
	"bytes"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/alecthomas/chroma/v2"
	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var md = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithRendererOptions(
		html.WithHardWraps(),
		// Emit raw HTML so the benign structural tags that bot summaries
		// (Greptile, Dependabot, CodeRabbit) and humans embed — <h3>,
		// <details>/<summary>, <kbd>, aligned <div> — survive. Without this,
		// goldmark drops an HTML *block* like "<h3>x</h3>" entirely, text
		// included. commentSanitizer below is the security backstop: it
		// strips anything not on its allowlist (scripts, iframes, handlers).
		html.WithUnsafe(),
	),
)

// repositoryMD renders files, which follow CommonMark like GitHub's file
// view: a single newline inside a paragraph is a space, so hard-wrapped
// source reflows to the page width. Comments (md above) keep hard wraps.
var repositoryMD = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithRendererOptions(
		html.WithUnsafe(),
	),
)

var (
	commentChromaStyle     = resolveCommentChromaStyle()
	commentChromaFormatter = chromahtml.New(
		chromahtml.WithClasses(true),
		chromahtml.TabWidth(4),
	)
)

func resolveCommentChromaStyle() *chroma.Style {
	// The formatter emits classes, so this style never reaches the output:
	// fenced code in comments and READMEs is colored by the single served
	// chroma stylesheet (ui/server.ChromaCSS, generated from the tree-sitter
	// palette). Kept on the same base as ui/server.resolveChromaStyle.
	if s := styles.Get("github-dark"); s != nil {
		return s
	}
	return styles.Fallback
}

// highlightClassRe admits exactly the class attribute values our two
// highlighters and goldmark can put on <pre>/<code>/<span>, and nothing else.
//
// goldmark runs with WithUnsafe, so user-authored raw-HTML class attributes on
// those elements reach this regex too. The previous pattern accepted any
// lowercase token, which let a README or comment name shipped Tailwind
// utilities (fixed positioning, viewport insets, z-index) and redress the page
// around it. The allowlist is now the exact token set from highlightClasses,
// compiled into an anchored alternation because bluemonday only offers regexp
// matchers. A space-separated list must consist solely of allowlisted tokens;
// one foreign token fails the whole match and bluemonday drops the attribute.
// The highlighters never emit a mixed list, so nothing legitimate is lost, and
// dropping is simpler and safer than rewriting the value.
var highlightClassRe = func() *regexp.Regexp {
	alts := make([]string, 0, len(highlightClasses())+1)
	for _, class := range highlightClasses() {
		alts = append(alts, regexp.QuoteMeta(class))
	}
	// goldmark's fenced-code marker, language-<info string>. The highlighter
	// consumes it before sanitization on every block it can render, so this
	// mostly covers inline <code class="language-x"> and blocks the lexer
	// rejected. No stylesheet targets it; it is kept for fidelity only.
	alts = append(alts, `language-[a-z0-9+#._-]+`)
	token := `(?:` + strings.Join(alts, "|") + `)`
	return regexp.MustCompile(`^` + token + `(?:\s+` + token + `)*$`)
}()

// highlightClasses returns the sorted set of class tokens the highlighters
// emit: every chroma.StandardTypes short name (the table chroma's html
// formatter takes its class names from: "chroma", "line", "cl", "k", "s1", ...)
// and every tree-sitter ts-* class. Both are read from the tables the emitters
// themselves use, so an upgrade on either side cannot leave the sanitizer
// stripping a class the stylesheet styles. TestHighlightClassAllowlistIsExact
// pins the literal list so any change is a visible review decision.
func highlightClasses() []string {
	seen := map[string]bool{}
	for _, class := range chroma.StandardTypes {
		if class != "" {
			seen[class] = true
		}
	}
	for _, class := range treesitter.Classes() {
		seen[class] = true
	}
	out := make([]string, 0, len(seen))
	for class := range seen {
		out = append(out, class)
	}
	slices.Sort(out)
	return out
}

var htmlAlignRe = regexp.MustCompile(`^(?:left|right|center)$`)
var olStartRe = regexp.MustCompile(`^\d+$`)
var mediaAttrRe = regexp.MustCompile(`^[a-zA-Z0-9\s().:_/%#,+\-=&]+$`)
var sourceTypeRe = regexp.MustCompile(`^image/(?:png|jpeg|gif|webp|svg\+xml)$`)

// repositoryStyleRe admits the declarations sanitizeRepositoryStyle keeps,
// plus the aspect-ratio sizeImage writes (authors' own aspect-ratio is
// dropped before it gets here).
var repositoryStyleRe = regexp.MustCompile(`^(?:\s*(?:text-align:\s*(?:left|right|center)|width:\s*(?:\d+(?:\.\d+)?%|\d+(?:\.\d+)?px)|max-width:\s*(?:\d+(?:\.\d+)?%|\d+(?:\.\d+)?px)|aspect-ratio:\s*auto\s+\d+(?:\.\d+)?\s*/\s*\d+(?:\.\d+)?);?)+\s*$`)
var srcsetAttrRe = regexp.MustCompile(`^[^<>"']+$`)
var srcsetDescriptorRe = regexp.MustCompile(`^\d+(?:\.\d+)?[xw]$`)

// imgTagRe matches any <img...> tag (self-closing or not). Bluemonday's
// UGCPolicy allows <img>; we strip it pre-sanitize so the sanitizer never
// sees one. Spec §Decisions excludes images from comment rendering.
var imgTagRe = regexp.MustCompile(`(?i)<img\b[^>]*>`)

var commentSanitizer = func() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	// Exact highlighter class allowlist on the elements the highlighters wrap.
	p.AllowAttrs("class").Matching(highlightClassRe).OnElements("pre", "code", "span")
	// Restrict link schemes and reject relative URLs.
	p.AllowURLSchemes("http", "https", "mailto")
	p.RequireParseableURLs(true)
	p.AllowRelativeURLs(false)
	p.RequireNoReferrerOnLinks(true)
	// Task-list inputs come through as `<input type="checkbox" disabled>`.
	p.AllowAttrs("type", "disabled", "checked").OnElements("input")
	// Benign structural tags bot summaries and humans routinely embed. These
	// are inert (no scripts, URLs, or event handlers), so allowlisting them
	// does not widen the XSS surface — bluemonday still strips handlers and
	// dangerous schemes on them.
	p.AllowElements("details", "summary", "kbd")
	p.AllowAttrs("align").Matching(htmlAlignRe).OnElements("div", "p")
	p.AllowAttrs("start").Matching(olStartRe).OnElements("ol")
	return p
}()

var repositorySanitizer = func() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	p.AllowAttrs("class").Matching(highlightClassRe).OnElements("pre", "code", "span")
	p.AllowURLSchemes("http", "https", "mailto")
	p.RequireParseableURLs(true)
	p.AllowRelativeURLs(true)
	p.RequireNoReferrerOnLinks(true)
	p.AllowAttrs("type", "disabled", "checked").OnElements("input")
	p.AllowAttrs("src", "alt", "title", "width", "height").OnElements("img")
	p.AllowAttrs("loading").Matching(regexp.MustCompile(`^(?:lazy|eager)$`)).OnElements("img")
	p.AllowAttrs("decoding").Matching(regexp.MustCompile(`^(?:async|sync|auto)$`)).OnElements("img")
	p.AllowElements("picture", "source")
	p.AllowAttrs("media").Matching(mediaAttrRe).OnElements("source")
	p.AllowAttrs("srcset").Matching(srcsetAttrRe).OnElements("source")
	p.AllowAttrs("type").Matching(sourceTypeRe).OnElements("source")
	p.AllowAttrs("align").Matching(htmlAlignRe).OnElements("div", "p", "img")
	p.AllowAttrs("style").Matching(repositoryStyleRe).OnElements("div", "p", "span", "img")
	p.AllowAttrs("target").Matching(regexp.MustCompile(`^_blank$`)).OnElements("a")
	// Heading anchors from stampHeadingIDs; only prefixed ids, only on headings.
	p.AllowAttrs("id").Matching(regexp.MustCompile(`^`+headingIDPrefix+`\S+$`)).OnElements("h1", "h2", "h3", "h4", "h5", "h6")
	return p
}()

type RepositoryOptions struct {
	ResolveLink  func(string) string
	ResolveImage func(string) string
	// ImageSize, when set, sizes the document's first image from its src
	// as written (before ResolveImage), so its box is reserved before it
	// loads. It is asked once per render, and its answer is cached with the
	// HTML, so the document ID must change when the image can.
	ImageSize func(src string) (ImageSize, bool)
}

// sanitize is exposed at package level so tests can exercise the sanitizer
// directly without round-tripping markdown.
func sanitize(html string) string {
	return commentSanitizer.Sanitize(html)
}

// Render renders a comment body to sanitized HTML. The result is the
// final on-the-wire body_html. commentID participates in the cache key
// only — pass "" if no comment ID is available.
func Render(commentID, body string) (string, error) {
	return render(md, "comment:"+commentID, body, commentSanitizer, true, nil, true)
}

// RenderPreview renders an unsaved comment body (the editor's Preview tab)
// through exactly the pipeline Render uses: the same goldmark config,
// highlighter, image strip, and comment sanitizer, so what the author
// previews is what posts. It skips the render cache: previews are one-off
// drafts, and caching them would only evict real comments' entries.
func RenderPreview(body string) (string, error) {
	return render(md, "", body, commentSanitizer, true, nil, false)
}

// RenderRepository renders repository-owned markdown to sanitized HTML. It
// permits a small sanitized subset of raw HTML that READMEs commonly use,
// allows generated markdown images, and lets the caller rewrite relative
// links/images into repo browser URLs. Headings carry GitHub's anchors under
// a user-content- prefix, and links to them are rewritten to match.
// documentID keys the render cache, so it must identify everything opts
// depend on (the file's path, for relative links).
func RenderRepository(documentID, body string, opts RepositoryOptions) (string, error) {
	// Fenced code is highlighted as in comments; the repository sanitizer allowlists the token classes.
	return render(repositoryMD, "repository:"+documentID, body, repositorySanitizer, false, &opts, true)
}

func render(renderer goldmark.Markdown, cacheID, body string, policy *bluemonday.Policy, stripImages bool, opts *RepositoryOptions, useCache bool) (string, error) {
	if body == "" {
		return "", nil
	}
	key := keyFor(cacheID, body)
	if useCache {
		if v, ok := htmlCache.Get(key); ok {
			return v, nil
		}
	}
	var buf bytes.Buffer
	if err := renderer.Convert([]byte(body), &buf); err != nil {
		return "", err
	}
	raw := buf.String()
	raw = highlightCommentCodeBlocks(raw)
	if opts != nil {
		raw = rewriteRepositoryURLs(raw, *opts)
	}
	if strings.Contains(raw, "id=") {
		raw = dropUnprefixedIDs(raw)
	}
	// Pre-sanitize image strip: bluemonday's UGCPolicy permits <img>; we
	// don't want it. Strip the tag before sanitization (the policy then
	// never sees an <img> to consider).
	if stripImages {
		raw = imgTagRe.ReplaceAllString(raw, "")
	}
	out := policy.Sanitize(raw)
	if useCache {
		htmlCache.Add(key, out)
	}
	return out, nil
}

func highlightCommentCodeBlocks(in string) string {
	nodes, err := parseFragment(in)
	if err != nil {
		return in
	}
	for i, node := range nodes {
		nodes[i] = highlightCodeBlockNode(node)
	}
	var out bytes.Buffer
	for _, node := range nodes {
		if err := xhtml.Render(&out, node); err != nil {
			return in
		}
	}
	return out.String()
}

func highlightCodeBlockNode(n *xhtml.Node) *xhtml.Node {
	if highlighted := renderHighlightedPre(n); highlighted != nil {
		return highlighted
	}
	for child := n.FirstChild; child != nil; {
		next := child.NextSibling
		replacement := highlightCodeBlockNode(child)
		if replacement != child {
			if replacement.Parent != nil {
				replacement.Parent.RemoveChild(replacement)
			}
			n.InsertBefore(replacement, child)
			n.RemoveChild(child)
		}
		child = next
	}
	return n
}

func renderHighlightedPre(n *xhtml.Node) *xhtml.Node {
	if n.Type != xhtml.ElementNode || n.Data != "pre" {
		return nil
	}
	code := firstElementChild(n, "code")
	if code == nil {
		return nil
	}
	lang := codeLanguage(code)
	if tsLang := treesitter.LangID(lang); treesitter.Supports(tsLang) {
		if inner, err := treesitter.Highlight(tsLang, []byte(nodeText(code)), treesitter.Options{}); err == nil {
			// The engine returns bare inline <span class="ts-*"> with no
			// wrapper. Re-wrap in <pre class="chroma"><code> so the existing
			// dark code-block styling (pre.chroma) applies and the ts-*
			// foreground colors layer on top, matching the blob view.
			if node := firstElementNode(`<pre class="chroma"><code>` + inner + `</code></pre>`); node != nil {
				return node
			}
		}
		// On engine error (or nil node), fall through to the Chroma path below.
	}
	lexer := lexers.Get(lang)
	if lexer == nil {
		lexer = lexers.Fallback
	}
	lexer = chroma.Coalesce(lexer)
	iterator, err := lexer.Tokenise(nil, nodeText(code))
	if err != nil {
		return nil
	}
	var buf bytes.Buffer
	if err := commentChromaFormatter.Format(&buf, commentChromaStyle, iterator); err != nil {
		return nil
	}
	return firstElementNode(buf.String())
}

func firstElementChild(n *xhtml.Node, name string) *xhtml.Node {
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == xhtml.ElementNode && child.Data == name {
			return child
		}
	}
	return nil
}

func codeLanguage(code *xhtml.Node) string {
	for _, attr := range code.Attr {
		if attr.Key != "class" {
			continue
		}
		for _, class := range strings.Fields(attr.Val) {
			if lang, ok := strings.CutPrefix(class, "language-"); ok {
				return lang
			}
			if lang, ok := strings.CutPrefix(class, "lang-"); ok {
				return lang
			}
		}
	}
	return ""
}

func nodeText(n *xhtml.Node) string {
	var out strings.Builder
	var walk func(*xhtml.Node)
	walk = func(cur *xhtml.Node) {
		if cur.Type == xhtml.TextNode {
			out.WriteString(cur.Data)
		}
		for child := cur.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(n)
	return out.String()
}

// parseFragment parses rendered markdown as the children of a <body>. A nil
// context fails on some elements (a task list's <input> checkbox), and the
// callers fall back to their unprocessed input, so a document with one task
// item lost its code highlighting and relative link rewriting.
func parseFragment(fragment string) ([]*xhtml.Node, error) {
	return xhtml.ParseFragment(strings.NewReader(fragment), &xhtml.Node{
		Type:     xhtml.ElementNode,
		Data:     "body",
		DataAtom: atom.Body,
	})
}

func firstElementNode(fragment string) *xhtml.Node {
	nodes, err := parseFragment(fragment)
	if err != nil {
		return nil
	}
	for _, node := range nodes {
		if node.Type == xhtml.ElementNode {
			return node
		}
	}
	return nil
}

func rewriteRepositoryURLs(in string, opts RepositoryOptions) string {
	nodes, err := parseFragment(in)
	if err != nil {
		return in
	}
	stampHeadingIDs(nodes)
	var seenImage bool
	for _, node := range nodes {
		rewriteNodeURLs(node, opts, &seenImage)
	}
	var out bytes.Buffer
	for _, node := range nodes {
		if err := xhtml.Render(&out, node); err != nil {
			return in
		}
	}
	return out.String()
}

// rewriteNodeURLs resolves n's links and images and sets how its images
// load; seenImage records whether the document's first image has passed.
func rewriteNodeURLs(n *xhtml.Node, opts RepositoryOptions, seenImage *bool) {
	if n.Type == xhtml.ElementNode {
		sanitizeRepositoryHTMLAttrs(n)
		switch n.Data {
		case "a":
			for i, attr := range n.Attr {
				if strings.EqualFold(attr.Key, "href") {
					n.Attr[i].Val = prefixHeadingFragment(attr.Val)
				}
			}
			rewriteAttr(n, "href", opts.ResolveLink)
		case "img":
			imageLoading(n, !*seenImage, opts.ImageSize)
			*seenImage = true
			rewriteAttr(n, "src", opts.ResolveImage)
		case "source":
			rewriteSrcsetAttr(n, opts.ResolveImage)
		}
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		rewriteNodeURLs(child, opts, seenImage)
	}
}

func sanitizeRepositoryHTMLAttrs(n *xhtml.Node) {
	dst := n.Attr[:0]
	for _, attr := range n.Attr {
		switch strings.ToLower(attr.Key) {
		case "style":
			if style := sanitizeRepositoryStyle(attr.Val); style != "" {
				attr.Val = style
				dst = append(dst, attr)
			}
		case "align":
			v := strings.ToLower(strings.TrimSpace(attr.Val))
			if htmlAlignRe.MatchString(v) {
				attr.Val = v
				dst = append(dst, attr)
			}
		default:
			dst = append(dst, attr)
		}
	}
	n.Attr = dst
}

func sanitizeRepositoryStyle(style string) string {
	var out []string
	for _, decl := range strings.Split(style, ";") {
		parts := strings.SplitN(decl, ":", 2)
		if len(parts) != 2 {
			continue
		}
		prop := strings.ToLower(strings.TrimSpace(parts[0]))
		value := strings.ToLower(strings.TrimSpace(parts[1]))
		switch prop {
		case "text-align":
			if htmlAlignRe.MatchString(value) {
				out = append(out, "text-align: "+value)
			}
		case "width", "max-width":
			if safeCSSLength(value) {
				out = append(out, prop+": "+value)
			}
		}
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "; ") + ";"
}

func safeCSSLength(value string) bool {
	if strings.HasSuffix(value, "%") {
		num := strings.TrimSpace(strings.TrimSuffix(value, "%"))
		return cssNumber(num)
	}
	if strings.HasSuffix(value, "px") {
		num := strings.TrimSpace(strings.TrimSuffix(value, "px"))
		return cssNumber(num)
	}
	return false
}

func cssNumber(value string) bool {
	if value == "" {
		return false
	}
	dot := false
	digit := false
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r == '.' && !dot:
			dot = true
		default:
			return false
		}
	}
	return digit
}

func rewriteAttr(n *xhtml.Node, name string, resolve func(string) string) {
	if resolve == nil {
		return
	}
	for i, attr := range n.Attr {
		if !strings.EqualFold(attr.Key, name) {
			continue
		}
		next := strings.TrimSpace(resolve(attr.Val))
		if next == "" {
			return
		}
		if !safeResolvedURL(next) {
			return
		}
		n.Attr[i].Val = next
		return
	}
}

func rewriteSrcsetAttr(n *xhtml.Node, resolve func(string) string) {
	if resolve == nil {
		return
	}
	dst := n.Attr[:0]
	for _, attr := range n.Attr {
		if !strings.EqualFold(attr.Key, "srcset") {
			dst = append(dst, attr)
			continue
		}
		if next := rewriteSrcset(attr.Val, resolve); next != "" {
			attr.Val = next
			dst = append(dst, attr)
		}
	}
	n.Attr = dst
}

func rewriteSrcset(srcset string, resolve func(string) string) string {
	var out []string
	for _, rawCandidate := range strings.Split(srcset, ",") {
		fields := strings.Fields(strings.TrimSpace(rawCandidate))
		if len(fields) == 0 {
			continue
		}
		next := strings.TrimSpace(resolve(fields[0]))
		if next == "" || !safeResolvedURL(next) {
			continue
		}
		candidate := []string{next}
		ok := true
		for _, descriptor := range fields[1:] {
			if !srcsetDescriptorRe.MatchString(descriptor) {
				ok = false
				break
			}
			candidate = append(candidate, descriptor)
		}
		if ok {
			out = append(out, strings.Join(candidate, " "))
		}
	}
	return strings.Join(out, ", ")
}

func safeResolvedURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	return scheme == "" || scheme == "http" || scheme == "https"
}
