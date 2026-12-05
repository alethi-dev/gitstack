package licenseinfo

import (
	"regexp"
	"strings"
)

// BlockKind says how a paragraph of license text reads.
type BlockKind int

const (
	// Paragraph is running text: its lines joined with spaces.
	Paragraph BlockKind = iota
	// Centered is a paragraph whose every line is indented 8 or more
	// spaces (a title block), kept line by line.
	Centered
	// Caption is an all-caps line such as TERMS AND CONDITIONS.
	Caption
	// Section is a numbered heading ("1. Definitions."); the paragraph
	// text after it, if any, is a Paragraph block of its own.
	Section
)

// Block is one paragraph of reflowed license text. Text is plain (not
// HTML); the page escapes it.
type Block struct {
	Kind BlockKind
	// Text is a Paragraph's, Caption's or Section's text.
	Text string
	// Lines are a Centered block's lines, trimmed.
	Lines []string
	// Title marks the document's first centered line, which reads as the
	// license's heading. Only set on a Centered block, for Lines[0].
	Title bool
}

var (
	allCaps  = regexp.MustCompile(`^[A-Z ,]+$`)
	numbered = regexp.MustCompile(`^(\d+)\. ([^.]+\.)(.*)$`)
)

const (
	minIndent  = 8  // a centered line's least indentation
	captionMin = 12 // an all-caps paragraph longer than this is a caption
	titleMax   = 70 // a numbered section title shorter than this is a heading
)

// Reflow splits plain license text into paragraphs on blank lines and
// decides how each reads (BlockKind), so hard-wrapped text can wrap to
// the page's width.
func Reflow(text string) []Block {
	text = strings.ReplaceAll(text, "\r", "")
	var out []Block
	var para []string
	titled := false
	flush := func() {
		if len(para) == 0 {
			return
		}
		lines := para
		para = nil
		if allIndented(lines) {
			b := Block{Kind: Centered, Lines: make([]string, len(lines))}
			for i, l := range lines {
				b.Lines[i] = strings.TrimSpace(l)
			}
			if !titled {
				b.Title, titled = true, true
			}
			out = append(out, b)
			return
		}
		trimmed := make([]string, len(lines))
		for i, l := range lines {
			trimmed[i] = strings.TrimSpace(l)
		}
		joined := strings.Join(trimmed, " ")
		if len(joined) > captionMin && allCaps.MatchString(joined) {
			out = append(out, Block{Kind: Caption, Text: joined})
			return
		}
		if m := numbered.FindStringSubmatch(joined); m != nil && len(m[2]) < titleMax {
			out = append(out, Block{Kind: Section, Text: m[1] + ". " + m[2]})
			if rest := strings.TrimSpace(m[3]); rest != "" {
				out = append(out, Block{Kind: Paragraph, Text: rest})
			}
			return
		}
		out = append(out, Block{Kind: Paragraph, Text: joined})
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, " \t")
		if line == "" {
			flush()
			continue
		}
		para = append(para, line)
	}
	flush()
	return out
}

// allIndented reports whether every line starts with at least minIndent
// whitespace characters.
func allIndented(lines []string) bool {
	for _, l := range lines {
		n := len(l) - len(strings.TrimLeft(l, " \t"))
		if n < minIndent {
			return false
		}
	}
	return true
}
