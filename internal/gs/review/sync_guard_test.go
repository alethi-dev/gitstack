package review

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// Issue #124: after a rebase, syncManifestFromServer must not destroy an
// unpushed carve. Server reports no manifest → keep the local file.
func TestSyncManifestPreservesUnpushedCarveOnNilManifest(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	local := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("b", 40),
		Reviews:   []manifest.ManifestRow{{ReviewID: "R9", TipSHA: strings.Repeat("b", 40)}},
	}
	if err := manifest.Save(wd, local); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/branches/feat/manifest", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"manifest": nil, "reviews": []any{}})
	})
	cfg, _ := newStub(t, mux)
	c := &client{cfg: cfg}
	if err := syncManifestFromServer(context.Background(), c, wd, "demo", "feat"); err != nil {
		t.Fatal(err)
	}
	got, err := manifest.Load(wd)
	if err != nil {
		t.Fatalf("unpushed carve must survive: %v", err)
	}
	if len(got.Reviews) != 1 || got.Reviews[0].ReviewID != "R9" {
		t.Fatalf("carve mangled: %+v", got)
	}
}

// Issue #124, overwrite half: the server manifest is adopted for the rows it
// knows, but local-only trailing rows (an unpushed carve on top) are retained.
func TestSyncManifestRetainsLocalOnlyTrailingRows(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	local := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("b", 40),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)},
			{ReviewID: "R9", TipSHA: strings.Repeat("b", 40)},
		},
	}
	if err := manifest.Save(wd, local); err != nil {
		t.Fatal(err)
	}
	rebasedTip := strings.Repeat("d", 40)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/branches/feat/manifest", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"manifest": map[string]any{
				"branch": "feat", "branch_tip": rebasedTip,
				"reviews": []map[string]any{{"review_id": "R1", "tip_sha": rebasedTip}},
			},
			"reviews": []any{},
		})
	})
	cfg, _ := newStub(t, mux)
	c := &client{cfg: cfg}
	if err := syncManifestFromServer(context.Background(), c, wd, "demo", "feat"); err != nil {
		t.Fatal(err)
	}
	got, err := manifest.Load(wd)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Reviews) != 2 {
		t.Fatalf("local-only trailing row dropped: %+v", got)
	}
	if got.Reviews[0].ReviewID != "R1" || got.Reviews[0].TipSHA != rebasedTip {
		t.Fatalf("server row not adopted: %+v", got.Reviews[0])
	}
	if got.Reviews[1].ReviewID != "R9" {
		t.Fatalf("retained row wrong: %+v", got.Reviews[1])
	}
}

// Counterpart pin: a MIRRORED local manifest adopts the server wholesale.
// A row missing server-side was abandoned from elsewhere; retaining it would
// resurrect the abandoned review.
func TestSyncManifestMirroredAdoptsServerWholesale(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	local := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("b", 40),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)},
			{ReviewID: "R9", TipSHA: strings.Repeat("b", 40)},
		},
	}
	if err := manifest.Save(wd, local); err != nil {
		t.Fatal(err)
	}
	writeMirrorRef(t, wd, local)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/branches/feat/manifest", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"manifest": map[string]any{
				"branch": "feat", "branch_tip": strings.Repeat("a", 40),
				"reviews": []map[string]any{{"review_id": "R1", "tip_sha": strings.Repeat("a", 40)}},
			},
			"reviews": []any{},
		})
	})
	cfg, _ := newStub(t, mux)
	c := &client{cfg: cfg}
	if err := syncManifestFromServer(context.Background(), c, wd, "demo", "feat"); err != nil {
		t.Fatal(err)
	}
	got, err := manifest.Load(wd)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Reviews) != 1 || got.Reviews[0].ReviewID != "R1" {
		t.Fatalf("mirrored manifest should adopt the server wholesale (R9 was abandoned): %+v", got)
	}
}

func writeMirrorRef(t *testing.T, wd string, m *manifest.Manifest) {
	t.Helper()
	blob, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	hash := exec.Command("git", "-C", wd, "hash-object", "-w", "--stdin")
	hash.Stdin = bytes.NewReader(blob)
	sha, err := hash.Output()
	if err != nil {
		t.Fatal(err)
	}
	ref := "refs/gitstack/branches/" + m.Branch + "/manifest"
	if out, err := exec.Command("git", "-C", wd, "update-ref", ref, strings.TrimSpace(string(sha))).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
}

// Row provenance: a row the MIRROR knows but the server response omits was
// landed/abandoned elsewhere — it must not ride along with the carve.
// Local [R1,R2,R9(carve)], mirror [R1,R2], server [R1'] → merged [R1',R9].
func TestSyncManifestDropsAbandonedRowFromTail(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	pushed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("b", 40),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)},
			{ReviewID: "R2", TipSHA: strings.Repeat("b", 40)},
		},
	}
	writeMirrorRef(t, wd, pushed)
	local := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("e", 40),
		Reviews: append(append([]manifest.ManifestRow{}, pushed.Reviews...),
			manifest.ManifestRow{ReviewID: "R9", TipSHA: strings.Repeat("e", 40)}),
	}
	if err := manifest.Save(wd, local); err != nil {
		t.Fatal(err)
	}
	rebasedTip := strings.Repeat("d", 40)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/branches/feat/manifest", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"manifest": map[string]any{
				"branch": "feat", "branch_tip": rebasedTip,
				"reviews": []map[string]any{{"review_id": "R1", "tip_sha": rebasedTip}},
			},
			"reviews": []any{},
		})
	})
	cfg, _ := newStub(t, mux)
	c := &client{cfg: cfg}
	if err := syncManifestFromServer(context.Background(), c, wd, "demo", "feat"); err != nil {
		t.Fatal(err)
	}
	got, err := manifest.Load(wd)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(got.Reviews))
	for i, r := range got.Reviews {
		ids[i] = r.ReviewID
	}
	if len(ids) != 2 || ids[0] != "R1" || ids[1] != "R9" {
		t.Fatalf("want [R1 R9] (R2 was abandoned elsewhere); got %v", ids)
	}
}

// Null-manifest provenance: server-seen rows are dropped, only the carve is
// kept. Local [R1(mirrored),R9], server null → file holds just R9.
func TestSyncManifestNullStripsServerSeenRows(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	pushed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("a", 40),
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)}},
	}
	writeMirrorRef(t, wd, pushed)
	local := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("e", 40),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)},
			{ReviewID: "R9", TipSHA: strings.Repeat("e", 40)},
		},
	}
	if err := manifest.Save(wd, local); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/branches/feat/manifest", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"manifest": nil, "reviews": []any{}})
	})
	cfg, _ := newStub(t, mux)
	c := &client{cfg: cfg}
	if err := syncManifestFromServer(context.Background(), c, wd, "demo", "feat"); err != nil {
		t.Fatal(err)
	}
	got, err := manifest.Load(wd)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Reviews) != 1 || got.Reviews[0].ReviewID != "R9" {
		t.Fatalf("want only the carve [R9]; got %+v", got.Reviews)
	}
	if err := exec.Command("git", "-C", wd, "rev-parse", "--verify", "--quiet",
		"refs/gitstack/branches/feat/manifest").Run(); err == nil {
		t.Fatal("mirror ref should be deleted when the server has no manifest")
	}
}

// The mirror ref tracks what the server holds: after an adopt it matches the
// written file; after a merge it matches the SERVER manifest, not the merged
// one — so the retained carve still reads as unpushed and stays protected.
func TestSyncManifestMaintainsMirrorRef(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	local := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("e", 40),
		Reviews:   []manifest.ManifestRow{{ReviewID: "R9", TipSHA: strings.Repeat("e", 40)}},
	}
	if err := manifest.Save(wd, local); err != nil {
		t.Fatal(err)
	}
	server := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("d", 40),
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: strings.Repeat("d", 40)}},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/branches/feat/manifest", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"manifest": server, "reviews": []any{}})
	})
	cfg, _ := newStub(t, mux)
	c := &client{cfg: cfg}
	if err := syncManifestFromServer(context.Background(), c, wd, "demo", "feat"); err != nil {
		t.Fatal(err)
	}
	// Merged file: [R1, R9] — unpushed relative to the mirror (which must
	// record the SERVER's [R1] blob).
	mirror := repostate.LoadManifestMirror(context.Background(), wd, "feat")
	if mirror == nil || len(mirror.Reviews) != 1 || mirror.Reviews[0].ReviewID != "R1" {
		t.Fatalf("mirror ref should hold the server manifest; got %+v", mirror)
	}
	got, err := manifest.Load(wd)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Reviews) != 2 {
		t.Fatalf("merged file should hold [R1 R9]; got %+v", got.Reviews)
	}
	if repostate.ManifestMirrored(context.Background(), wd, got) {
		t.Fatal("merged file must still read as unpushed (carve stays protected)")
	}
}

// A foreign unpushed carve occupying the slot must not be overwritten by a
// sync for a different branch.
func TestSyncManifestKeepsForeignUnpushedSlot(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	foreign := &manifest.Manifest{
		Branch:    "other",
		BranchTip: strings.Repeat("b", 40),
		Reviews:   []manifest.ManifestRow{{ReviewID: "R9", TipSHA: strings.Repeat("b", 40)}},
	}
	if err := manifest.Save(wd, foreign); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/branches/feat/manifest", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"manifest": map[string]any{
				"branch": "feat", "branch_tip": strings.Repeat("d", 40),
				"reviews": []map[string]any{{"review_id": "R1", "tip_sha": strings.Repeat("d", 40)}},
			},
			"reviews": []any{},
		})
	})
	cfg, _ := newStub(t, mux)
	c := &client{cfg: cfg}
	if err := syncManifestFromServer(context.Background(), c, wd, "demo", "feat"); err != nil {
		t.Fatal(err)
	}
	got, err := manifest.Load(wd)
	if err != nil {
		t.Fatal(err)
	}
	if got.Branch != "other" || len(got.Reviews) != 1 || got.Reviews[0].ReviewID != "R9" {
		t.Fatalf("foreign carve overwritten: %+v", got)
	}
}
