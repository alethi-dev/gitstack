package socket

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// A well-formed object id no test repository contains: what a pin written
// from inside a killed push's quarantine points at afterwards.
const missingObject = "feedfacefeedfacefeedfacefeedfacefeedface"

// plantDanglingPatchset gives review id a patchset row at a missing object
// and (withPin) a loose pin ref for it, the state a killed push used to leave behind.
func plantDanglingPatchset(t *testing.T, bare, id string, num int, withPin bool) {
	t.Helper()
	ctx := context.Background()
	err := storetest.Mutate(ctx, bare, id, func(r *store.Review) error {
		r.Patchsets = append(r.Patchsets, store.Patchset{
			Num: num, Kind: store.PatchsetKindForcePush, TipSHA: missingObject, CommitSHAs: []string{missingObject},
			BranchPushID: "P99", CreatedAt: "2026-09-23T01:08:50Z", PushedByULID: refs.SystemULID,
		})
		return nil
	})
	if err != nil {
		t.Fatalf("plant row on %s: %v", id, err)
	}
	if withPin {
		ref, _ := refs.PatchsetRef(id, num)
		target := filepath.Join(bare, filepath.FromSlash(ref))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(missingObject+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestPreReceiveReconcilesBranchPushState: a branch carrying a killed
// push's aftermath (a phantom patchset row, its dangling pin already deleted by an
// operator, as on R754) is repaired by the next push's pre-receive, and that
// push's patchset continues from the last real one.
func TestPreReceiveReconcilesBranchPushState(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	srv := newServer(&config.Config{RepoRoot: t.TempDir()}, nil)
	const mRef = "refs/gitstack/branches/feature/manifest"

	blob1 := tr.hashManifestBlob(&manifest.Manifest{Branch: "feature", BranchTip: a, Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}}})
	if res := pushThroughHooks(t, srv, tr.bare, []Update{
		{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
		{Old: zeroSHA, New: blob1, Ref: mRef},
	}); res.ExitCode != 0 {
		t.Fatalf("push 1: exit %d, stderr %q", res.ExitCode, res.Stderr)
	}
	// The next push's objects arrive first (in production they sit in the
	// quarantine while pre-receive runs); then two phantom rows, numbered 2
	// and 3, one with its pin still present. A raw push after the pin was
	// planted would be refused by the connectivity check, which is exactly
	// why the advertise step repairs the repo before receive-pack starts.
	b := tr.commit("b.txt", "b")
	tr.pushBranch("feature", "refs/heads/feature")
	plantDanglingPatchset(t, tr.bare, "R1", 2, false)
	plantDanglingPatchset(t, tr.bare, "R1", 3, true)

	blob2 := tr.hashManifestBlob(&manifest.Manifest{Branch: "feature", BranchTip: b, Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: b}}})
	res := pushThroughHooks(t, srv, tr.bare, []Update{
		{Old: a, New: b, Ref: "refs/heads/feature"},
		{Old: blob1, New: blob2, Ref: mRef},
	})
	if res.ExitCode != 0 {
		t.Fatalf("push 2: exit %d, stderr %q", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "gs-patchset R1 2 fast_forward") {
		t.Errorf("push 2 stdout %q; want patchset 2 (numbering continues from the last real patchset, not from the phantoms)", res.Stdout)
	}
	rec, _, err := storetest.LoadReview(context.Background(), tr.bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Patchsets) != 2 || rec.Patchsets[0].TipSHA != a || rec.Patchsets[1].TipSHA != b {
		t.Errorf("R1 patchsets = %+v; want the two real ones", rec.Patchsets)
	}
	if tr.refExists("refs/gitstack/reviews/R1/patchsets/3") {
		t.Error("dangling pin survived the push")
	}
	if !tr.refExists("refs/gitstack/reviews/R1/patchsets/2") {
		t.Error("the new patchset's pin is missing")
	}
}

// TestReconcileRepoPushStateRepairsEveryReview: the repo-wide form (run by
// the advertise and the poll) repairs reviews on every branch and reports
// them, and reports nothing on a second pass.
func TestReconcileRepoPushStateRepairsEveryReview(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	ctx := context.Background()
	for _, id := range []string{"R1", "R2"} {
		if _, err := storetest.SaveReview(ctx, tr.bare, &store.Review{
			ReviewID: id, BranchName: "feature", BaseBranch: "main", Status: store.StatusOpen,
			PositionInStack: 1, AuthorULID: refs.SystemULID, DefaultMergeKind: store.MergeKindSquash,
			CreatedAt: "2026-09-23T00:00:00Z",
			Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: a, CommitSHAs: []string{a},
				BranchPushID: "P1", CreatedAt: "2026-09-23T00:00:00Z", PushedByULID: refs.SystemULID}},
		}, ""); err != nil {
			t.Fatal(err)
		}
		if err := store.WritePatchsetPin(ctx, tr.bare, id, 1, a); err != nil {
			t.Fatal(err)
		}
	}
	plantDanglingPatchset(t, tr.bare, "R1", 2, true)
	plantDanglingPatchset(t, tr.bare, "R2", 2, true)

	rep, err := ReconcileRepoPushState(ctx, storetest.Repo(t, tr.bare))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rep.Repaired.ReviewIDs(), ",") != "R1,R2" || len(rep.Repaired.Refs) != 2 || len(rep.Repaired.Rows) != 2 {
		t.Errorf("report = %+v; want R1 and R2 each losing one pin and one row", rep)
	}
	again, err := ReconcileRepoPushState(ctx, storetest.Repo(t, tr.bare))
	if err != nil {
		t.Fatal(err)
	}
	if !again.Empty() {
		t.Errorf("second pass repaired %+v; want nothing", again)
	}
	// The healthy pins stayed.
	for _, id := range []string{"R1", "R2"} {
		if !tr.refExists("refs/gitstack/reviews/" + id + "/patchsets/1") {
			t.Errorf("%s patchset 1 pin was removed", id)
		}
	}
}
