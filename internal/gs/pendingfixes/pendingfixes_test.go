package pendingfixes

import (
	"os/exec"
	"slices"
	"testing"
)

func TestPendingFixes(t *testing.T) {
	wd := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", wd).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if got := Get(wd, "i3-fix"); got != nil {
		t.Fatalf("fresh = %v", got)
	}
	for _, ref := range []string{"I3", "I3", "#4"} {
		if err := Add(wd, "i3-fix", ref); err != nil {
			t.Fatal(err)
		}
	}
	if got, added := With(wd, "i3-fix", []string{"#4"}); !added || !slices.Equal(got, []string{"#4", "I3"}) {
		t.Fatalf("With = %v %v", got, added)
	}
	if got, added := With(wd, "other", []string{"I1"}); added || !slices.Equal(got, []string{"I1"}) {
		t.Fatalf("With other = %v %v", got, added)
	}
	if err := Clear(wd, "i3-fix"); err != nil {
		t.Fatal(err)
	}
	if got := Get(wd, "i3-fix"); got != nil {
		t.Fatalf("after clear = %v", got)
	}
}
