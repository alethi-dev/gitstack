package reviewid

import (
	"testing"
)

func TestValid(t *testing.T) {
	good := []string{"R1", "R142", "R0", "R99999"}
	bad := []string{"", "r1", "R", "R-1", "R1.2", "Iaaaa1111aaaa1111aaaa1111aaaa1111aaaa1111", "R1 ", " R1"}
	for _, s := range good {
		if !Valid(s) {
			t.Errorf("Valid(%q) = false; want true", s)
		}
	}
	for _, s := range bad {
		if Valid(s) {
			t.Errorf("Valid(%q) = true; want false", s)
		}
	}
}

func TestParseID(t *testing.T) {
	for in, want := range map[string]string{"r1": "R1", "R1": "R1", "R0": "R0", "r142": "R142"} {
		got, err := ParseID(in)
		if err != nil || got != want {
			t.Errorf("ParseID(%q) = (%q, %v); want (%q, nil)", in, got, err, want)
		}
	}
	for _, in := range []string{"", "r", "1", "R1a", "r1~2", "r12~3", "bogus", " R1"} {
		if got, err := ParseID(in); err == nil {
			t.Errorf("ParseID(%q) = %q; want an error", in, got)
		}
	}
}
