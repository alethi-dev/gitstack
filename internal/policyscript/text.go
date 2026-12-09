package policyscript

import (
	"bytes"
	"fmt"
	"strconv"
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

// Bounds on what a script can make a process hold. The child process
// checks a result against them before it encodes it, so the server never
// decodes more than they allow: a result of many small strings costs far
// more decoded than encoded.
const (
	// MaxScriptBytes caps policy.star itself; a bigger file is a compile
	// error, and the server never sends it to a child.
	MaxScriptBytes = 256 << 10
	// MaxGroupHandles caps one group()'s handles.
	MaxGroupHandles = 1000
	// MaxResultHandles caps the group handles of one result, every
	// requirement's groups counted.
	MaxResultHandles = 10_000
	// MaxResultTextBytes caps the bytes of one result's words: messages,
	// paths, details, reasons, names, builders, labels and handles
	// together.
	MaxResultTextBytes = 256 << 10
)

// scriptTooLarge is the compile error of a script over MaxScriptBytes.
// It names no size: a server reads a file far over the cap cut short.
func scriptTooLarge() *Error {
	return &Error{Msg: fmt.Sprintf("the file is over the limit of %d KiB", MaxScriptBytes>>10)}
}

// bound is the script's error when a result of fn ("review(r)") with reqs
// and pending is over the result limits, nil when it is within them.
// pending is bounded as requirements are: a readable check is one the
// script asked for.
func bound(fn string, reqs []Requirement, pending []string, groups []Group) *Error {
	var n, handles, text int
	for _, p := range pending {
		text += len(p)
	}
	for _, g := range groups {
		text += len(g.Name)
		handles += len(g.Handles)
		for _, h := range g.Handles {
			text += len(h)
		}
	}
	var walk func([]Requirement)
	walk = func(rs []Requirement) {
		for _, r := range rs {
			n++
			text += len(r.Reason) + len(r.Name) + len(r.Message) + len(r.Path) + len(r.Detail) +
				len(r.Builder) + len(r.Per) + len(r.OnFail)
			for _, l := range r.Labels {
				text += len(l)
			}
			for _, g := range r.By {
				text += len(g.Name)
				handles += len(g.Handles)
				for _, h := range g.Handles {
					text += len(h)
				}
			}
			walk(r.Children)
		}
	}
	walk(reqs)
	switch {
	case n > MaxRequirements:
		return &Error{Msg: fmt.Sprintf("%s returned %d requirements, over the limit of %d", fn, n, MaxRequirements)}
	case len(pending) > MaxRequirements:
		return &Error{Msg: fmt.Sprintf("%s read %d unfinished checks, over the limit of %d", fn, len(pending), MaxRequirements)}
	case handles > MaxResultHandles:
		return &Error{Msg: fmt.Sprintf("%s returned %d group handles, over the limit of %d", fn, handles, MaxResultHandles)}
	case text > MaxResultTextBytes:
		return &Error{Msg: fmt.Sprintf("%s returned %d KiB of text, over the limit of %d KiB", fn, text>>10, MaxResultTextBytes>>10)}
	}
	return nil
}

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
// result of fn over the limits (bound) turned into the script's error. Every
// outcome passes through it, whichever evaluator made it, before it is
// memoized or judged; src is the script, for the error's Line.
func tidy(o Outcome, src []byte, fn string) Outcome {
	o.Err = tidyErr(o.Err, src)
	if e := bound(fn, o.Result.Requirements, o.Result.Pending, o.Result.Groups); e != nil {
		return Outcome{Result: Result{Prints: o.Result.Prints}, Err: e}
	}
	tidyRequirements(o.Result.Requirements)
	for i, p := range o.Result.Pending {
		o.Result.Pending[i] = Text(p)
	}
	return o
}

// tidyErr is err with Text applied to an *Error's place and message, and
// its Line read from src.
func tidyErr(err error, src []byte) error {
	e, ok := err.(*Error)
	if !ok || e == nil {
		return err
	}
	c := *e
	c.Pos, c.Msg = Text(e.Pos), Text(e.Msg)
	if line, _, ok := e.Place(); ok {
		c.Line = Text(sourceLine(src, line))
	}
	return &c
}

// Place is the line and column Pos names, from 1; ok is false when the
// error has no place in the file.
func (e *Error) Place() (line, col int, ok bool) {
	l, c, found := strings.Cut(e.Pos, ":")
	if !found {
		return 0, 0, false
	}
	line, err1 := strconv.Atoi(l)
	col, err2 := strconv.Atoi(c)
	if err1 != nil || err2 != nil || line < 1 {
		return 0, 0, false
	}
	return line, col, true
}

// sourceLine is line n of src, from 1, without its line break; "" past
// the end.
func sourceLine(src []byte, n int) string {
	for i := 1; len(src) > 0; i++ {
		l, rest, _ := bytes.Cut(src, []byte("\n"))
		if i == n {
			return strings.TrimRight(string(l), "\r")
		}
		src = rest
	}
	return ""
}

func tidyRequirements(rs []Requirement) {
	for i := range rs {
		r := &rs[i]
		r.Reason, r.Name, r.Message = Text(r.Reason), Text(r.Name), Text(r.Message)
		r.Path, r.Detail = Text(r.Path), Text(r.Detail)
		r.Builder = Text(r.Builder)
		for j, l := range r.Labels {
			r.Labels[j] = Text(l)
		}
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
