package views

import (
	"context"
	"strconv"
	"strings"

	"github.com/a-h/templ"
)

// The code browser remembers the reader's panel sizes in two cookies that
// codebrowse.js writes (panelSizer): the side panel's and the file tree's.
// The server stamps them on <html>, so a code page paints at the reader's
// sizes instead of jumping to them once the script runs.
const (
	CodeRailCookie = "gs_cb_rail"
	CodeTreeCookie = "gs_cb_tree"
)

// codePanelSpec mirrors a panelSizer's options in codebrowse.js (railSize,
// treeSize); the two must agree.
type codePanelSpec struct {
	cssVar  string
	minAttr string
	min     int // narrowest dragged width, px
	strip   int // folded width, px
	room    int // what a maximized panel leaves of its grid, px
}

var (
	codeRailSpec = codePanelSpec{cssVar: "--cb-rail-w", minAttr: "data-cb-rail-min", min: 240, strip: 36, room: 320}
	codeTreeSpec = codePanelSpec{cssVar: "--cb-tree-w", minAttr: "data-cb-tree-min", min: 200, strip: 36, room: 600}
)

// codePanelMaxW bounds a remembered width. CSS caps a width at 70% of its
// grid anyway; this only keeps a junk cookie out of the page.
const codePanelMaxW = 10000

// CodePanel is one remembered panel size: a dragged width W in px, and
// Mode "max" (maximized), "min" (folded) or "" (W).
type CodePanel struct {
	W    int
	Mode string
}

// ParseCodePanel reads a panel cookie's value, "<w>", "<w>-max" or
// "<w>-min"; ok is false for anything else.
func ParseCodePanel(v string) (CodePanel, bool) {
	w, mode, _ := strings.Cut(v, "-")
	n, err := strconv.Atoi(w)
	if err != nil || n <= 0 {
		return CodePanel{}, false
	}
	if mode != "" && mode != "max" && mode != "min" {
		return CodePanel{}, false
	}
	return CodePanel{W: n, Mode: mode}, true
}

type codePanelsKey struct{}

type codePanels struct{ rail, tree *CodePanel }

// WithCodePanels carries the remembered panel sizes (nil for a panel with
// none) to the layout, which stamps them on <html>.
func WithCodePanels(ctx context.Context, rail, tree *CodePanel) context.Context {
	return context.WithValue(ctx, codePanelsKey{}, codePanels{rail: rail, tree: tree})
}

// codePanelRootAttrs is <html>'s share of the remembered panel sizes: the
// width properties codebrowse.js would set and the folded flags. nil when
// the page carries none.
func codePanelRootAttrs(ctx context.Context) templ.Attributes {
	p, _ := ctx.Value(codePanelsKey{}).(codePanels)
	attrs := templ.Attributes{}
	var style []string
	for _, e := range []struct {
		panel *CodePanel
		spec  codePanelSpec
	}{{p.rail, codeRailSpec}, {p.tree, codeTreeSpec}} {
		if e.panel == nil {
			continue
		}
		style = append(style, e.spec.cssVar+":"+codePanelWidth(*e.panel, e.spec))
		if e.panel.Mode == "min" {
			attrs[e.spec.minAttr] = true
		}
	}
	if len(style) == 0 {
		return nil
	}
	attrs["style"] = strings.Join(style, ";")
	return attrs
}

// codePanelWidth is the width value panelSizer's apply sets for p.
func codePanelWidth(p CodePanel, s codePanelSpec) string {
	switch p.Mode {
	case "min":
		return strconv.Itoa(s.strip) + "px"
	case "max":
		return "calc(100% - " + strconv.Itoa(s.room) + "px)"
	}
	w := min(max(p.W, s.min), codePanelMaxW)
	return "min(" + strconv.Itoa(w) + "px, 70%)"
}
