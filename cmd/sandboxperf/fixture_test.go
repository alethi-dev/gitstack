package main

import (
	"context"
	"os/exec"
	"testing"
)

// The plan holds production's counts exactly: the pins, the manifests
// and the branches the fixture is for.
func TestPlanFixtureMatchesTheShape(t *testing.T) {
	p, err := planFixture(gitstackShape)
	if err != nil {
		t.Fatal(err)
	}
	s := gitstackShape
	commits, reviews, pins, manifests, heads := p.counts()
	if reviews != s.LandedReviews+s.OpenReviews || pins != s.Pins || manifests != s.Manifests || heads != s.Heads {
		t.Fatalf("plan = %d reviews, %d pins, %d manifests, %d heads; want %d, %d, %d, %d",
			reviews, pins, manifests, heads, s.LandedReviews+s.OpenReviews, s.Pins, s.Manifests, s.Heads)
	}
	if want := 1 + s.PlainCommits + s.LandedReviews + s.Pins; commits != want {
		t.Fatalf("commits = %d, want %d", commits, want)
	}
	again, _ := planFixture(gitstackShape)
	if again.reviews[100].title != p.reviews[100].title || again.stacks[7].branch != p.stacks[7].branch {
		t.Fatal("the plan is not deterministic")
	}
}

// The objects of a small fixture arrive in one pack per run, and every
// review's last patchset has the tree main has after its squash commit.
func TestFixtureObjects(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	bare := t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", "-q", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	shape := fixtureShape{
		PlainCommits: 20, LandedReviews: 30, OpenStacks: 2, OpenReviews: 5, Pins: 80, Manifests: 10, Heads: 6,
		Packs: 3, TextFiles: 12, Dirs: 3, Assets: 3, AssetUpdates: 4, AssetMin: 1000, AssetMax: 2000,
	}
	p, err := planFixture(shape)
	if err != nil {
		t.Fatal(err)
	}
	w := &fxWriter{plan: p, text: newFixtureText(shape), bare: bare, marks: bare + "/fixture-marks", only: -1}
	if err := w.importObjects(context.Background()); err != nil {
		t.Fatal(err)
	}
	packs, _, err := packFiles(bare + "/objects/pack")
	if err != nil || packs != shape.Packs {
		t.Fatalf("packs = %d (%v), want %d", packs, err, shape.Packs)
	}
	for ri, r := range p.reviews {
		if !p.stacks[r.stack].landed {
			continue
		}
		tip := w.sha[w.tips[ri][len(w.tips[ri])-1]]
		out, err := exec.Command("git", "--git-dir", bare, "rev-parse", w.sha[w.squash[ri]]+"^{tree}").Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := string(out[:40]); got != w.tree[tip] {
			t.Fatalf("review %d: squash tree %s, last patchset tree %s", ri, got, w.tree[tip])
		}
	}
	out, err := exec.Command("git", "--git-dir", bare, "for-each-ref", "--format=%(refname)").Output()
	if err != nil || string(out) != "refs/heads/main\n" {
		t.Fatalf("refs after the import = %q (%v), want main alone", out, err)
	}

	// Written a pack at a time, the fixture comes out the same.
	split := t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", "-q", split).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	written := 0
	for b := 0; b < shape.Packs; b++ {
		p, _ := planFixture(shape)
		bw := &fxWriter{plan: p, text: newFixtureText(shape), bare: split, marks: split + "/fixture-marks", only: b}
		if err := bw.importObjects(context.Background()); err != nil {
			t.Fatalf("batch %d: %v", b, err)
		}
		for ri := range p.reviews {
			if bw.writes(ri) {
				written++
				if len(bw.tips[ri]) == 0 {
					t.Fatalf("batch %d writes review %d, which it has no commits for", b, ri)
				}
			}
		}
		for ri := range p.reviews {
			if !bw.writes(ri) {
				continue
			}
			for v, m := range bw.tips[ri] {
				if got, want := bw.sha[m], w.sha[w.tips[ri][v]]; got != want {
					t.Fatalf("batch %d, review %d patchset %d: %s, want %s", b, ri, v+1, got, want)
				}
			}
		}
	}
	for _, repo := range []string{bare, split} {
		out, err := exec.Command("git", "--git-dir", repo, "rev-parse", "main").Output()
		if err != nil || string(out) != w.sha[w.mainMark]+"\n" {
			t.Fatalf("main of %s = %q (%v), want %s", repo, out, err, w.sha[w.mainMark])
		}
	}
	if written != len(p.reviews) {
		t.Fatalf("the batches write %d reviews, want each of the %d once", written, len(p.reviews))
	}
	if packs, _, _ := packFiles(split + "/objects/pack"); packs != shape.Packs {
		t.Fatalf("packs written a batch at a time = %d, want %d", packs, shape.Packs)
	}
}
