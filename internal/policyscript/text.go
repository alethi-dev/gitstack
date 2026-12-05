package policyscript

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// MaxTextRunes caps, in runes, each message, reason, name and error a
// script's result carries. Anyone who can push a review writes the
// review's own policy.star, and its words reach the review page, every API
// response about the review and the terminal of whoever runs gs stack.
const MaxTextRunes = 300

// MaxRequirements caps the requirements one run of review(r) returns,
// nested ones counted; a result over it is the script's error.
const MaxRequirements = 1000

// Text is s fit to show on one line on any surface: invalid UTF-8, the
// terminal controls (C0, DEL, C1) and the bidi controls that reorder text
// on screen become U+FFFD, line breaks and tabs become spaces, and past
// MaxTextRunes it ends in an ellipsis.
func Text(s string) string {
	if utf8.ValidString(s) && !strings.ContainsFunc(s, unsafeTextRune) && utf8.RuneCountInString(s) <= MaxTextRunes {
		return s
	}
	rs := []rune(strings.ToValidUTF8(s, "�"))
	for i, r := range rs {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			rs[i] = ' '
		case unsafeTextRune(r):
			rs[i] = '�'
		}
	}
	if len(rs) > MaxTextRunes {
		rs = append(rs[:MaxTextRunes-1], '…')
	}
	return string(rs)
}

// unsafeTextRune reports whether Text replaces r.
func unsafeTextRune(r rune) bool {
	switch {
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
		return true
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		// Embeddings, overrides and isolates.
		return true
	}
	return false
}

// tidy is o with Text applied to every word of its result and error, and a
// result over MaxRequirements turned into the script's error. Every
// outcome passes through it, whichever evaluator made it, before it is
// memoized or judged.
func tidy(o Outcome) Outcome {
	o.Err = tidyErr(o.Err)
	if n := countRequirements(o.Result.Requirements); n > MaxRequirements {
		return Outcome{
			Result: Result{Prints: o.Result.Prints},
			Err:    &Error{Msg: fmt.Sprintf("review(r) returned %d requirements, over the limit of %d", n, MaxRequirements)},
		}
	}
	tidyRequirements(o.Result.Requirements)
	return o
}

// tidyErr is err with Text applied to an *Error's place and message.
func tidyErr(err error) error {
	e, ok := err.(*Error)
	if !ok || e == nil {
		return err
	}
	c := *e
	c.Pos, c.Msg = Text(e.Pos), Text(e.Msg)
	return &c
}

func tidyRequirements(rs []Requirement) {
	for i := range rs {
		r := &rs[i]
		r.Reason, r.Name, r.Message = Text(r.Reason), Text(r.Name), Text(r.Message)
		for j := range r.By {
			g := &r.By[j]
			g.Name = Text(g.Name)
			for k, h := range g.Handles {
				g.Handles[k] = Text(h)
			}
		}
		tidyRequirements(r.Children)
	}
}

func countRequirements(rs []Requirement) int {
	n := len(rs)
	for _, r := range rs {
		n += countRequirements(r.Children)
	}
	return n
}
