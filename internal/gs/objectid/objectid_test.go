package objectid

import (
	"strings"
	"testing"
)

func TestValid(t *testing.T) {
	for _, ok := range []string{strings.Repeat("a", 40), strings.Repeat("0", 64), "0123456789abcdef0123456789abcdef01234567"} {
		if !Valid(ok) {
			t.Errorf("Valid(%q) = false", ok)
		}
	}
	for _, bad := range []string{"", "abc123", strings.Repeat("A", 40), strings.Repeat("a", 41), strings.Repeat("a", 63),
		"--output=/tmp/x", "-" + strings.Repeat("a", 39), "HEAD", strings.Repeat("g", 40)} {
		if Valid(bad) {
			t.Errorf("Valid(%q) = true", bad)
		}
	}
}

func TestFromServer(t *testing.T) {
	err := FromServer("the tip of R1", "--output=x\x1b")
	if err == nil || !strings.Contains(err.Error(), "the server sent the tip of R1") || strings.Contains(err.Error(), "\x1b") {
		t.Errorf("FromServer = %v; want a refusal naming the field, with the value escaped", err)
	}
	if err := OptionalFromServer("x", ""); err != nil {
		t.Errorf("OptionalFromServer(empty) = %v", err)
	}
	if err := FromServer("x", ""); err == nil {
		t.Error("FromServer(empty) = nil")
	}
}
