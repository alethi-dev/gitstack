package views

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
)

func TestParseCodePanel(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want CodePanel
		ok   bool
	}{
		{"296", CodePanel{W: 296}, true},
		{"296-max", CodePanel{W: 296, Mode: "max"}, true},
		{"296-min", CodePanel{W: 296, Mode: "min"}, true},
		{"", CodePanel{}, false},
		{"0", CodePanel{}, false},
		{"-5", CodePanel{}, false},
		{"296-wide", CodePanel{}, false},
		{"296px", CodePanel{}, false},
		{`296;color:red`, CodePanel{}, false},
	} {
		got, ok := ParseCodePanel(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseCodePanel(%q) = (%+v, %v); want (%+v, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

// The layout's <html> carries the widths codebrowse.js would set, so the
// first paint matches the reader's panels.
func TestConsoleLayoutStampsCodePanels(t *testing.T) {
	root := func(ctx context.Context) htmltest.Node {
		var b strings.Builder
		if err := ConsoleLayout("t", "csrf", "").Render(ctx, &b); err != nil {
			t.Fatalf("render: %v", err)
		}
		return htmltest.Parse(t, b.String()).One("html")
	}

	if style, ok := root(context.Background()).LookupAttr("style"); ok {
		t.Errorf("no panels remembered, but <html style=%q>", style)
	}

	html := root(WithCodePanels(context.Background(),
		&CodePanel{W: 296, Mode: "min"}, &CodePanel{W: 50}))
	// The tree's 50px is clamped up to its 200px minimum.
	if got, want := html.Attr("style"), "--cb-rail-w:36px;--cb-tree-w:min(200px, 70%)"; got != want {
		t.Errorf("style = %q; want %q", got, want)
	}
	if _, ok := html.LookupAttr("data-cb-rail-min"); !ok {
		t.Error("folded rail: no data-cb-rail-min")
	}
	if _, ok := html.LookupAttr("data-cb-tree-min"); ok {
		t.Error("unfolded tree: data-cb-tree-min set")
	}

	html = root(WithCodePanels(context.Background(), nil, &CodePanel{W: 300, Mode: "max"}))
	if got, want := html.Attr("style"), "--cb-tree-w:calc(100% - 600px)"; got != want {
		t.Errorf("style = %q; want %q", got, want)
	}
}
