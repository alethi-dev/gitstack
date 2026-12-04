//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestBisectHoldsWriteVerbs: while a gs bisect runs, write verbs refuse
// with the bisect's way out, gs status shows it, and gs bisect reset
// returns to the branch it started on.
func TestBisectHoldsWriteVerbs(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	mustGS(t, clone, "bisect", "start", "HEAD", "main")
	out, err := runGS(clone, "commit", "-m", "nope")
	if err == nil || !strings.Contains(out, "bisect in progress") || !strings.Contains(out, "gs bisect reset") {
		t.Fatalf("gs commit while bisecting: %v\n%s", err, out)
	}
	if out := mustGS(t, clone, "status"); !strings.Contains(out, "bisect in progress") {
		t.Errorf("gs status while bisecting:\n%s", out)
	}
	mustGS(t, clone, "bisect", "reset")
	if got := strings.TrimSpace(mustGitIn(t, clone, "symbolic-ref", "--short", "HEAD")); got != "feat" {
		t.Fatalf("after gs bisect reset HEAD is on %q; want feat", got)
	}
}
