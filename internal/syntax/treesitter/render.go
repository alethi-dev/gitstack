package treesitter

import (
	"fmt"
	"html"
	"strconv"
	"strings"
)

// Highlight renders src for langID to HTML: it parses src with the bundled
// grammar, resolves overlapping captures into ordered non-overlapping spans,
// and emits classified HTML. With opts.LineNumbers it wraps the result in a
// Chroma-compatible lntable gutter so blob views look identical to
// Chroma-rendered blobs. It returns an error if langID is not Supported;
// callers route via Supports first.
func Highlight(langID string, src []byte, opts Options) (string, error) {
	b, ok := registry[langID]
	if !ok {
		return "", fmt.Errorf("treesitter: unsupported language %q", langID)
	}
	raw, err := captures(langID, src, b.query)
	if err != nil {
		return "", err
	}
	raw = inject(raw, src)
	spans := resolve(raw, len(src))
	body := renderSpans(src, spans)
	if !opts.LineNumbers {
		return body, nil
	}
	return wrapLineTable(body, opts.LineAnchorPrefix), nil
}

// span is a resolved, non-overlapping classified region of the source bytes.
type span struct {
	start   uint32
	end     uint32
	capture string
}

// resolve flattens overlapping captures into an ordered, non-overlapping list.
// tree-sitter highlight semantics: the smallest (most specific) capture that
// covers a byte wins; ties break by query precedence (earlier cursor order).
// Each byte is assigned to its narrowest covering capture, then runs of equal
// ownership are coalesced into spans.
func resolve(raw []rawCapture, n int) []span {
	if len(raw) == 0 || n == 0 {
		return nil
	}
	owner := make([]int, n)
	for i := range owner {
		owner[i] = -1
	}
	for ri, r := range raw {
		width := r.end - r.start
		for b := r.start; b < r.end && int(b) < n; b++ {
			cur := owner[b]
			if cur == -1 {
				owner[b] = ri
				continue
			}
			cw := raw[cur].end - raw[cur].start
			if width < cw || (width == cw && r.order < raw[cur].order) {
				owner[b] = ri
			}
		}
	}
	var spans []span
	i := 0
	for i < n {
		o := owner[i]
		if o == -1 {
			i++
			continue
		}
		j := i + 1
		for j < n && owner[j] == o {
			j++
		}
		spans = append(spans, span{start: uint32(i), end: uint32(j), capture: raw[o].capture})
		i = j
	}
	return spans
}

// renderSpans emits HTML-escaped source with each classified span wrapped in a
// <span class="ts-*">. Captures with no theme class (classForCapture == "")
// are emitted as escaped text so they inherit the default foreground.
//
// A classified span whose text spans multiple lines is wrapped per line-segment
// (Chroma's approach): the token span is re-opened on each line and the '\n'
// separators are emitted OUTSIDE the spans, so no emitted <span class="ts-*">
// ever contains a raw '\n'. wrapLineTable then splits the body on '\n' without
// cutting through an open token span, keeping every line cell balanced.
func renderSpans(src []byte, spans []span) string {
	var b strings.Builder
	pos := 0
	for _, s := range spans {
		if int(s.start) > pos {
			b.WriteString(html.EscapeString(string(src[pos:s.start])))
		}
		// html.EscapeString does not alter '\n', so splitting the escaped text
		// on '\n' is equivalent to splitting raw bytes then escaping.
		text := html.EscapeString(string(src[s.start:s.end]))
		if class := classForCapture(s.capture); class == "" {
			// No span to mis-nest; raw escaped text may contain '\n' safely.
			b.WriteString(text)
		} else {
			writeClassifiedSpan(&b, class, text)
		}
		pos = int(s.end)
	}
	if pos < len(src) {
		b.WriteString(html.EscapeString(string(src[pos:])))
	}
	return b.String()
}

// writeClassifiedSpan wraps escaped text in <span class="…">, breaking it at
// '\n' boundaries so each line-segment gets its own span and the newlines are
// written between (outside) the spans. Empty segments (from leading/trailing or
// adjacent newlines) emit only the separator, never an empty span.
func writeClassifiedSpan(b *strings.Builder, class, text string) {
	for i, seg := range strings.Split(text, "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		if seg == "" {
			continue
		}
		b.WriteString(`<span class="`)
		b.WriteString(class)
		b.WriteString(`">`)
		b.WriteString(seg)
		b.WriteString(`</span>`)
	}
}

// wrapLineTable wraps highlighted body HTML in Chroma's lntable structure so
// the blob view (which dumps ContentHTML raw) is visually identical to a
// Chroma-rendered blob. The markup mirrors chroma's html formatter configured
// with WithLineNumbers + LineNumbersInTable + WithLinkableLineNumbers:
//
//	<div class="chroma">
//	<table class="lntable"><tr><td class="lntd">
//	<pre class="chroma"><span class="lnt" id="L1"><a class="lnlinks" href="#L1">1</a>
//	</span>...</pre></td>
//	<td class="lntd">
//	<pre class="chroma"><code><span class="line"><span class="cl">...code...
//	</span></span>...</code></pre></td></tr></table>
//	</div>
//
// body is split on '\n'; a trailing newline (the common case) yields no extra
// empty line, matching Chroma.
func wrapLineTable(body, prefix string) string {
	if prefix == "" {
		prefix = "L"
	}
	lines := strings.Split(body, "\n")
	// A trailing newline produces a final empty element from Split; drop it so
	// the line count matches Chroma (which does not emit a phantom last line).
	if len(lines) > 1 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	var b strings.Builder
	b.WriteString(`<div class="chroma">` + "\n")
	b.WriteString(`<table class="lntable"><tr><td class="lntd">` + "\n")

	// Gutter: line numbers.
	b.WriteString(`<pre class="chroma">`)
	for i := range lines {
		n := strconv.Itoa(i + 1)
		anchor := prefix + n
		b.WriteString(`<span class="lnt" id="`)
		b.WriteString(anchor)
		b.WriteString(`"><a class="lnlinks" href="#`)
		b.WriteString(anchor)
		b.WriteString(`">`)
		b.WriteString(n)
		b.WriteString("</a>\n</span>")
	}
	b.WriteString(`</pre></td>` + "\n")

	// Code column.
	b.WriteString(`<td class="lntd">` + "\n")
	b.WriteString(`<pre class="chroma"><code>`)
	for _, line := range lines {
		b.WriteString(`<span class="line"><span class="cl">`)
		b.WriteString(line)
		b.WriteString("\n</span></span>")
	}
	b.WriteString(`</code></pre></td></tr></table>` + "\n")
	b.WriteString("</div>\n")
	return b.String()
}
