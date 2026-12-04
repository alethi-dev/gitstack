package httpapi

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func getBranchManifest(t *testing.T, url string) (m *manifest.Manifest, description string) {
	t.Helper()
	res := authedGet(t, url)
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("manifest GET status %d: %s", res.StatusCode, b)
	}
	var out struct {
		Manifest    *manifest.Manifest `json:"manifest"`
		Description string             `json:"description"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out.Manifest, out.Description
}

// TestBranchDescriptionSetAndGet covers the whole editable lifecycle: set,
// read back via the manifest endpoint (before any review exists — the
// description is stack-level, not review-level), replace, and clear.
func TestBranchDescriptionSetAndGet(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")

	_, tip, _, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", tip))

	base := ts.URL + "/api/v1/repos/tester/demo/branches/feat"

	// Unset: manifest GET reports an empty description.
	if _, desc := getBranchManifest(t, base+"/manifest"); desc != "" {
		t.Fatalf("initial description = %q, want empty", desc)
	}

	// Set.
	res := authedPost(t, base+"/description", `{"description":"Auth stack: model, then service, then UI."}`)
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("set status %d: %s", res.StatusCode, b)
	}
	if _, desc := getBranchManifest(t, base+"/manifest"); desc != "Auth stack: model, then service, then UI." {
		t.Fatalf("description = %q after set", desc)
	}

	// Replace.
	res = authedPost(t, base+"/description", `{"description":"v2"}`)
	if res.StatusCode != 200 {
		t.Fatalf("replace status %d", res.StatusCode)
	}
	if _, desc := getBranchManifest(t, base+"/manifest"); desc != "v2" {
		t.Fatalf("description = %q after replace, want v2", desc)
	}

	// Clear via empty description.
	res = authedPost(t, base+"/description", `{"description":""}`)
	if res.StatusCode != 200 {
		t.Fatalf("clear status %d", res.StatusCode)
	}
	if _, desc := getBranchManifest(t, base+"/manifest"); desc != "" {
		t.Fatalf("description = %q after clear, want empty", desc)
	}
}

func TestBranchDescriptionUnknownBranch(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/branches/nope/description", `{"description":"x"}`)
	if res.StatusCode != 404 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d: %s, want 404", res.StatusCode, b)
	}
}

func TestBranchDescriptionTooLong(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, tip, _, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", tip))

	body := `{"description":"` + strings.Repeat("a", store.MaxDescriptionBytes+1) + `"}`
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/branches/feat/description", body)
	if res.StatusCode != 400 {
		t.Fatalf("status %d, want 400", res.StatusCode)
	}
}

// TestBranchDescriptionSurvivesReorder pins the core requirement from issue
// #104: the stack description is independent of the individual reviews, so
// restructuring the stack must not lose it.
func TestBranchDescriptionSurvivesReorder(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")

	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c2))

	// Manifest blob covering R1+R2.
	blob := manifest.Manifest{
		Branch:    "feat",
		BranchTip: c2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
		},
	}
	blobBytes, err := manifest.MarshalBlob(&blob)
	if err != nil {
		t.Fatalf("marshal blob: %v", err)
	}
	hc := newGitCmd(bare, "hash-object", "-w", "--stdin")
	hc.Stdin = strings.NewReader(string(blobBytes))
	blobOut, err := hc.Output()
	if err != nil {
		t.Fatalf("hash-object: %v", err)
	}
	must(t, newGitCmd(bare, "update-ref", "refs/gitstack/branches/feat/manifest", strings.TrimSpace(string(blobOut))))
	storetest.RecordManifest(t, bare, "feat")

	// Both reviews' latest tips at c2 so the reorder ancestry gate accepts a swap.
	for i, id := range []string{"R1", "R2"} {
		seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
			ReviewID: id, Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
			PositionInStack: i + 1, AuthorULID: "01HPABCDEFGHJKMNPQRSTVWXYZ",
			Title: id, Status: store.StatusOpen,
			CreatedAt: "2026-05-17T10:00:00Z", DefaultMergeKind: store.MergeKindSquash,
			Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c2}},
		})
	}

	branchURL := ts.URL + "/api/v1/repos/tester/demo/branches/feat"
	res := authedPost(t, branchURL+"/description", `{"description":"why this stack is carved this way"}`)
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("set status %d: %s", res.StatusCode, b)
	}

	// Restructure: reorder the stack.
	res = authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/reorder", `{"branch":"feat","order":["R2","R1"]}`)
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("reorder status %d: %s", res.StatusCode, b)
	}

	m, desc := getBranchManifest(t, branchURL+"/manifest")
	if desc != "why this stack is carved this way" {
		t.Fatalf("description = %q after reorder; restructuring must not lose it", desc)
	}
	if m == nil || len(m.Reviews) != 2 || m.Reviews[0].ReviewID != "R2" {
		t.Fatalf("manifest after reorder = %+v", m)
	}
}
