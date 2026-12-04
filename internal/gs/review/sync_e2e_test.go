package review

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// TestRunSubmitLeavesManifestForSync verifies that submit lands via
// the server but does NOT reconcile the local checkout: the local manifest is
// left untouched (stale) so a subsequent `gs sync` detects the difference and
// resets the branch. Submit only prints the land result + a sync hint.
func TestRunSubmitLeavesManifestForSync(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	stale := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("b", 40),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)},
			{ReviewID: "R2", TipSHA: strings.Repeat("b", 40)},
		},
	}
	if err := manifest.Save(wd, stale); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R1/land", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"landed":       []map[string]any{{"review_id": "R1", "landed_commit_sha": strings.Repeat("d", 40)}},
			"new_base_sha": strings.Repeat("e", 40),
			"restacked":    []map[string]any{{"review_id": "R2", "new_patchset": 2, "new_tip": strings.Repeat("c", 40)}},
			"needs_rebase": []any{},
		})
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Submit: true, ReviewID: "R1",
		Stdout: &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Manifest must be UNCHANGED — submit defers reconciliation to gs sync.
	got, err := manifest.Load(wd)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Reviews) != 2 || got.BranchTip != strings.Repeat("b", 40) {
		t.Errorf("manifest should be left stale; got %+v", got)
	}
	if !strings.Contains(out.String(), "submitted R1") {
		t.Errorf("expected land result in output; got %q", out.String())
	}
}

// TestRunSubmitStackLeavesManifestForSync verifies the same deferral for the
// --stack path: the land happens server-side, the local manifest is untouched,
// and the output hints at gs sync.
func TestRunSubmitStackLeavesManifestForSync(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	stale := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("c", 40),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)},
			{ReviewID: "R2", TipSHA: strings.Repeat("b", 40)},
			{ReviewID: "R3", TipSHA: strings.Repeat("c", 40)},
		},
	}
	if err := manifest.Save(wd, stale); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/land_stack", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"landed": []map[string]any{
				{"review_id": "R1", "landed_commit_sha": strings.Repeat("d", 40)},
				{"review_id": "R2", "landed_commit_sha": strings.Repeat("e", 40)},
				{"review_id": "R3", "landed_commit_sha": strings.Repeat("f", 40)},
			},
			"new_base_sha": strings.Repeat("f", 40),
			"restacked":    []any{},
			"needs_rebase": []any{},
		})
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Workdir: wd, Submit: true, Stack: true,
		Branch: "feat", Stdout: &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := manifest.Load(wd)
	if got == nil || len(got.Reviews) != 3 {
		t.Errorf("manifest should be left stale (3 reviews); got %+v", got)
	}
	if !strings.Contains(out.String(), "submitted R1") {
		t.Errorf("expected land result in output; got %q", out.String())
	}
}
