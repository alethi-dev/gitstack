package syncop

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// `gs sync` on a branch whose carve was never pushed (server has the branch
// but no manifest) must NOT clear the local manifest — it is the only copy of
// the carve.
func TestSync_ServerNoManifestPreservesUnpushedCarve(t *testing.T) {
	branch := "add-auth"
	wd, tip := setupRestackRepo(t, branch, "R1") // local manifest exists, never mirrored
	bm := &reviewclient.BranchManifest{Manifest: nil}

	out, err := run(context.Background(), wd, fakeFetcherBM(bm))
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	m, merr := manifest.Load(wd)
	if merr != nil {
		t.Fatalf("local manifest must survive sync (it was never pushed): %v", merr)
	}
	if m.BranchTip != tip || len(m.Reviews) != 1 {
		t.Fatalf("manifest content changed: %+v", m)
	}
	if strings.Contains(out, "cleared local manifest") {
		t.Fatalf("sync claimed to clear the manifest:\n%s", out)
	}
	if !strings.Contains(out, "keeping local manifest") || !strings.Contains(out, "next: gs push") {
		t.Fatalf("sync should say the carve is kept and point at gs push; got:\n%s", out)
	}
}

// When the manifest slot holds ANOTHER branch's unpushed carve, sync on a
// branch with its own server-side reviews must refuse rather than let
// reconcile overwrite the slot — the carve exists nowhere else. (The
// mirrored-foreign case reconciles normally; this is only for carves the
// server has never seen.)
func TestSync_ReconcileRefusesOverForeignUnpushedCarve(t *testing.T) {
	wd, tip := setupRestackRepo(t, "feat1", "R1")       // slot: feat1's unmirrored carve
	gittest.Git(t, wd, "checkout", "-q", "-b", "feat2") // HEAD moves; slot still feat1's

	server := &manifest.Manifest{
		Branch:    "feat2",
		BranchTip: tip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R9", TipSHA: tip}},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews:  []reviewclient.ReviewSummary{{ReviewID: "R9", Patchsets: []reviewclient.Patchset{{Num: 1}}}},
	}

	_, err := run(context.Background(), wd, fakeFetcherBM(bm))
	if err == nil || !strings.Contains(err.Error(), "feat1") {
		t.Fatalf("want refusal naming the stranded branch feat1; got %v", err)
	}
	m, merr := manifest.Load(wd)
	if merr != nil {
		t.Fatalf("foreign carve must survive: %v", merr)
	}
	if m.Branch != "feat1" || len(m.Reviews) != 1 {
		t.Fatalf("foreign carve overwritten: %+v", m)
	}
}

// A branch the server deleted after its stack landed leaves a manifest whose
// mirror ref sync is about to delete. Kept, it would read as an unpushed carve
// forever and block every other branch in the clone, so sync clears it once
// the server lists every review as landed or abandoned. A review the server
// still holds open (or never saw) keeps the file.
func TestSync_BranchNotFoundClearsRetiredManifest(t *testing.T) {
	for _, tc := range []struct {
		name      string
		r2Status  string
		wantClear bool
	}{
		{"all retired", "abandoned", true},
		{"one still open", "open", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wd := initRepoWithManifest(t, demoManifest())
			gittest.Git(t, wd, "checkout", "-q", "-b", "add-auth")
			reviews := func(context.Context) ([]reviewclient.ReviewSummary, error) {
				return []reviewclient.ReviewSummary{
					{ReviewID: "R1", Status: "landed"},
					{ReviewID: "R2", Status: tc.r2Status},
				}, nil
			}
			if _, err := runWith(context.Background(), wd, branchNotFoundFetcher, reviews, Opts{}); err != nil {
				t.Fatal(err)
			}
			m, err := manifest.Load(wd)
			if cleared := errors.Is(err, manifest.ErrNotFound); cleared != tc.wantClear {
				t.Fatalf("manifest cleared = %v, want %v (manifest %+v, err %v)", cleared, tc.wantClear, m, err)
			}
		})
	}
}
