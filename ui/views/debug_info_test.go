package views

import (
	"context"
	"strings"
	"testing"
)

// TestDebugInfoHeadCarriesViewerFacts pins the gs-debug-* meta tags the
// "Copy debug info" buttons read: the gs line appears only when the viewer's
// devices reported a version, and nothing renders for a signed-out visitor.
func TestDebugInfoHeadCarriesViewerFacts(t *testing.T) {
	signedIn := func(gs string) string {
		ctx := WithNav(context.Background(), NavInfo{Viewer: &NavViewer{Handle: "joel", GSVersion: gs}})
		return renderLayout(ctx)
	}
	out := signedIn("0.7.1")
	for _, want := range []string{
		`<meta name="gs-debug-build" content="dev">`,
		`<meta name="gs-debug-account" content="joel">`,
		`<meta name="gs-debug-gs" content="0.7.1">`,
		`/static/debug-info.js?v=`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if out := signedIn(""); strings.Contains(out, "gs-debug-gs") {
		t.Error("gs meta rendered with no reported version")
	}
	if out := renderLayout(context.Background()); strings.Contains(out, "gs-debug-") {
		t.Error("debug meta rendered for a signed-out visitor")
	}
}
