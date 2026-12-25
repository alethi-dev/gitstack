package store_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// stackFixture seeds reviews on branch add-auth of repo myapp.
type stackFixture struct {
	t    *testing.T
	bare string
}

func newStackFixture(t *testing.T) *stackFixture {
	return &stackFixture{t: t, bare: newBare(t)}
}

// review saves an open review at pos; pushed gives it a patchset, as a push
// would.
func (f *stackFixture) review(id string, pos int, pushed bool) {
	f.t.Helper()
	r := newReview(id, store.StatusOpen)
	r.PositionInStack = pos
	if pushed {
		r.Patchsets = []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: strings.Repeat("a", 40)}}
	}
	if _, err := store.SaveReview(context.Background(), openBare(f.bare), r, ""); err != nil {
		f.t.Fatalf("save %s: %v", id, err)
	}
}

// manifest writes the branch manifest listing ids as its rows.
func (f *stackFixture) manifest(ids ...string) {
	f.t.Helper()
	m := &manifest.Manifest{Branch: "add-auth"}
	for i, id := range ids {
		m.Reviews = append(m.Reviews, manifest.ManifestRow{ReviewID: id, TipSHA: fmt.Sprintf("%040d", i+1)})
	}
	body, err := manifest.MarshalBlob(m)
	if err != nil {
		f.t.Fatal(err)
	}
	ctx := context.Background()
	blob, err := refs.HashObject(ctx, f.bare, body)
	if err != nil {
		f.t.Fatal(err)
	}
	ref, _ := refs.ManifestRef("add-auth")
	if out, err := refs.GitOut(ctx, f.bare, "update-ref", ref, blob); err != nil {
		f.t.Fatalf("update-ref: %v %s", err, out)
	}
}

func (f *stackFixture) stackIDs() ([]string, bool) {
	f.t.Helper()
	stack, hasManifest, err := store.OpenStack(context.Background(), openBare(f.bare), f.bare, "myapp", "add-auth")
	if err != nil {
		f.t.Fatal(err)
	}
	ids := make([]string, 0, len(stack))
	for _, r := range stack {
		ids = append(ids, r.ReviewID)
	}
	return ids, hasManifest
}

func (f *stackFixture) position(id string) int {
	f.t.Helper()
	r, _, err := openBare(f.bare).LoadReview(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return r.PositionInStack
}

// TestOpenStackFollowsManifestRows pins stack membership: the
// stack is the open reviews the manifest lists, in row order, so a stray
// (pushed, row dropped) and a carve still waiting for its first push are
// both outside it, whatever positions they hold.
func TestOpenStackFollowsManifestRows(t *testing.T) {
	f := newStackFixture(t)
	f.review("R1", 1, true) // stray from an earlier stack, same slot as R5
	f.review("R5", 1, true)
	f.review("R6", 3, true) // row order wins over a drifted position
	f.review("R7", 2, true)
	f.review("R8", 4, false) // carve awaiting its first push
	f.manifest("R5", "R7", "R6")

	ids, hasManifest := f.stackIDs()
	if !hasManifest || strings.Join(ids, ",") != "R5,R7,R6" {
		t.Errorf("stack = %v (manifest %v); want R5,R7,R6 from the manifest rows", ids, hasManifest)
	}
}

// TestOpenStackWithoutManifestKeepsPositionOrder pins the legacy rule for a
// branch with no manifest ref: every open review, in position order.
func TestOpenStackWithoutManifestKeepsPositionOrder(t *testing.T) {
	f := newStackFixture(t)
	f.review("R10", 2, true)
	f.review("R9", 1, true)

	ids, hasManifest := f.stackIDs()
	if hasManifest || strings.Join(ids, ",") != "R9,R10" {
		t.Errorf("stack = %v (manifest %v); want R9,R10 and no manifest", ids, hasManifest)
	}
}

// TestCompactOpenPositionsSkipsStrays: a stray sharing a slot with a stack
// review used to stop the compaction outright (a shared slot reads as an
// ordering conflict). Strays hold no position now, so the stack compacts
// around them and the stray keeps its number untouched; a carve waiting for
// its first push keeps its place above the stack.
func TestCompactOpenPositionsSkipsStrays(t *testing.T) {
	f := newStackFixture(t)
	f.review("R1", 2, true) // stray
	f.review("R5", 2, true)
	f.review("R6", 4, true)
	f.review("R7", 6, false) // pending carve
	f.manifest("R5", "R6")

	if err := store.CompactOpenPositions(context.Background(), openBare(f.bare), f.bare, "myapp", "add-auth"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int{"R5": 1, "R6": 2, "R7": 3, "R1": 2} {
		if got := f.position(id); got != want {
			t.Errorf("%s position = %d; want %d", id, got, want)
		}
	}
}

// TestNextOpenPositionIgnoresStrays: a new review goes one above the stack
// and any carve waiting for its push, never above a stray.
func TestNextOpenPositionIgnoresStrays(t *testing.T) {
	f := newStackFixture(t)
	f.review("R1", 7, true) // stray above everything
	f.review("R5", 1, true)
	f.review("R6", 2, false) // pending carve
	f.manifest("R5")

	ctx := context.Background()
	rows, err := store.ManifestRows(ctx, f.bare, "add-auth")
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.NextOpenPositionIn(ctx, openBare(f.bare), rows, "myapp", "add-auth")
	if err != nil {
		t.Fatal(err)
	}
	if got != 3 {
		t.Errorf("next position = %d; want 3 (above R5 and the pending R6, ignoring stray R1)", got)
	}
}
