package socket

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

type fakeOracle struct {
	diffs       map[string][]byte // key = base+"|"+tip
	descendants map[string][]string
	// replayMatches is what ReplayedTreeMatches reports; nil means true, so
	// the zero fakeOracle confirms rebases (matching most scenarios here).
	replayMatches *bool
}

func (o *fakeOracle) SliceDiff(_ context.Context, base, tip string) ([]byte, error) {
	if b, ok := o.diffs[base+"|"+tip]; ok {
		return b, nil
	}
	return []byte(base + ".." + tip), nil
}

func (o *fakeOracle) ReplayedTreeMatches(_ context.Context, _, _, _, _ string) (bool, error) {
	if o.replayMatches == nil {
		return true, nil
	}
	return *o.replayMatches, nil
}

func (o *fakeOracle) IsAncestor(_ context.Context, anc, desc string) (bool, error) {
	if anc == desc {
		return true, nil
	}
	for _, d := range o.descendants[anc] {
		if d == desc {
			return true, nil
		}
	}
	return false, nil
}

func TestClassifyInitial(t *testing.T) {
	k, err := Classify(context.Background(), rowInManifest{}, rowInManifest{ReviewID: "R1", TipSHA: "A"}, &fakeOracle{})
	if err != nil {
		t.Fatal(err)
	}
	if k != store.PatchsetKindInitial {
		t.Errorf("kind = %s", k)
	}
}

func TestClassifyRebase(t *testing.T) {
	// tip changed but diff bytes are the same → rebase
	oracle := &fakeOracle{
		diffs: map[string][]byte{
			"B|A":   []byte("delta"),
			"B'|A'": []byte("delta"),
		},
	}
	k, err := Classify(context.Background(),
		rowInManifest{ReviewID: "R1", TipSHA: "A", BaseSHA: "B"},
		rowInManifest{ReviewID: "R1", TipSHA: "A'", BaseSHA: "B'"},
		oracle)
	if err != nil {
		t.Fatal(err)
	}
	if k != store.PatchsetKindRebase {
		t.Errorf("kind = %s, want rebase", k)
	}
}

func TestClassifyEqualDiffBytesReplayMismatch(t *testing.T) {
	// Diff bytes compare equal but the tree-level replay cannot confirm
	// content identity (the moved-edit corner): must NOT classify rebase.
	// Base changed and the new tip is not a descendant, so force_push.
	noMatch := false
	oracle := &fakeOracle{
		diffs: map[string][]byte{
			"B|A":   []byte("delta"),
			"B'|A'": []byte("delta"),
		},
		replayMatches: &noMatch,
	}
	k, err := Classify(context.Background(),
		rowInManifest{ReviewID: "R1", TipSHA: "A", BaseSHA: "B"},
		rowInManifest{ReviewID: "R1", TipSHA: "A'", BaseSHA: "B'"},
		oracle)
	if err != nil {
		t.Fatal(err)
	}
	if k != store.PatchsetKindForcePush {
		t.Errorf("kind = %s, want force_push (replay did not confirm the rebase)", k)
	}
}

func TestClassifyFastForward(t *testing.T) {
	// tip changed, content grew, new tip is descendant of old tip, base unchanged
	oracle := &fakeOracle{
		diffs: map[string][]byte{
			"B|A":  []byte("d1"),
			"B|A2": []byte("d1+more"),
		},
		descendants: map[string][]string{"A": {"A2"}},
	}
	k, err := Classify(context.Background(),
		rowInManifest{ReviewID: "R1", TipSHA: "A", BaseSHA: "B"},
		rowInManifest{ReviewID: "R1", TipSHA: "A2", BaseSHA: "B"},
		oracle)
	if err != nil {
		t.Fatal(err)
	}
	if k != store.PatchsetKindFastForward {
		t.Errorf("kind = %s, want fast_forward", k)
	}
}

func TestClassifyForcePush(t *testing.T) {
	// tip changed, content changed, new tip not descendant of old
	oracle := &fakeOracle{
		diffs: map[string][]byte{
			"B|A":  []byte("d1"),
			"B|A2": []byte("d2"),
		},
	}
	k, err := Classify(context.Background(),
		rowInManifest{ReviewID: "R1", TipSHA: "A", BaseSHA: "B"},
		rowInManifest{ReviewID: "R1", TipSHA: "A2", BaseSHA: "B"},
		oracle)
	if err != nil {
		t.Fatal(err)
	}
	if k != store.PatchsetKindForcePush {
		t.Errorf("kind = %s, want force_push", k)
	}
}

func TestClassifyMidStackAbandonForcePush(t *testing.T) {
	// Plan §11 #2: tip unchanged, base moved, content grew → force_push.
	oracle := &fakeOracle{
		diffs: map[string][]byte{
			"B|A":  []byte("d1"),
			"B'|A": []byte("d1+grew"),
		},
	}
	k, err := Classify(context.Background(),
		rowInManifest{ReviewID: "R2", TipSHA: "A", BaseSHA: "B"},
		rowInManifest{ReviewID: "R2", TipSHA: "A", BaseSHA: "B'"},
		oracle)
	if err != nil {
		t.Fatal(err)
	}
	if k != store.PatchsetKindForcePush {
		t.Errorf("kind = %s, want force_push (mid-stack abandon edge)", k)
	}
}

func TestClassifyBaseMovedSameContentRebase(t *testing.T) {
	// Tip unchanged, base moved, slice content identical → rebase (a pure
	// base-shift, e.g. an upstream landing). Distinguishes from the mid-
	// stack abandon edge by the slice-diff bytes matching.
	oracle := &fakeOracle{
		diffs: map[string][]byte{
			"B|A":  []byte("d1"),
			"B'|A": []byte("d1"),
		},
	}
	k, err := Classify(context.Background(),
		rowInManifest{ReviewID: "R2", TipSHA: "A", BaseSHA: "B"},
		rowInManifest{ReviewID: "R2", TipSHA: "A", BaseSHA: "B'"},
		oracle)
	if err != nil {
		t.Fatal(err)
	}
	if k != store.PatchsetKindRebase {
		t.Errorf("kind = %s, want rebase (base shift only)", k)
	}
}

func TestClassifyNoChangeErrors(t *testing.T) {
	// Caller is supposed to skip; classify guards against being called.
	_, err := Classify(context.Background(),
		rowInManifest{ReviewID: "R1", TipSHA: "A", BaseSHA: "B"},
		rowInManifest{ReviewID: "R1", TipSHA: "A", BaseSHA: "B"},
		&fakeOracle{})
	if err == nil {
		t.Errorf("classify accepted no-change call")
	}
	if !errors.Is(err, err) { // sanity
		t.Fail()
	}
}
