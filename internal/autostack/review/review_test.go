package review

import (
	"testing"
)

func TestFindingKindString(t *testing.T) {
	if AutoFix.String() != "autofix" || Flag.String() != "flag" {
		t.Fatalf("kind strings: %q %q", AutoFix.String(), Flag.String())
	}
}
