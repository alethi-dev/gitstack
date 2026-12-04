package main

import (
	"io"
	"strings"
	"unicode/utf8"
)

// What gsadmin prints comes from the server: repo names, ref names, error
// text, feedback, audit arguments. A terminal acts on control characters
// (an escape sequence can rewrite the screen or the title) and bidi
// controls reorder what a line appears to say, so every byte gsadmin
// writes goes through cleanText: C0 and C1 controls other than newline
// and tab, DEL, and the bidi controls are dropped.

// unsafeRune reports whether r is dropped from output.
func unsafeRune(r rune) bool {
	switch {
	case r == '\n' || r == '\t':
		return false
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
		return true
	case r == 0x061c, r == 0x200e, r == 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// cleanText drops the characters unsafeRune names, and replaces invalid
// UTF-8 with U+FFFD.
func cleanText(s string) string {
	if !strings.ContainsFunc(s, unsafeRune) && utf8.ValidString(s) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if unsafeRune(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}

// safeWriter is an io.Writer that cleans what passes through it. A rune
// split across two writes is held until its last byte arrives.
type safeWriter struct {
	w    io.Writer
	tail []byte
}

func (s *safeWriter) Write(p []byte) (int, error) {
	buf := append(s.tail, p...)
	// Keep an incomplete rune at the end for the next write.
	cut := len(buf)
	for i := len(buf) - 1; i >= 0 && i >= len(buf)-utf8.UTFMax; i-- {
		if utf8.RuneStart(buf[i]) {
			if !utf8.FullRune(buf[i:]) {
				cut = i
			}
			break
		}
	}
	s.tail = append(s.tail[:0:0], buf[cut:]...)
	if _, err := io.WriteString(s.w, cleanText(string(buf[:cut]))); err != nil {
		return 0, err
	}
	return len(p), nil
}
