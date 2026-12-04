package codesearch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrBadPattern is returned for a pattern that is empty, too long, not
// valid UTF-8, holds a newline or NUL, is not a valid (or is too complex a)
// regular expression, or is a regular expression that matches empty text.
var ErrBadPattern = errors.New("codesearch: invalid pattern")

const (
	// MaxPatternBytes caps a search pattern.
	MaxPatternBytes = 256
	// maxRegexInsts caps a compiled regular expression's program size.
	// RE2 matching is linear in the input but proportional to the
	// program too (roughly 6ns per instruction per byte in the worst
	// case), so this bounds per-byte cost, e.g. for counted repetition.
	maxRegexInsts = 1000
	// regexChunk is how much content one regexp call scans before the
	// search deadline is checked again, so the worst case overruns the
	// deadline by about 100ms. Chunks end at a newline.
	regexChunk = 16 << 10
	// maxRegexMatchesPerChunk bounds one chunk's FindAllIndex.
	maxRegexMatchesPerChunk = 4096
	// maxRangesPerLine bounds the highlighted ranges kept per line.
	maxRangesPerLine = 16
	// MaxLineText caps a returned line's text, in bytes.
	MaxLineText = 300
)

// matcher finds a pattern's matches in file content with linear-time
// algorithms only: bytes.Index for literals, RE2 (Go regexp) otherwise.
type matcher struct {
	// lit is the literal to find (lowercased when fold is set).
	lit  []byte
	fold bool
	re   *regexp.Regexp
	word bool
}

func badPattern(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrBadPattern, fmt.Sprintf(format, args...))
}

func compileMatcher(pattern string, caseSensitive, wholeWord, isRegex bool) (*matcher, error) {
	switch {
	case pattern == "":
		return nil, badPattern("empty")
	case len(pattern) > MaxPatternBytes:
		return nil, badPattern("longer than %d bytes", MaxPatternBytes)
	case !utf8.ValidString(pattern):
		return nil, badPattern("not valid UTF-8")
	case strings.ContainsAny(pattern, "\n\r\x00"):
		return nil, badPattern("holds a line break or NUL")
	}
	m := &matcher{word: wholeWord}
	if !isRegex {
		switch {
		case caseSensitive:
			m.lit = []byte(pattern)
			return m, nil
		case isASCII(pattern):
			m.lit, m.fold = []byte(asciiLower(pattern)), true
			return m, nil
		}
		// Unicode case folding can change byte lengths, so a folded
		// non-ASCII literal goes through RE2 to keep offsets exact.
		pattern = regexp.QuoteMeta(pattern)
	}
	src := "(?m)" + pattern
	if !caseSensitive {
		src = "(?i)" + src
	}
	parsed, err := syntax.Parse(src, syntax.Perl)
	if err != nil {
		return nil, badPattern("%v", err)
	}
	prog, err := syntax.Compile(parsed.Simplify())
	if err != nil {
		return nil, badPattern("%v", err)
	}
	if len(prog.Inst) > maxRegexInsts {
		return nil, badPattern("regular expression too complex")
	}
	re, err := regexp.Compile(src)
	if err != nil {
		return nil, badPattern("%v", err)
	}
	if re.MatchString("") {
		return nil, badPattern("regular expression matches empty text")
	}
	m.re = re
	return m, nil
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func asciiLower(s string) string {
	return string(asciiLowerBytes(nil, []byte(s)))
}

// asciiLowerBytes lowercases ASCII letters of src into dst (reused when it
// has room), leaving every other byte as is, so offsets are unchanged.
func asciiLowerBytes(dst, src []byte) []byte {
	if cap(dst) < len(src) {
		dst = make([]byte, len(src))
	}
	dst = dst[:len(src)]
	for i, c := range src {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		dst[i] = c
	}
	return dst
}

// isWordRune reports whether r is an identifier character: a letter, a
// number, or an underscore.
func isWordRune(r rune) bool {
	if r < utf8.RuneSelf {
		return r == '_' || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') || ('0' <= r && r <= '9')
	}
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

// atWordBoundary reports whether b[s:e] is not glued to a word character on
// either side.
func atWordBoundary(b []byte, s, e int) bool {
	if s > 0 {
		if r, _ := utf8.DecodeLastRune(b[:s]); isWordRune(r) {
			return false
		}
	}
	if e < len(b) {
		if r, _ := utf8.DecodeRune(b[e:]); isWordRune(r) {
			return false
		}
	}
	return true
}

// scan calls fn with each match's [s, e) byte range in content, in order,
// until fn returns false. A regex scan checks ctx between chunks and stops
// once it is done.
func (m *matcher) scan(ctx context.Context, content []byte, fn func(s, e int) bool) {
	if m.re != nil {
		m.scanRegex(ctx, content, fn)
		return
	}
	hay := content
	if m.fold {
		hay = asciiLowerBytes(nil, content)
	}
	for pos := 0; pos < len(hay); {
		i := bytes.Index(hay[pos:], m.lit)
		if i < 0 {
			return
		}
		s := pos + i
		e := s + len(m.lit)
		if m.word && !atWordBoundary(content, s, e) {
			_, size := utf8.DecodeRune(content[s:])
			pos = s + size
			continue
		}
		if !fn(s, e) {
			return
		}
		pos = e
	}
}

func (m *matcher) scanRegex(ctx context.Context, content []byte, fn func(s, e int) bool) {
	for base := 0; base < len(content); {
		if ctx.Err() != nil {
			return
		}
		end := len(content)
		if end-base > regexChunk {
			end = base + regexChunk
			if nl := bytes.LastIndexByte(content[base:end], '\n'); nl >= 0 {
				end = base + nl + 1
			}
		}
		chunk := content[base:end]
		for _, loc := range m.re.FindAllIndex(chunk, maxRegexMatchesPerChunk) {
			s, e := base+loc[0], base+loc[1]
			if m.word && !atWordBoundary(content, s, e) {
				continue
			}
			if !fn(s, e) {
				return
			}
		}
		base = end
	}
}

// LineMatch is one matching line.
type LineMatch struct {
	// Line is the 1-based line number.
	Line int `json:"line"`
	// Text is the line, or a window of at most MaxLineText bytes of it,
	// with any invalid UTF-8 byte replaced by "?" (so byte offsets hold)
	// and a trailing CR dropped.
	Text string `json:"text"`
	// Offset is where Text starts in the full line, in bytes; nonzero
	// only when a long line was windowed around its first match.
	Offset int `json:"offset,omitempty"`
	// Ranges are the matches' [start, end) byte offsets into Text.
	Ranges [][2]int `json:"ranges"`
	// Tokens, when a caller fills them (the code browser's references),
	// split Text into syntax-highlighted runs: [class, text] pairs whose
	// texts concatenate to Text; "" is unhighlighted.
	Tokens [][2]string `json:"tokens,omitempty"`
}

// rawLine is a matching line before rendering: its bounds in the content
// and its match ranges as absolute content offsets.
type rawLine struct {
	no         int
	start, end int
	ranges     [][2]int
}

// collectLines finds m's matches in content grouped by line, stopping after
// maxLines lines (truncated reports that more exist).
func (m *matcher) collectLines(ctx context.Context, content []byte, maxLines int) (lines []LineMatch, truncated bool) {
	var raws []rawLine
	lineNo, lineStart := 1, 0
	lineEnd := lineEndFrom(content, 0)
	m.scan(ctx, content, func(s, e int) bool {
		for s > lineEnd {
			lineStart = lineEnd + 1
			lineNo++
			lineEnd = lineEndFrom(content, lineStart)
		}
		textEnd := lineEnd
		if textEnd > lineStart && content[textEnd-1] == '\r' {
			textEnd--
		}
		e = min(e, textEnd)
		if e <= s {
			return true // a match on the line break itself
		}
		if n := len(raws); n > 0 && raws[n-1].no == lineNo {
			if len(raws[n-1].ranges) < maxRangesPerLine {
				raws[n-1].ranges = append(raws[n-1].ranges, [2]int{s, e})
			}
			return true
		}
		if len(raws) == maxLines {
			truncated = true
			return false
		}
		raws = append(raws, rawLine{no: lineNo, start: lineStart, end: textEnd, ranges: [][2]int{{s, e}}})
		return true
	})
	lines = make([]LineMatch, len(raws))
	for i, r := range raws {
		lines[i] = renderLine(content, r)
	}
	return lines, truncated
}

func lineEndFrom(content []byte, from int) int {
	if i := bytes.IndexByte(content[from:], '\n'); i >= 0 {
		return from + i
	}
	return len(content)
}

// renderLine cuts a raw line down to at most MaxLineText bytes of valid
// UTF-8, windowed around the first match when the line is long, and makes
// its ranges relative to the text.
func renderLine(content []byte, r rawLine) LineMatch {
	line := content[r.start:r.end]
	ws, we := 0, len(line)
	if len(line) > MaxLineText {
		first := r.ranges[0]
		if first[1]-r.start > MaxLineText {
			ws = max(0, first[0]-r.start-MaxLineText/5)
			for ws > 0 && !utf8.RuneStart(line[ws]) {
				ws--
			}
		}
		we = min(len(line), ws+MaxLineText)
		for we < len(line) && we > ws && !utf8.RuneStart(line[we]) {
			we--
		}
	}
	out := LineMatch{Line: r.no, Text: sanitizeUTF8(line[ws:we]), Offset: ws}
	for _, rg := range r.ranges {
		s := max(rg[0]-r.start, ws) - ws
		e := min(rg[1]-r.start, we) - ws
		if e > s {
			out.Ranges = append(out.Ranges, [2]int{s, e})
		}
	}
	return out
}

// sanitizeUTF8 returns b as a string with each invalid byte replaced by
// "?", one byte for one, so offsets into b stay offsets into the result.
func sanitizeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	out := make([]byte, 0, len(b))
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r == utf8.RuneError && size == 1 {
			out = append(out, '?')
		} else {
			out = append(out, b[:size]...)
		}
		b = b[size:]
	}
	return string(out)
}

// Matcher finds one query's matches in a line of text, with the same
// linear-time matching a search uses. The navbar's code preview marks
// matches with it.
type Matcher struct {
	m *matcher
}

// CompileQuery compiles q's pattern and flags (its paths and caps are not
// used). It returns ErrBadPattern for a pattern a search would refuse.
func CompileQuery(q Query) (*Matcher, error) {
	m, err := compileMatcher(q.Pattern, q.CaseSensitive, q.WholeWord, q.Regex)
	if err != nil {
		return nil, err
	}
	return &Matcher{m: m}, nil
}

// LineRanges returns the [start, end) byte ranges of the matches in line,
// at most maxRangesPerLine of them.
func (mt *Matcher) LineRanges(line []byte) [][2]int {
	var out [][2]int
	mt.m.scan(context.Background(), line, func(s, e int) bool {
		out = append(out, [2]int{s, e})
		return len(out) < maxRangesPerLine
	})
	return out
}
