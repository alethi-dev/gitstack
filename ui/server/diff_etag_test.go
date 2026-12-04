package server

import (
	"strings"
	"testing"
)

// TestDiffETag pins the ETag identity: (tip, base, base_tree, path). Same
// content identity → same ETag; any field change → different ETag. (spec
// §New JSON endpoints: per-file diff = hash of those four.)
func TestDiffETag(t *testing.T) {
	t.Parallel()
	base := DiffETag("tip1", "base1", "tree1", "a.go")
	if !strings.HasPrefix(base, `"`) || !strings.HasSuffix(base, `"`) {
		t.Fatalf("ETag must be a quoted token, got %q", base)
	}
	if DiffETag("tip1", "base1", "tree1", "a.go") != base {
		t.Fatal("ETag must be stable for identical inputs")
	}
	for _, e := range []string{
		DiffETag("tip2", "base1", "tree1", "a.go"),
		DiffETag("tip1", "base2", "tree1", "a.go"),
		DiffETag("tip1", "base1", "tree2", "a.go"),
		DiffETag("tip1", "base1", "tree1", "b.go"),
	} {
		if e == base {
			t.Fatalf("ETag should change when an identity field changes (got %q)", e)
		}
	}
	// NUL-joining must avoid field-boundary collisions.
	if DiffETag("ab", "c", "d", "e") == DiffETag("a", "bc", "d", "e") {
		t.Fatal("ETag field boundaries collide")
	}
}
