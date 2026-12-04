// Command diagrams draws the README's diagrams with
// github.com/grindlemire/diagram, each as a light and a dark SVG in
// docs/assets/readme for GitHub's <picture> theme switch.
//
//	cd docs/assets/readme/diagrams && go run .
//
// Pass -png DIR to also write PNGs there, for checking a change by eye.
package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"

	"github.com/grindlemire/diagram"
	"github.com/grindlemire/diagram/icons"
	"github.com/grindlemire/diagram/themes"
)

// diagrams maps each output name to the function that draws it, in the
// order the README shows them.
var diagrams = []struct {
	name string
	draw func() *diagram.Diagram
}{
	{"pr-vs-stack", prVsStack},
	{"amend", amend},
	{"land", land},
	{"github-sync", githubSync},
	{"system", system},
	{"server", server},
}

func main() {
	pngDir := flag.String("png", "", "also write PNGs to this directory")
	flag.Parse()

	for _, dg := range diagrams {
		d := dg.draw()
		for mode, t := range map[string]*themes.Theme{"light": readable(themes.Light), "dark": readable(themes.Dark)} {
			if err := writeSVG(d, filepath.Join("..", dg.name+"-"+mode+".svg"), t); err != nil {
				log.Fatalf("%s: %v", dg.name, err)
			}
			if *pngDir != "" {
				if err := d.WriteFile(filepath.Join(*pngDir, dg.name+"-"+mode+".png"), diagram.WithTheme(t)); err != nil {
					log.Fatalf("%s: %v", dg.name, err)
				}
			}
		}
	}
}

// readable is t with larger type. GitHub scales a wide diagram down to
// the README's column, and the default sizes end up too small to read.
func readable(t *themes.Theme) *themes.Theme {
	c := *t
	c.FontSize = 16
	c.DescFontSize = 14
	c.HeaderFontSize = 15
	c.LabelFontSize = 13
	return &c
}

// writeSVG renders d in theme t with no background, so the page shows
// through in either colour scheme.
func writeSVG(d *diagram.Diagram, path string, t *themes.Theme) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := d.RenderSVG(f, diagram.WithTheme(t), diagram.Transparent); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// card is the options for a node with an icon left of its label and an
// optional one-line description under it.
func card(desc string, ic *icons.Icon, opts ...diagram.NodeOption) []diagram.NodeOption {
	o := []diagram.NodeOption{diagram.IconLeft, diagram.IconSize(20)}
	if ic != nil {
		o = append(o, diagram.Icon(ic))
	}
	if desc != "" {
		o = append(o, diagram.Desc(desc))
	}
	return append(o, opts...)
}
