package markdown

import (
	"html"
	"strings"
)

// highlightTempl highlights a templ fence. Neither the tree-sitter grammars
// nor chroma know templ, so this is a small scanner of its own. A line that
// opens with "<" is markup: tag names, attribute names and quoted values
// get their classes, and a tag left open at the end of a line carries on
// into the next. Everything else, and every { expression } inside markup,
// scans as Go: keywords (templ among them), strings, numbers, comments,
// operators, and calls, including @Component calls. It emits the
// tree-sitter classes (ts-*) with no newline inside a span, the same shape
// as treesitter.Highlight, so the site's code colors and line handling
// apply unchanged.
func highlightTempl(src string) string {
	s := &templScanner{src: src}
	inTag := false
	for s.pos < len(s.src) {
		switch {
		case inTag:
			inTag = s.markupLine(true)
		default:
			s.run("", isBlank)
			if s.at("<") && !s.at("<-") {
				inTag = s.markupLine(false)
			} else {
				s.goLine()
			}
		}
		if s.at("\n") {
			s.take("", 1)
		}
	}
	return s.out.String()
}

type templScanner struct {
	src string
	pos int
	out strings.Builder
}

// templKeywords are Go's keywords plus templ's declaration keyword.
var templKeywords = map[string]bool{
	"break": true, "case": true, "chan": true, "const": true, "continue": true,
	"default": true, "defer": true, "else": true, "fallthrough": true, "for": true,
	"func": true, "go": true, "goto": true, "if": true, "import": true,
	"interface": true, "map": true, "package": true, "range": true, "return": true,
	"select": true, "struct": true, "switch": true, "type": true, "var": true,
	"templ": true,
}

var templConstants = map[string]bool{"true": true, "false": true, "nil": true, "iota": true}

func (s *templScanner) at(prefix string) bool {
	return strings.HasPrefix(s.src[s.pos:], prefix)
}

func (s *templScanner) eol() bool {
	return s.pos >= len(s.src) || s.src[s.pos] == '\n'
}

// emit writes text, wrapped in a span of class unless class is "", and
// splits the span at newlines so none holds one.
func (s *templScanner) emit(class, text string) {
	if text == "" {
		return
	}
	if class == "" {
		s.out.WriteString(html.EscapeString(text))
		return
	}
	for i, part := range strings.Split(text, "\n") {
		if i > 0 {
			s.out.WriteByte('\n')
		}
		if part != "" {
			s.out.WriteString(`<span class="` + class + `">` + html.EscapeString(part) + `</span>`)
		}
	}
}

// take emits the next n bytes as class.
func (s *templScanner) take(class string, n int) {
	n = min(n, len(s.src)-s.pos)
	s.emit(class, s.src[s.pos:s.pos+n])
	s.pos += n
}

// run emits the bytes from here on that match ok, up to the end of the
// line, as class.
func (s *templScanner) run(class string, ok func(byte) bool) {
	end := s.pos
	for end < len(s.src) && s.src[end] != '\n' && ok(s.src[end]) {
		end++
	}
	s.take(class, end-s.pos)
}

// upTo emits through the first close after the opening len(open) bytes, or
// to the end of the line when close is missing, as class.
func (s *templScanner) upTo(class string, open int, close string) {
	rest := s.src[s.pos+open:]
	line := strings.IndexByte(rest, '\n')
	if line < 0 {
		line = len(rest)
	}
	if i := strings.Index(rest[:line], close); i >= 0 {
		s.take(class, open+i+len(close))
		return
	}
	s.take(class, open+line)
}

// markupLine scans markup to the end of the line, starting inside an open
// tag when inTag. It reports whether a tag is still open at the end.
func (s *templScanner) markupLine(inTag bool) bool {
	for !s.eol() {
		if inTag {
			inTag = s.tagBody()
			continue
		}
		switch {
		case s.at("<!--"):
			s.upTo("ts-comment", 4, "-->")
		case s.at("<"):
			s.take("", 1)
			if s.at("/") || s.at("!") {
				s.take("", 1)
			}
			s.run("ts-tag", isTagName)
			inTag = true
		case s.at("{"):
			s.goExpr()
		default:
			s.run("", func(c byte) bool { return c != '<' && c != '{' })
		}
	}
	return inTag
}

// tagBody scans attributes up to the ">" that ends the tag or the end of
// the line, and reports whether the tag is still open.
func (s *templScanner) tagBody() bool {
	for !s.eol() {
		c := s.src[s.pos]
		switch {
		case c == '>':
			s.take("", 1)
			return false
		case s.at("/>"):
			s.take("", 2)
			return false
		case c == '"' || c == '\'':
			s.upTo("ts-string", 1, string(c))
		case c == '{':
			s.goExpr()
		case isBlank(c) || c == '=' || c == '/':
			s.take("", 1)
		default:
			s.run("ts-attribute", func(c byte) bool {
				return !isBlank(c) && !strings.ContainsRune(`=>/{"'`, rune(c))
			})
		}
	}
	return true
}

// goExpr scans a { Go expression } through its matching brace, or to the
// end of the line.
func (s *templScanner) goExpr() {
	depth := 0
	for !s.eol() {
		switch s.src[s.pos] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				s.take("", 1)
				return
			}
		}
		s.goToken()
	}
}

// goLine scans Go to the end of the line.
func (s *templScanner) goLine() {
	for !s.eol() {
		s.goToken()
	}
}

// goToken emits one Go token. Block comments and raw strings may run past
// the end of the line.
func (s *templScanner) goToken() {
	c := s.src[s.pos]
	switch {
	case isBlank(c):
		s.run("", isBlank)
	case s.at("//"):
		s.run("ts-comment", func(byte) bool { return true })
	case s.at("/*"):
		if i := strings.Index(s.src[s.pos+2:], "*/"); i >= 0 {
			s.take("ts-comment", i+4)
		} else {
			s.take("ts-comment", len(s.src)-s.pos)
		}
	case c == '`':
		if i := strings.IndexByte(s.src[s.pos+1:], '`'); i >= 0 {
			s.take("ts-string", i+2)
		} else {
			s.take("ts-string", len(s.src)-s.pos)
		}
	case c == '"' || c == '\'':
		end := s.pos + 1
		for end < len(s.src) && s.src[end] != '\n' && s.src[end] != c {
			if s.src[end] == '\\' {
				end++
			}
			end++
		}
		s.take("ts-string", min(end+1, len(s.src))-s.pos)
	case isDigit(c):
		s.run("ts-number", func(c byte) bool { return isIdent(c) || c == '.' })
	case c == '@' && s.pos+1 < len(s.src) && isIdentStart(s.src[s.pos+1]):
		end := s.pos + 1
		for end < len(s.src) && (isIdent(s.src[end]) || s.src[end] == '.') {
			end++
		}
		s.take("ts-function", end-s.pos)
	case isIdentStart(c):
		end := s.pos
		for end < len(s.src) && isIdent(s.src[end]) {
			end++
		}
		word := s.src[s.pos:end]
		next := strings.TrimLeft(s.src[end:], " \t")
		class := ""
		switch {
		case templKeywords[word]:
			class = "ts-keyword"
		case templConstants[word]:
			class = "ts-constant"
		case strings.HasPrefix(next, "("):
			class = "ts-function"
		}
		s.take(class, len(word))
	case strings.IndexByte("+-*/%&|^<>=!:", c) >= 0:
		s.run("ts-operator", func(c byte) bool { return strings.IndexByte("+-*/%&|^<>=!:", c) >= 0 })
	default:
		s.take("", 1)
	}
}

func isBlank(c byte) bool { return c == ' ' || c == '\t' || c == '\r' }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isIdentStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func isIdent(c byte) bool { return isIdentStart(c) || isDigit(c) }

func isTagName(c byte) bool { return isIdent(c) || c == '-' || c == ':' || c == '.' }
