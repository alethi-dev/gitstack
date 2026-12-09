package render

import "testing"

// A patchset kind prints in gs push's words; a kind gs does not know
// prints as the server sent it, made safe for one line.
func TestPatchsetKind(t *testing.T) {
	for in, want := range map[string]string{
		"initial":      "initial",
		"fast_forward": "extended",
		"force_push":   "revised",
		"rebase":       "rebased",
		"new\x1b[31m":  SafeLine("new\x1b[31m"),
	} {
		if got := PatchsetKind(in); got != want {
			t.Errorf("PatchsetKind(%q) = %q; want %q", in, got, want)
		}
	}
}
