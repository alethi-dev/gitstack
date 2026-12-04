package main

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"time"
)

// The production-shaped fixture (docs/design/2026-10-24-storage-performance.md,
// "Measure first", measurement 2): a repo shaped like GitStack's own in
// production on 2026-11-11, with 15 packs, about 60 MB and about 11,000
// refs (11,157; production had 11,162): 9,852 patchset pins over 2,754
// reviews, 828 branch manifests and the heads. This file plans it,
// deterministically; fixture.go writes it.

// fixtureShape is what the fixture holds.
type fixtureShape struct {
	// PlainCommits are main's history before the first review landed.
	PlainCommits int
	// LandedReviews each land as one squash commit on main.
	LandedReviews int
	// OpenStacks hold OpenReviews between them, on main's tip.
	OpenStacks  int
	OpenReviews int
	// Pins is the patchset count over all reviews, each pinned.
	Pins int
	// Manifests is the branch manifests: every open stack's, and the
	// rest on landed stacks (a landed branch's manifest stays).
	Manifests int
	// Heads is the branches, main included: main, the open stacks', and
	// landed stacks' branches nobody cleaned up.
	Heads int
	// Packs is how many packs the objects arrive in.
	Packs int
	// TextFiles in Dirs folders, Assets binary files (incompressible),
	// and AssetUpdates new versions of them over the history.
	TextFiles, Dirs, Assets, AssetUpdates int
	// AssetBytes is an asset's size range.
	AssetMin, AssetMax int
}

// gitstackShape is GitStack's repo in production on 2026-11-11 (read-only
// queries of repo_packs and repo_refs): 2,754 reviews and 9,852 patchset
// pins, 828 branch manifests, about 11,000 refs in all (11,162; the plan's
// heads give 11,157), about 60 MB in 15 packs.
// main has about 4,000 commits, as the repo's own does.
var gitstackShape = fixtureShape{
	PlainCommits:  1300,
	LandedReviews: 2700,
	OpenStacks:    20,
	OpenReviews:   54,
	Pins:          9852,
	Manifests:     828,
	Heads:         477,
	Packs:         15,
	TextFiles:     360,
	Dirs:          30,
	Assets:        24,
	AssetUpdates:  40,
	AssetMin:      100 << 10,
	AssetMax:      600 << 10,
}

// fxReview is one review of the plan.
type fxReview struct {
	stack, pos int
	title      string
	// files are the text files it changes; asset, when >= 0, is an
	// asset it replaces (one blob, the same in every patchset).
	files []int
	asset int
	// patchsets is how many it has, each a commit of its own.
	patchsets int
	at        time.Time
}

// fxStack is one stack of the plan, bottom review first.
type fxStack struct {
	branch   string
	reviews  []int
	landed   bool
	manifest bool
	head     bool
	at       time.Time
}

// fxPlainCommit is one commit of main's history before the reviews.
type fxPlainCommit struct {
	files []int
	asset int
	at    time.Time
}

// fixturePlan is the whole fixture, before any of it is written.
type fixturePlan struct {
	shape   fixtureShape
	plain   []fxPlainCommit
	reviews []fxReview
	stacks  []fxStack
	// start dates the root commit; every later commit is later.
	start time.Time
}

// planFixture lays out shape: plain commits, then the landed stacks in
// the order they landed, then the open stacks.
func planFixture(shape fixtureShape) (*fixturePlan, error) {
	if shape.LandedReviews+shape.OpenReviews > shape.Pins {
		return nil, fmt.Errorf("fixture: %d pins cannot cover %d reviews", shape.Pins, shape.LandedReviews+shape.OpenReviews)
	}
	if shape.OpenStacks > shape.OpenReviews || shape.OpenStacks > shape.Manifests || shape.OpenStacks+1 > shape.Heads {
		return nil, fmt.Errorf("fixture: %d open stacks do not fit", shape.OpenStacks)
	}
	rng := rand.New(rand.NewPCG(2026, 1111))
	p := &fixturePlan{shape: shape, start: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)}
	at := p.start
	tick := func() time.Time {
		at = at.Add(time.Duration(20+rng.IntN(60)) * time.Minute)
		return at
	}
	touched := func() []int {
		n := 1 + rng.IntN(3)
		files := make([]int, 0, n)
		for len(files) < n {
			f := rng.IntN(shape.TextFiles)
			if !containsInt(files, f) {
				files = append(files, f)
			}
		}
		return files
	}
	// Asset updates: a quarter in the plain history, the rest in reviews.
	plainAssets := shape.AssetUpdates / 4
	reviewAssets := shape.AssetUpdates - plainAssets
	for i := 0; i < shape.PlainCommits; i++ {
		c := fxPlainCommit{files: touched(), asset: -1, at: tick()}
		if plainAssets > 0 && i%(shape.PlainCommits/plainAssets) == 0 {
			c.asset = rng.IntN(shape.Assets)
		}
		p.plain = append(p.plain, c)
	}

	addStack := func(n int, landed bool) {
		st := fxStack{landed: landed, at: tick()}
		st.branch = fmt.Sprintf("fixture/%04d-%s", len(p.stacks)+1, words[rng.IntN(len(words))])
		for j := 0; j < n; j++ {
			r := fxReview{stack: len(p.stacks), pos: j + 1, files: touched(), asset: -1, patchsets: 1, at: tick()}
			r.title = fmt.Sprintf("%s: %s %s", words[rng.IntN(len(words))], words[rng.IntN(len(words))], words[rng.IntN(len(words))])
			st.reviews = append(st.reviews, len(p.reviews))
			p.reviews = append(p.reviews, r)
		}
		p.stacks = append(p.stacks, st)
	}
	for left := shape.LandedReviews; left > 0; {
		n := min(1+rng.IntN(4), left)
		addStack(n, true)
		left -= n
	}
	landedStacks := len(p.stacks)
	for i := 0; i < shape.OpenStacks; i++ {
		// The open reviews split as evenly as they go.
		n := shape.OpenReviews / shape.OpenStacks
		if i < shape.OpenReviews%shape.OpenStacks {
			n++
		}
		addStack(n, false)
	}

	// Asset replacements, spread over the landed reviews.
	if reviewAssets > 0 {
		step := shape.LandedReviews / reviewAssets
		for i := 0; i < reviewAssets; i++ {
			p.reviews[i*step+step/2].asset = rng.IntN(shape.Assets)
		}
	}
	// Patchsets: one each, then the rest handed out at random, at most
	// 10 a review.
	for extra := shape.Pins - len(p.reviews); extra > 0; {
		r := &p.reviews[rng.IntN(len(p.reviews))]
		if r.patchsets < 10 {
			r.patchsets++
			extra--
		}
	}
	// Manifests: every open stack's, and the latest landed stacks'.
	// Heads past main and the open stacks' stay on the latest landed
	// stacks with a manifest, as branches nobody cleaned up.
	landedManifests := shape.Manifests - shape.OpenStacks
	landedHeads := shape.Heads - 1 - shape.OpenStacks
	if landedManifests > landedStacks || landedHeads > landedManifests {
		return nil, fmt.Errorf("fixture: %d landed stacks cannot carry %d manifests and %d heads", landedStacks, landedManifests, landedHeads)
	}
	for i := range p.stacks {
		st := &p.stacks[i]
		if !st.landed {
			st.manifest, st.head = true, true
			continue
		}
		fromEnd := landedStacks - i
		st.manifest = fromEnd <= landedManifests
		st.head = fromEnd <= landedHeads
	}
	return p, nil
}

// counts is what the plan writes: commits, reviews, pins and refs.
func (p *fixturePlan) counts() (commits, reviews, pins, manifests, heads int) {
	commits = 1 + len(p.plain)
	for _, r := range p.reviews {
		pins += r.patchsets
		commits += r.patchsets
		if p.stacks[r.stack].landed {
			commits++ // its squash commit on main
		}
	}
	heads = 1
	for _, st := range p.stacks {
		if st.manifest {
			manifests++
		}
		if st.head {
			heads++
		}
	}
	return commits, len(p.reviews), pins, manifests, heads
}

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// words are the fixture's vocabulary, for titles, branches and code.
var words = strings.Fields(`store review stack land push fetch clone manifest patchset branch
	cache lease sync commit pack index bucket refs mirror policy approve comment
	thread reply resolve page repo user session token admin billing plan seat
	import export search diff blame history tree blob object hook socket queue
	job worker retry budget span trace metric health deploy config server client`)

// fxText is the text file contents the fixture evolves: each file is
// lines of Go-shaped code over the vocabulary, so it compresses and
// deltas as source does.
type fxText struct {
	paths []string
	lines [][]string
}

func newFixtureText(shape fixtureShape) *fxText {
	rng := rand.New(rand.NewPCG(7, 7))
	t := &fxText{}
	for i := 0; i < shape.TextFiles; i++ {
		dir := i % shape.Dirs
		t.paths = append(t.paths, fmt.Sprintf("internal/%s%02d/%s_%03d.go", words[dir%len(words)], dir, words[(i*7)%len(words)], i))
		n := 40 + rng.IntN(200)
		lines := make([]string, n)
		for j := range lines {
			lines[j] = codeLine(rng)
		}
		t.lines = append(t.lines, lines)
	}
	return t
}

// codeLine is one line of Go-shaped code.
func codeLine(rng *rand.Rand) string {
	w := func() string { return words[rng.IntN(len(words))] }
	switch rng.IntN(6) {
	case 0:
		return fmt.Sprintf("func (s *%sStore) %s%s(ctx context.Context, id string) error {", w(), strings.ToUpper(w()[:1]), w())
	case 1:
		return fmt.Sprintf("\tif err := s.%s.%s(ctx, %q); err != nil {", w(), w(), w())
	case 2:
		return fmt.Sprintf("\t\treturn fmt.Errorf(\"%s %s: %%w\", err)", w(), w())
	case 3:
		return fmt.Sprintf("\t%s := %s.%s(%d)", w(), w(), w(), rng.IntN(1000))
	case 4:
		return fmt.Sprintf("\t// %s the %s before the %s %s.", w(), w(), w(), w())
	default:
		return "\t}"
	}
}

// changed is file f's contents after a change seeded by (a, b): a run of
// its lines replaced, with a few more or less.
func (t *fxText) changed(f int, a, b uint64) []string {
	rng := rand.New(rand.NewPCG(a, b))
	old := t.lines[f]
	at := rng.IntN(len(old))
	cut := min(len(old)-at, 1+rng.IntN(8))
	add := 1 + rng.IntN(10)
	out := make([]string, 0, len(old)-cut+add)
	out = append(out, old[:at]...)
	for i := 0; i < add; i++ {
		out = append(out, codeLine(rng))
	}
	return append(out, old[at+cut:]...)
}

func (t *fxText) body(lines []string) []byte {
	return []byte("package fixture\n\n" + strings.Join(lines, "\n") + "\n")
}

// assetBytes is asset a's contents at version v: random, as images and
// fonts are to a compressor.
func (p *fixturePlan) assetBytes(a, v int) []byte {
	rng := rand.New(rand.NewPCG(uint64(a)+1, uint64(v)+1))
	n := p.shape.AssetMin + rng.IntN(p.shape.AssetMax-p.shape.AssetMin)
	b := make([]byte, n)
	var seed [32]byte
	for i := range seed {
		seed[i] = byte(rng.Uint32())
	}
	_, _ = rand.NewChaCha8(seed).Read(b)
	return b
}

func assetPath(a int) string { return fmt.Sprintf("assets/img/card-%02d.png", a) }
