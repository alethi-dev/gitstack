package main

import (
	"github.com/grindlemire/diagram"
	"github.com/grindlemire/diagram/icons/brands"
	"github.com/grindlemire/diagram/icons/generic"
)

// The concept diagrams share one card height and row pitch, so rows line
// up across a diagram and the edges between them run straight.
const rowH, rowPitch = 64, 84

// skimmed is how a part of a change nobody read closely is drawn.
var skimmed = diagram.Style(diagram.Dashed, diagram.TextColor(diagram.Muted))

// prVsStack draws the same change as one pull request, where a reviewer
// reads the start and skims the rest, and as a stack, where each review has
// a reviewer of its own and the bottom lands while the top is in review.
func prVsStack() *diagram.Diagram {
	d := diagram.New("One pull request, or a stack", diagram.ExactSpacing)
	top := d.Canvas("")

	const w = 250
	const xPR, xWho, xReview = 0, 400, 560
	const whoW = 130

	pr := newBox(top, "One pull request", "one reviewer, every file", xPR, 0)
	pr.node("billing: plan model", xPR, 0, sized(w, "read closely", generic.FileText)...)
	pr.node("billing: proration", xPR, rowPitch, sized(w, "skimmed", generic.FileText, skimmed)...)
	pr.node("billing: API", xPR, 2*rowPitch, sized(w, "skimmed, bug inside", generic.FileText, skimmed, diagram.Status(diagram.Red))...)
	pr.node("billing: settings UI", xPR, 3*rowPitch, sized(w, "skimmed", generic.FileText, skimmed)...)

	st := newBox(top, "The same change as a stack", "a reviewer per review, at once", xWho, 0)
	reviews := []struct {
		id, title, desc string
		who             string
		opts            []diagram.NodeOption
	}{
		{"R1", "plan model", "landed", "person", []diagram.NodeOption{diagram.Status(diagram.Green)}},
		{"R2", "proration", "landed", "agent", []diagram.NodeOption{diagram.Status(diagram.Green)}},
		{"R3", "API", "bug caught in review", "agent", []diagram.NodeOption{diagram.Status(diagram.Red), diagram.Stroke(diagram.Red)}},
		{"R4", "settings UI", "in review", "person", nil},
	}
	for i, r := range reviews {
		y := float64(i) * rowPitch
		ic := generic.User
		if r.who == "agent" {
			ic = generic.Bot
		}
		who := st.node(r.who, xWho, y, sized(whoW, "", ic)...)
		rev := st.node(r.id+"  "+r.title, xReview, y, sized(w, r.desc, generic.Layers, r.opts...)...)
		d.Connect(who, rev)
	}

	d.Connect(pr.c, st.c, diagram.Label("split"), diagram.StrokeWidth(2), diagram.Stroke(diagram.Accent))
	return d
}

// amend draws a fix to the bottom review in GitStack and in a stack built
// from one pull request per review: GitStack can tell the reviews above it
// only moved, while each pull request above gets a new head commit.
func amend() *diagram.Diagram {
	d := diagram.New("A fix to the bottom review", diagram.ExactSpacing)
	top := d.Canvas("")

	const w, pitch = 250, 290
	const xFix, x1 = 0.0, 280.0
	const yGS, yPR = 0, 200
	x2, x3 := x1+pitch, x1+2*pitch

	fix := top.Node("A fix to R1", xFix, (yGS+yPR)/2, sized(200, "gs amend, gs push", generic.Code, diagram.Stroke(diagram.Orange), diagram.StrokeWidth(2))...)

	moved := diagram.Status(diagram.Green)
	gs := newBox(top, "GitStack", "one branch, a manifest of reviews", x1, yGS)
	r1 := gs.node("R1  plan model", x1, yGS, sized(w, "revised, needs a new LGTM", generic.Layers, diagram.Status(diagram.Orange), diagram.Stroke(diagram.Orange))...)
	r2 := gs.node("R2  proration", x2, yGS, sized(w, "only moved, LGTM kept", generic.Layers, moved)...)
	r3 := gs.node("R3  settings UI", x3, yGS, sized(w, "only moved, LGTM kept", generic.Layers, moved)...)

	newHead := diagram.Status(diagram.Yellow)
	prs := newBox(top, "A pull request per review", "one branch per review", x1, yPR)
	p1 := prs.node("PR 1  plan model", x1, yPR, sized(w, "fix pushed, needs review", generic.GitBranch, diagram.Status(diagram.Orange), diagram.Stroke(diagram.Orange))...)
	p2 := prs.node("PR 2  proration", x2, yPR, sized(w, "force-pushed, new head", generic.GitBranch, newHead)...)
	p3 := prs.node("PR 3  settings UI", x3, yPR, sized(w, "force-pushed, new head", generic.GitBranch, newHead)...)

	change := diagram.Style(diagram.Stroke(diagram.Orange), diagram.StrokeWidth(2))
	d.Connect(fix, r1, change)
	d.Connect(fix, p1, change)
	d.Path(r1, r2, r3).With(diagram.Dashed)
	d.Path(p1, p2, p3).With(diagram.Dashed)
	return d
}

// land draws landing the bottom of a stack: R1 and R2 land as one commit
// each once checks pass on R2's tip, and R3 and R4 stay in review.
func land() *diagram.Diagram {
	d := diagram.New("Land the bottom of a stack", diagram.ExactSpacing)
	top := d.Canvas("")

	const w = 250
	const xStack, xMain = 0, 480
	const yOpen, yLand = 0, 270

	open := newBox(top, "Still in review", "R3 and R4 keep going", xStack, yOpen)
	open.node("R4  settings UI", xStack, yOpen, sized(w, "in review", generic.Layers)...)
	open.node("R3  API", xStack, yOpen+rowPitch, sized(w, "in review", generic.Layers)...)

	landing := newBox(top, "gs submit R2", "approvals, then checks on R2's tip", xStack, yLand, diagram.Stroke(diagram.Accent))
	r2 := landing.node("R2  proration", xStack, yLand, sized(w, "approved, checks green", generic.Layers, diagram.Status(diagram.Green))...)
	r1 := landing.node("R1  plan model", xStack, yLand+rowPitch, sized(w, "approved", generic.Layers, diagram.Status(diagram.Green))...)

	main := newBox(top, "main", "one commit per review", xMain, yLand, diagram.Icon(generic.GitBranch))
	m2 := main.node("billing: proration", xMain, yLand, sized(w, "from R2", generic.GitBranch)...)
	m1 := main.node("billing: plan model", xMain, yLand+rowPitch, sized(w, "from R1", generic.GitBranch)...)

	lands := diagram.Style(diagram.Stroke(diagram.Accent), diagram.StrokeWidth(2))
	d.Connect(r2, m2, lands)
	d.Connect(r1, m1, lands, diagram.Label("lands first"))
	return d
}

// githubSync draws what a linked repo sends to GitHub and what it takes
// back, one row per kind of thing.
func githubSync() *diagram.Diagram {
	d := diagram.New("GitStack and GitHub", diagram.ExactSpacing)
	top := d.Canvas("")

	const w, sideW = 290, 200
	const xGS, xMid, xGH = 0, 300, 710
	const yOut, yIn = 0.0, 250.0

	out := diagram.Style(diagram.Stroke(diagram.Blue), diagram.StrokeWidth(2))
	in := diagram.Style(diagram.Stroke(diagram.Green), diagram.StrokeWidth(2))

	toGH := newBox(top, "To GitHub", "the mirror stays current", xMid, yOut)
	branches := toGH.node("Branches, landed commits", xMid, yOut, sized(w, "every push and land", generic.GitBranch)...)
	writes := toGH.node("Comments, merges, closes", xMid, yOut+rowPitch, sized(w, "posted as you or the App", generic.Message)...)

	fromGH := newBox(top, "From GitHub", "by webhook", xMid, yIn)
	issues := fromGH.node("Issues, comments", xMid, yIn, sized(w, "kept in sync", generic.Message)...)
	prs := fromGH.node("Pull requests", xMid, yIn+rowPitch, sized(w, "arrive as reviews", generic.GitBranch)...)
	checks := fromGH.node("CI checks", xMid, yIn+2*rowPitch, sized(w, "can gate a land", generic.Activity)...)
	edits := fromGH.node("Commits made on GitHub", xMid, yIn+3*rowPitch, sized(w, "web edits, bots", generic.Code)...)

	bottom := yIn + 3*rowPitch + rowH
	gs := top.Node("GitStack", xGS-40, yOut, card("system of record", generic.Layers, diagram.Size(sideW, bottom-yOut), diagram.IconSize(28),
		diagram.Stroke(diagram.Accent), diagram.StrokeWidth(2))...)
	gh := top.Node("GitHub", xGH, yOut, card("the mirror", brands.GitHub, diagram.Size(sideW, bottom-yOut), diagram.IconSize(28))...)

	for _, n := range []*diagram.Node{branches, writes} {
		d.Connect(gs, n, out)
		d.Connect(n, gh, out)
	}
	for _, n := range []*diagram.Node{issues, prs, checks, edits} {
		d.Connect(gh, n, in)
		d.Connect(n, gs, in)
	}
	return d
}
