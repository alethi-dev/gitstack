package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// seedPartialLandStack builds main at base plus an open three-review stack on
// feat (R1 at c1, R2 at c2, R3 at c3) with the branch on c3 and the server
// manifest a client push would have written, then partially lands R1
// through the land handler. It returns the new main and the land-restacked
// tips of R2 and R3.
func seedPartialLandStack(t *testing.T, url, bare string) (newMain, r2Restacked, r3Restacked string) {
	t.Helper()
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	c1 := commitFile(t, bare, base, "a.txt", "a\n")
	c2 := commitFile(t, bare, c1, "b.txt", "b\n")
	c3 := commitFile(t, bare, c2, "c.txt", "c\n")
	for _, r := range []*store.Review{
		openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, c1),
		openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, c1, c2),
		openReviewWithPatchsetTree(t, bare, "R3", "feat", 3, c2, c3),
	} {
		r.AuthorULID = "" // let the test token abandon (author gate)
		if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
			t.Fatal(err)
		}
	}
	mustUpdateRef(t, bare, "refs/heads/feat", c3)
	writeServerManifest(t, bare, &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c3,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
			{ReviewID: "R3", TipSHA: c3},
		},
		Fixes: manifest.Refs{"#295"},
	})

	res := authedPost(t, url+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("land R1 status %d: %s", res.StatusCode, body)
	}
	newMain = mustRevParse(t, bare, "refs/heads/main")
	r2Restacked = latestTip(t, bare, "R2")
	r3Restacked = latestTip(t, bare, "R3")
	if r2Restacked == c2 || r3Restacked == c3 {
		t.Fatalf("land did not restack the uppers: R2 %s R3 %s", r2Restacked, r3Restacked)
	}
	if got := mustRevParse(t, bare, "refs/heads/feat"); got != r3Restacked {
		t.Fatalf("feat = %s after land; want the restacked R3 tip %s", got, r3Restacked)
	}
	return newMain, r2Restacked, r3Restacked
}

// TestAbandonTopAfterPartialLand pins issue #295 (top case): after a web
// partial land the server manifest still carries the pre-land branch_tip, so
// abandoning the new top must not be refused as branch_ref_diverged, and the
// branch must drop to R2's land-restacked tip, not its pre-land one.
func TestAbandonTopAfterPartialLand(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, r2Restacked, _ := seedPartialLandStack(t, ts.URL, bare)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R3/abandon", `{"reason":"scrap top"}`)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("abandon R3 status %d: %s", res.StatusCode, body)
	}
	if got := mustRevParse(t, bare, "refs/heads/feat"); got != r2Restacked {
		t.Errorf("feat = %s; want R2's land-restacked tip %s", got, r2Restacked)
	}
}

// TestAbandonMidAfterPartialLand pins issue #295 (mid case): abandoning R2
// after a partial land folds R2 into R3, and R3's new patchset must stay on
// top of the new main rather than rewinding to the pre-land commits the
// stale manifest still names.
func TestAbandonMidAfterPartialLand(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	newMain, _, r3Restacked := seedPartialLandStack(t, ts.URL, bare)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/abandon", `{"reason":"scrap mid"}`)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("abandon R2 status %d: %s", res.StatusCode, body)
	}
	tip := latestTip(t, bare, "R3")
	if err := newGitCmd(bare, "merge-base", "--is-ancestor", newMain, tip).Run(); err != nil {
		t.Errorf("R3 latest patchset tip %s does not descend from the new main %s (land-restacked tip was %s)",
			tip, newMain, r3Restacked)
	}
	if tip != r3Restacked {
		t.Errorf("R3 latest patchset tip = %s; want the land-restacked tip %s", tip, r3Restacked)
	}
}

// TestPartialLandSyncsManifest pins the land-time half of issue #295: a
// partial land moves the branch onto the restacked uppers, so the manifest
// must follow in the same operation. It becomes exactly what gs sync hands
// the client (landed rows dropped, restacked tips, branch_tip on the moved
// ref, fixes kept), so the client's next push carries the same blob and
// records nothing.
func TestPartialLandSyncsManifest(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, r2Restacked, r3Restacked := seedPartialLandStack(t, ts.URL, bare)

	got := readServerManifest(t, bare, "feat")
	want := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: r3Restacked,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R2", TipSHA: r2Restacked},
			{ReviewID: "R3", TipSHA: r3Restacked},
		},
		Fixes: manifest.Refs{"#295"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("manifest after partial land = %+v; want %+v", got, want)
	}
	if ref := mustRevParse(t, bare, "refs/heads/feat"); ref != got.BranchTip {
		t.Errorf("branch_tip %s != refs/heads/feat %s", got.BranchTip, ref)
	}

	// The manifest gs sync hands the client hashes to the stored blob, so the
	// client's next gs push leaves the manifest ref where it is.
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/branches/feat/manifest")
	defer res.Body.Close()
	var resp struct {
		Manifest *manifest.Manifest `json:"manifest"`
	}
	if err := json.NewDecoder(res.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	body, err := manifest.MarshalBlob(resp.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := refs.GitOut(context.Background(), bare, "rev-parse", "refs/gitstack/branches/feat/manifest")
	if err != nil {
		t.Fatal(err)
	}
	if clientBlob, err := refs.HashObject(context.Background(), bare, body); err != nil || clientBlob != stored {
		t.Errorf("client manifest blob %s (err %v) != stored %s", clientBlob, err, stored)
	}
}

// TestFullLandKeepsManifest pins that a land completing the stack leaves the
// manifest alone: with no open review left there is nothing to sync, and its
// rows are what the stack-fixes autoclose reads to find the landed reviews.
func TestFullLandKeepsManifest(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, c1, c2 := seedLandStack(t, bare)
	before := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c2,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}, {ReviewID: "R2", TipSHA: c2}},
		Fixes:     manifest.Refs{"#295"},
	}
	writeServerManifest(t, bare, before)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/land", `{}`)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("land R2 status %d: %s", res.StatusCode, body)
	}
	if got := readServerManifest(t, bare, "feat"); !reflect.DeepEqual(got, before) {
		t.Errorf("manifest after full land = %+v; want it unchanged %+v", got, before)
	}
}

// TestPartialLandWithFlaggedUpperKeepsManifest pins the sync's safety gate:
// when the land restacks R2 cleanly but R3 conflicts with the new main
// (flagged needs_rebase, left on its pre-land commits), the canonical rows
// no longer stack on each other and the branch stays put, so the manifest is
// left for the author's rebase + push to rewrite.
func TestPartialLandWithFlaggedUpperKeepsManifest(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	c1 := commitFile(t, bare, base, "a.txt", "a\n")
	c2 := commitFile(t, bare, c1, "b.txt", "b\n")
	c3 := commitFile(t, bare, c2, "c.txt", "c\n")
	// main moves on with a c.txt of its own: R1 still lands (squash from
	// behind) and R2 restacks, but R3's add of c.txt conflicts.
	mustUpdateRef(t, bare, "refs/heads/main", commitFile(t, bare, base, "c.txt", "main\n"))
	for _, r := range []*store.Review{
		openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, c1),
		openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, c1, c2),
		openReviewWithPatchsetTree(t, bare, "R3", "feat", 3, c2, c3),
	} {
		if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
			t.Fatal(err)
		}
	}
	mustUpdateRef(t, bare, "refs/heads/feat", c3)
	before := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c3,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
			{ReviewID: "R3", TipSHA: c3},
		},
	}
	writeServerManifest(t, bare, before)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("land R1 status %d: %s", res.StatusCode, body)
	}
	if latestTip(t, bare, "R2") == c2 {
		t.Fatal("R2 was not restacked")
	}
	r3, _, err := storetest.LoadReview(context.Background(), bare, "R3")
	if err != nil {
		t.Fatal(err)
	}
	if !r3.NeedsRebase {
		t.Fatal("R3 was not flagged needs_rebase")
	}
	if got := readServerManifest(t, bare, "feat"); !reflect.DeepEqual(got, before) {
		t.Errorf("manifest after a flagged land = %+v; want it unchanged %+v", got, before)
	}
}

// TestAbandonTopHealsLegacyStaleManifest covers stacks partially landed
// before the land kept the manifest in step (issue #295), and before it moved
// the branch: the manifest and refs/heads/feat still name the pre-land
// commits. Abandoning the top heals both first, so it succeeds and the branch
// drops to R2's land-restacked tip.
func TestAbandonTopHealsLegacyStaleManifest(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, r2Restacked, r3Restacked := seedPartialLandStack(t, ts.URL, bare)

	// Rewind to what a pre-fix land left behind.
	preLand := func(id string) string {
		t.Helper()
		r, _, err := storetest.LoadReview(context.Background(), bare, id)
		if err != nil {
			t.Fatal(err)
		}
		return r.Patchsets[0].TipSHA
	}
	c1, c2, c3 := preLand("R1"), preLand("R2"), preLand("R3")
	writeServerManifest(t, bare, &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c3,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
			{ReviewID: "R3", TipSHA: c3},
		},
	})
	mustUpdateRef(t, bare, "refs/heads/feat", c3)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R3/abandon", `{"reason":"scrap top"}`)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("abandon R3 status %d: %s", res.StatusCode, body)
	}
	if got := mustRevParse(t, bare, "refs/heads/feat"); got != r2Restacked {
		t.Errorf("feat = %s; want R2's land-restacked tip %s (R3's was %s)", got, r2Restacked, r3Restacked)
	}
	got := readServerManifest(t, bare, "feat")
	if got.BranchTip != r2Restacked || len(got.Reviews) != 1 || got.Reviews[0] != (manifest.ManifestRow{ReviewID: "R2", TipSHA: r2Restacked}) {
		t.Errorf("manifest after heal + abandon = %+v; want [R2 %s]", got, r2Restacked)
	}
}
