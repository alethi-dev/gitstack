package main

import (
	"bytes"
	"strings"
	"testing"
)

// Escape sequences, other C0 and C1 controls, DEL and bidi controls from
// the server never reach the terminal; newlines, tabs and ordinary text,
// non-ASCII included, do.
func TestCleanText(t *testing.T) {
	for in, want := range map[string]string{
		"plain\tline\n":                       "plain\tline\n",
		"ref \x1b]0;pwned\x07name":            "ref ]0;pwnedname",
		"\x1b[2Jcleared":                      "[2Jcleared",
		"c1 \u009b31m red":                    "c1 31m red",
		"del\x7f":                             "del",
		"bidi \u202eevil\u202c \u2066x\u2069": "bidi evil x",
		"café 日本":                             "café 日本",
		"bad \xff byte":                       "bad \ufffd byte",
		"cr\rhidden":                          "crhidden",
	} {
		if got := cleanText(in); got != want {
			t.Errorf("cleanText(%q) = %q; want %q", in, got, want)
		}
	}
}

// outWriter's writer cleans every write, and keeps a rune split across
// two writes whole.
func TestSafeWriter(t *testing.T) {
	var b bytes.Buffer
	w := &safeWriter{w: &b}
	word := []byte("日")
	for _, p := range [][]byte{[]byte("a\x1b[31m"), word[:1], word[1:], []byte("\u202eb\n")} {
		if n, err := w.Write(p); err != nil || n != len(p) {
			t.Fatalf("Write(%q) = %d, %v", p, n, err)
		}
	}
	if got := b.String(); got != "a[31m日b\n" {
		t.Fatalf("wrote %q", got)
	}
	if !strings.Contains(cleanText("ok"), "ok") {
		t.Fatal("cleanText dropped plain text")
	}
}
