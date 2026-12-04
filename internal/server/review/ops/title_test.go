package ops

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCheckTitle(t *testing.T) {
	for _, tc := range []struct {
		title string
		ok    bool
	}{
		{"a fine title", true},
		{strings.Repeat("t", MaxTitleBytes), true},
		{strings.Repeat("t", MaxTitleBytes+1), false},
		{"fix typo\nR12  main  approved by joel", false},
		{"carriage\rreturn", false},
		{"nul\x00", false},
	} {
		err := CheckTitle(tc.title)
		if (err == nil) != tc.ok || (err != nil && !errors.Is(err, ErrInvalidText)) {
			t.Errorf("CheckTitle(%q) = %v; want ok %v", tc.title, err, tc.ok)
		}
	}
}

// ClampTitle never refuses: it makes any title one line within the cap,
// cut on a character boundary.
func TestClampTitle(t *testing.T) {
	if got := ClampTitle("pr title\r\nsecond\nthird\rfourth"); got != "pr title second third fourth" {
		t.Errorf("line breaks: %q", got)
	}
	long := strings.Repeat("é", MaxTitleBytes) // two bytes each
	got := ClampTitle(long)
	if len(got) > MaxTitleBytes || !utf8.ValidString(got) || len(got) < MaxTitleBytes-1 {
		t.Errorf("clamped %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	if err := CheckTitle(ClampTitle("x\x00\xff" + long)); err != nil {
		t.Errorf("a clamped title is refused: %v", err)
	}
}
