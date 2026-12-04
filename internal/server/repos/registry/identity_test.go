package registry

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeTagline(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"   ", ""},
		{"  Stacked reviews for agents  ", "Stacked reviews for agents"},
		{"two\nlines\r\nhere", "two lines here"},
		{"tabs\t\tand  spaces", "tabs and spaces"},
		{"bell\x07 and nul\x00", "bell and nul"},
		{"rtl \u202Eoverride\u202C gone", "rtl override gone"},
		{"bad \xff utf8", "bad utf8"},
		{`<b>"quoted" & tagged</b>`, `<b>"quoted" & tagged</b>`},
	} {
		got, err := NormalizeTagline(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("NormalizeTagline(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestNormalizeTaglineLength(t *testing.T) {
	// Counted in characters, not bytes.
	if _, err := NormalizeTagline(strings.Repeat("é", MaxTaglineLen)); err != nil {
		t.Fatalf("a %d-character tagline was refused: %v", MaxTaglineLen, err)
	}
	if _, err := NormalizeTagline(strings.Repeat("a", MaxTaglineLen+1)); !errors.Is(err, ErrTaglineTooLong) {
		t.Fatalf("err = %v, want ErrTaglineTooLong", err)
	}
}
