package main

import (
	"github.com/grindlemire/diagram"
	"github.com/grindlemire/diagram/icons"
	"github.com/grindlemire/diagram/icons/brands"
	"github.com/grindlemire/diagram/icons/generic"
)

func brand(hex string) diagram.NodeOption { return diagram.IconColor(diagram.Hex(hex)) }

// Cards on a canvas share one height, so cards in a row share a centre
// line and the edges between rows run straight.
const cardH = 64

// sized is card with a fixed width and the shared height. Its text may
// use the whole width inside the padding; MaxWidth counts the icon too.
func sized(w float64, desc string, ic *icons.Icon, opts ...diagram.NodeOption) []diagram.NodeOption {
	return card(desc, ic, append([]diagram.NodeOption{diagram.Size(w, cardH), diagram.MaxWidth(w - 32)}, opts...)...)
}

// box is a labelled canvas whose children are placed in the diagram's
// coordinates: (x, y) is where its first child's top-left corner goes.
type box struct {
	c    *diagram.Canvas
	x, y float64
}

// A box's content starts this far in from its outline: the group padding,
// plus a two-line header and the gap under it.
const boxInsetX, boxInsetY = 20, 70

func newBox(top *diagram.Canvas, label, desc string, x, y float64, opts ...diagram.GroupOption) box {
	opts = append([]diagram.GroupOption{diagram.Desc(desc)}, opts...)
	return box{top.Canvas(label, x-boxInsetX, y-boxInsetY, opts...), x, y}
}

func (b box) node(label string, x, y float64, opts ...diagram.NodeOption) *diagram.Node {
	return b.c.Node(label, x-b.x, y-b.y, opts...)
}

// layer is an unlabelled box drawn round one layer of the server diagram,
// named by a caption in the gutter to its left, so no header sits in the
// way of the edges that run down through it.
func layer(top *diagram.Canvas, name, desc string, x, y float64, opts ...diagram.GroupOption) box {
	top.Node(name, gutterX, y+8, diagram.Text, diagram.Desc(desc), diagram.Size(gutterW, 48), diagram.FontSize(15))
	opts = append([]diagram.GroupOption{diagram.Visible}, opts...)
	return box{top.Canvas("", x-layerInset, y-layerInset, opts...), x, y}
}

// The server diagram's layer captions sit in a gutter left of the lanes.
const gutterX, gutterW, layerInset = -200, 170, 20

// system draws what runs where: who talks to the server, the outside
// services it talks to, and where it keeps its data.
func system() *diagram.Diagram {
	d := diagram.New("What runs where", diagram.ExactSpacing)
	top := d.Canvas("")

	const w, pitch = 220, 260
	const x0, x1, x2, xOut = 0, pitch, 2 * pitch, 2*pitch + w + 110
	const yClients, yServer, yStore = 0, 170, 420
	const serverH = 140

	people := top.Node("People", x0, yClients, sized(w, "gs CLI", generic.Users)...)
	agents := top.Node("Coding agents", x1, yClients, sized(w, "gs CLI, JSON API", generic.Bot)...)
	browser := top.Node("Browser", x2, yClients, sized(w, "web console", generic.Browser)...)

	srv := top.Node("gitstack-server", x0, yServer, card("one Go process", brands.Go, brand(brands.GoColor),
		diagram.Size(x2+w, serverH), diagram.IconSize(32), diagram.FontSize(20), diagram.Stroke(diagram.Accent), diagram.StrokeWidth(2))...)

	gh := top.Node("GitHub", xOut, yServer, sized(w, "optional mirror", brands.GitHub)...)
	ci := top.Node("CI", xOut, yServer+serverH-cardH, sized(w, "Buildkite or a webhook", generic.Workflow)...)

	st := box{top.Canvas("", x0-layerInset, yStore-layerInset, diagram.Visible), x0, yStore}
	top.Node("Storage", x0, yStore+cardH+layerInset+12, diagram.Text, diagram.Desc("refs and reviews in Postgres, packs in a bucket"), diagram.Size(x2+w, 48), diagram.MaxWidth(x2+w), diagram.FontSize(15))
	pg := st.node("Postgres", x0, yStore, sized(w, "refs, reviews, accounts", brands.Postgres, diagram.IconColor(diagram.Blue))...)
	cache := st.node("Repo cache", x1, yStore, sized(w, "local disk, disposable", generic.HardDrive)...)
	obj := st.node("Object store", x2, yStore, sized(w, "git packs", generic.Archive)...)

	d.Connect(people, srv, diagram.Label("git, JSON API"))
	d.Connect(agents, srv, diagram.Label("git, JSON API"))
	d.Connect(browser, srv, diagram.Label("pages, live updates"))
	for _, s := range []*diagram.Node{pg, cache, obj} {
		d.Connect(srv, s)
	}
	d.Connect(srv, gh, diagram.ArrowBoth, diagram.Dashed, diagram.Label("mirror"))
	d.Connect(srv, ci, diagram.ArrowBoth, diagram.Dashed, diagram.Label("builds"))
	return d
}

// server draws the inside of gitstack-server in layers. Requests flow down
// from the callers through the app side and the gitserver contract to the
// git side and storage, one lane per kind of request; callbacks flow back
// up the left lane. Each lane has its own colour, named by its caller.
func server() *diagram.Diagram {
	d := diagram.New("Inside gitstack-server", diagram.ExactSpacing)
	top := d.Canvas("")

	events := diagram.Style(diagram.Stroke(diagram.Orange), diagram.StrokeWidth(2), diagram.Dashed)
	pages := diagram.Style(diagram.Stroke(diagram.Teal), diagram.StrokeWidth(2))
	git := diagram.Style(diagram.Stroke(diagram.Blue), diagram.StrokeWidth(2))
	api := diagram.Style(diagram.Stroke(diagram.Purple), diagram.StrokeWidth(2))
	data := diagram.Style(diagram.Stroke(diagram.Gray), diagram.StrokeWidth(2))

	// Lanes, left to right: callbacks, pages, git, API.
	const w, pitch = 220, 248
	const l0, l1, l2, l3 = 0, pitch, 2 * pitch, 3 * pitch
	// Layers, top to bottom.
	const yCallers, yApp, yContract, yGit, yStore = 0, 150, 320, 490, 660

	browser := top.Node("Browser", l1, yCallers, sized(w, "web console", generic.Browser)...)
	cli := top.Node("gs CLI", l2, yCallers, sized(w, "push, fetch", generic.Terminal)...)
	agents := top.Node("gs CLI, agents", l3, yCallers, sized(w, "review, land", generic.Bot)...)

	app := layer(top, "App side", "internal/server, ui/server", l0, yApp)
	appCallbacks := app.node("gitcallbacks", l0, yApp, sized(w, "publishes events", generic.Bell)...)
	appPages := app.node("Pages", l1, yApp, sized(w, "templ, htmx, islands", generic.Monitor)...)
	appGit := app.node("Git transport", l2, yApp, sized(w, "smart HTTP", generic.GitBranch)...)
	appAPI := app.node("JSON API", l3, yApp, sized(w, "/api/v1", generic.Code)...)

	contract := layer(top, "gitserver contract", "repos named by id", l0, yContract, diagram.Dashed)
	cCallbacks := contract.node("Callbacks", l0, yContract, sized(w, "may this push land?", generic.Function)...)
	cReads := contract.node("Reads, Diffs, Search", l1, yContract, sized(w, "", generic.Function)...)
	cTransport := contract.node("Transport", l2, yContract, sized(w, "", generic.Function)...)
	cReviews := contract.node("Reviews, Land", l3, yContract, sized(w, "", generic.Function)...)

	gs := layer(top, "Git side", "gitserver/local", l0, yGit)
	gHooks := gs.node("Hooks", l0, yGit, sized(w, "on push and land", generic.Webhook)...)
	gReads := gs.node("Repo reads", l1, yGit, sized(w, "go-git, code search", generic.Search)...)
	gGit := gs.node("git subprocess", l2, yGit, sized(w, "every git write", generic.Terminal)...)
	gEngine := gs.node("Review engine", l3, yGit, sized(w, "patchsets, landing", generic.Layers)...)

	st := layer(top, "Storage core", "internal/storage", l0, yStore)
	obj := st.node("Object store", l0, yStore, sized(w, "packs", generic.Archive)...)
	cache := st.node("Repo cache", l1, yStore, sized(w+pitch, "local disk, disposable", generic.HardDrive)...)
	pg := st.node("Postgres", l3, yStore, sized(w, "refs, reviews, app data", brands.Postgres, diagram.IconColor(diagram.Blue))...)

	d.Path(browser, appPages, cReads, gReads, cache).With(pages)
	d.Path(cli, appGit, cTransport, gGit, cache).With(git)
	d.Path(agents, appAPI, cReviews, gEngine, pg).With(api)
	d.Path(gHooks, cCallbacks, appCallbacks).With(events)
	d.Connect(appCallbacks, browser, events, diagram.Label("SSE"))
	d.Connect(cache, obj, diagram.ArrowBoth, diagram.Dashed)
	d.Connect(app.c, pg, data, diagram.Exit(diagram.Right), diagram.Enter(diagram.Right), diagram.Label("app tables"))

	return d
}
