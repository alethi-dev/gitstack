package store_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// missingSHA is a well-formed object id no test repository contains.
const missingSHA = "feedfacefeedfacefeedfacefeedfacefeedface"

// realCommit writes a commit into bare and returns its id, so a patchset
// row or pin can point at an object the repository really has.
func realCommit(t *testing.T, bare, marker string) string {
	t.Helper()
	ctx := context.Background()
	blob, err := refs.HashObject(ctx, bare, []byte(marker))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := refs.MakeTree(ctx, bare, []refs.TreeEntry{{Name: "f", SHA: blob}})
	if err != nil {
		t.Fatal(err)
	}
	commit, err := refs.CommitTree(ctx, bare, refs.CommitTreeArgs{
		Tree: tree, AuthorName: "t", AuthorEmail: "t@x", CommitterName: "t", CommitterEmail: "t@x", Message: marker,
	})
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

// plantLooseRef writes ref as a loose file, which is the only way to point a
// ref at an object the repository does not have: update-ref refuses. It is
// what the old pre-receive hook did from inside the quarantine, and what a killed
// push left behind.
func plantLooseRef(t *testing.T, bare, ref, sha string) {
	t.Helper()
	target := filepath.Join(bare, filepath.FromSlash(ref))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(sha+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// reviewWithPatchsets saves review id with one row per tip, numbered from 1,
// and a pin for each row whose tip exists.
func reviewWithPatchsets(t *testing.T, bare, id string, tips ...string) {
	t.Helper()
	ctx := context.Background()
	r := newReview(id, store.StatusOpen)
	for i, tip := range tips {
		r.Patchsets = append(r.Patchsets, store.Patchset{
			Num: i + 1, Kind: store.PatchsetKindInitial, TipSHA: tip, CommitSHAs: []string{tip},
			BranchPushID: "P1", CreatedAt: "2026-09-23T01:00:00Z", PushedByULID: r.AuthorULID,
		})
	}
	if _, err := store.SaveReview(ctx, openBare(bare), r, ""); err != nil {
		t.Fatalf("save %s: %v", id, err)
	}
	for i, tip := range tips {
		if tip == missingSHA {
			continue
		}
		if err := store.WritePatchsetPin(ctx, bare, id, i+1, tip); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFindDanglingPatchsetsCleanRepo(t *testing.T) {
	bare := newBare(t)
	c := realCommit(t, bare, "c")
	reviewWithPatchsets(t, bare, "R1", c)

	found, err := store.FindDanglingPatchsets(context.Background(), openBare(bare), bare, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Errorf("clean repo reported %+v", found)
	}
}

// TestFindDanglingPatchsetsShapes covers the three shapes a killed push left behind:
// pin and row (the killed push as found), row only (an operator deleted the
// pin by hand, as on R754), and pin only (the record was rewritten).
func TestFindDanglingPatchsetsShapes(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	c1 := realCommit(t, bare, "c1")
	c2 := realCommit(t, bare, "c2")

	// R1: patchset 1 real, patchset 2 killed (row + pin at a missing object).
	reviewWithPatchsets(t, bare, "R1", c1, missingSHA)
	plantLooseRef(t, bare, "refs/gitstack/reviews/R1/patchsets/2", missingSHA)
	// R2: row only.
	reviewWithPatchsets(t, bare, "R2", c2, missingSHA)
	// R3: pin only, at patchset 5, with no record at all.
	plantLooseRef(t, bare, "refs/gitstack/reviews/R3/patchsets/5", missingSHA)
	// R4: healthy.
	reviewWithPatchsets(t, bare, "R4", c1)

	found, err := store.FindDanglingPatchsets(ctx, openBare(bare), bare, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.DanglingPatchset{
		{ReviewID: "R1", Num: 2, TipSHA: missingSHA, PinRef: "refs/gitstack/reviews/R1/patchsets/2", HasRow: true},
		{ReviewID: "R2", Num: 2, TipSHA: missingSHA, HasRow: true},
		{ReviewID: "R3", Num: 5, TipSHA: missingSHA, PinRef: "refs/gitstack/reviews/R3/patchsets/5"},
	}
	if len(found) != len(want) {
		t.Fatalf("found = %+v; want %+v", found, want)
	}
	for i := range want {
		if found[i] != want[i] {
			t.Errorf("found[%d] = %+v; want %+v", i, found[i], want[i])
		}
	}

	// Narrowed to reviews the scan should ignore.
	only, err := store.FindDanglingPatchsets(ctx, openBare(bare), bare, []string{"R4"})
	if err != nil {
		t.Fatal(err)
	}
	if len(only) != 0 {
		t.Errorf("scan narrowed to R4 reported %+v", only)
	}
	only, err = store.FindDanglingPatchsets(ctx, openBare(bare), bare, []string{"R2"})
	if err != nil || len(only) != 1 || only[0].ReviewID != "R2" {
		t.Errorf("scan narrowed to R2 = %+v, %v; want R2's row", only, err)
	}

	// Dry run changes nothing.
	dry, err := store.RepairDanglingPatchsets(ctx, openBare(bare), bare, found, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(dry.Refs) != 2 || len(dry.Rows) != 2 {
		t.Errorf("dry-run report = %+v; want 2 refs and 2 rows planned", dry)
	}
	if again, _ := store.FindDanglingPatchsets(ctx, openBare(bare), bare, nil); len(again) != 3 {
		t.Fatalf("dry run repaired something: %+v", again)
	}

	rep, err := store.RepairDanglingPatchsets(ctx, openBare(bare), bare, found, false)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if strings.Join(rep.Refs, ",") != "refs/gitstack/reviews/R1/patchsets/2,refs/gitstack/reviews/R3/patchsets/5" {
		t.Errorf("Refs = %v", rep.Refs)
	}
	if strings.Join(rep.Rows, ",") != "R1/2,R2/2" {
		t.Errorf("Rows = %v", rep.Rows)
	}
	if ids := rep.ReviewIDs(); strings.Join(ids, ",") != "R1,R2,R3" {
		t.Errorf("ReviewIDs = %v", ids)
	}
	for _, ref := range rep.Refs {
		if _, err := refs.ReadTip(ctx, bare, ref); !errors.Is(err, refs.ErrNoSuchRef) {
			t.Errorf("%s still exists (err=%v)", ref, err)
		}
	}
	for _, id := range []string{"R1", "R2"} {
		rec, _, err := openBare(bare).LoadReview(ctx, id)
		if err != nil {
			t.Fatalf("load %s after repair: %v", id, err)
		}
		if len(rec.Patchsets) != 1 || rec.Patchsets[0].Num != 1 {
			t.Errorf("%s patchsets after repair = %+v; want only patchset 1", id, rec.Patchsets)
		}
	}
	// The healthy review and its pin are untouched.
	if _, err := refs.ReadTip(ctx, bare, "refs/gitstack/reviews/R4/patchsets/1"); err != nil {
		t.Errorf("healthy pin was removed: %v", err)
	}
	if again, _ := store.FindDanglingPatchsets(ctx, openBare(bare), bare, nil); len(again) != 0 {
		t.Errorf("after repair the scan still reports %+v", again)
	}
	// Receive-pack's connectivity check walks every ref; with the dangling
	// pins gone it passes again.
	if out, err := gitcmdCombined(ctx, bare, "rev-list", "--objects", "--all", "--quiet"); err != nil {
		t.Errorf("rev-list --all still fails after repair: %v\n%s", err, out)
	}
}

// TestFindDanglingPatchsetsSkipsUnloadableRecords: a record the store refuses
// to load is the audit's finding, not this scan's error, and must not stop
// the scan from repairing the reviews around it.
func TestFindDanglingPatchsetsSkipsUnloadableRecords(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	reviewdbtest.PlantRecord(t, bare, "R9", []byte(`{"review_id":"R9"}`))
	reviewWithPatchsets(t, bare, "R1", missingSHA)

	found, err := store.FindDanglingPatchsets(ctx, openBare(bare), bare, nil)
	if err != nil {
		t.Fatalf("scan failed on an unloadable neighbour: %v", err)
	}
	if len(found) != 1 || found[0].ReviewID != "R1" {
		t.Errorf("found = %+v; want R1's row", found)
	}
}

// A narrowed scan skips a record that does not load, but a read that fails
// for any other reason (here, a closed handle) fails the scan rather than
// reporting nothing dangling.
func TestFindDanglingPatchsetsNarrowedSkipsOnlyUnloadableRecords(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	reviewdbtest.PlantRecord(t, bare, "R9", []byte(`{"review_id":"R9"}`))
	reviewWithPatchsets(t, bare, "R1", missingSHA)

	found, err := store.FindDanglingPatchsets(ctx, openBare(bare), bare, []string{"R9", "R1", "R404"})
	if err != nil {
		t.Fatalf("narrowed scan failed on an unloadable or absent record: %v", err)
	}
	if len(found) != 1 || found[0].ReviewID != "R1" {
		t.Errorf("found = %+v; want R1's row", found)
	}

	h := openBare(bare)
	h.Close()
	if _, err := store.FindDanglingPatchsets(ctx, h, bare, []string{"R1"}); !errors.Is(err, store.ErrHandleClosed) {
		t.Errorf("scan through a closed handle err = %v; want ErrHandleClosed", err)
	}
}

// TestRepairDanglingPatchsetsGuardsRewrittenPin: a pin that moved since the
// scan is not the pin the scan condemned; the guarded delete refuses and the
// repair reports the error instead of deleting a live pin.
func TestRepairDanglingPatchsetsGuardsRewrittenPin(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	c := realCommit(t, bare, "c")
	plantLooseRef(t, bare, "refs/gitstack/reviews/R1/patchsets/1", missingSHA)
	found, err := store.FindDanglingPatchsets(ctx, openBare(bare), bare, nil)
	if err != nil || len(found) != 1 {
		t.Fatalf("found = %+v, %v", found, err)
	}
	// Between scan and repair the pin is rewritten to a real object.
	if err := refs.ForceUpdateRef(ctx, bare, "refs/gitstack/reviews/R1/patchsets/1", c); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RepairDanglingPatchsets(ctx, openBare(bare), bare, found, false); err == nil {
		t.Fatal("repair deleted a pin that no longer pointed at the missing object")
	}
	if got, err := refs.ReadTip(ctx, bare, "refs/gitstack/reviews/R1/patchsets/1"); err != nil || got != c {
		t.Errorf("live pin = %q, %v; want %s untouched", got, err, c)
	}
}

func gitcmdCombined(ctx context.Context, bare string, args ...string) (string, error) {
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...).CombinedOutput()
	return string(out), err
}
