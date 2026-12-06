package render

import (
	"fmt"
	"strings"
)

// Safe returns s with every terminal control character written as a
// visible escape: C0 controls other than tab and newline (\x1b for ESC,
// \r for a carriage return), DEL (\x7f) and the C1 controls U+0080 to
// U+009F (\u009b). Review titles, comment bodies, stack descriptions and
// the names in them come from other users through the server, and a
// terminal acts on these characters: an ESC or a C1 CSI starts a sequence
// that moves the cursor, recolors or hides text, or sets the window title
// (OSC), and a carriage return writes over what came before. gs prints
// such text through Safe; what it stores and sends is left as it is.
func Safe(s string) string {
	if !strings.ContainsFunc(s, unsafeRune) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		switch {
		case r == '\t' || r == '\n':
			b.WriteRune(r)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r >= 0x80 && r <= 0x9f, bidiControl(r):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// SafeLine is Safe for text printed on one line (a title, a commit
// subject, a name): a newline is escaped too (\n), so a title cannot add a
// row of its own to a stack or list view.
func SafeLine(s string) string {
	s = Safe(s)
	if !strings.Contains(s, "\n") {
		return s
	}
	return strings.ReplaceAll(s, "\n", `\n`)
}

// unsafeRune reports whether r is a control character Safe escapes.
func unsafeRune(r rune) bool {
	return (r < 0x20 && r != '\t' && r != '\n') || r == 0x7f || (r >= 0x80 && r <= 0x9f) || bidiControl(r)
}

// bidiControl reports whether r is a text-direction control (embeddings,
// overrides and isolates), which reorders what a terminal shows after it.
func bidiControl(r rune) bool {
	return (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069)
}
