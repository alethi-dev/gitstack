package httpapi

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestServerRebaseRetargetsStack drives gs review rebase --stack --onto
// release/1.x on a two-review stack that lands into main: the bottom review's
// retargeting rebase moves it onto the release branch and records the new
// base on every review and in the manifest, so the stack lands there.
func TestServerRebaseRetargetsStack(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	release := commitFile(t, bare, base, "rel.txt", "rel\n")
	mustUpdateRef(t, bare, "refs/heads/release/1.x", release)
	r1tip := commitFile(t, bare, base, "a.txt", "a\n")
	r2tip := commitFile(t, bare, r1tip, "b.txt", "b\n")
	mustUpdateRef(t, bare, "refs/heads/feat", r2tip)
	for _, r := range []*store.Review{
		openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, r1tip),
		openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, r1tip, r2tip),
	} {
		_, err := storetest.SaveReview(context.Background(), bare, r, "")
		must2(t, err)
	}
	writeServerManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: r2tip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: r1tip}, {ReviewID: "R2", TipSHA: r2tip}}})

	post := func(id, body string) (int, string) {
		t.Helper()
		res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/"+id+"/rebase", body)
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}

	// Refusals change nothing: an upper review, a commit id, a stack branch.
	if code, body := post("R2", `{"onto":"release/1.x","retarget":true}`); code != 409 || !strings.Contains(body, "bottom review") {
		t.Errorf("retarget from the upper review = %d %s; want 409 naming the bottom review", code, body)
	}
	if code, body := post("R1", `{"onto":"`+release+`","retarget":true}`); code != 400 {
		t.Errorf("retarget onto a commit id = %d %s; want 400", code, body)
	}

	if code, body := post("R1", `{"onto":"release/1.x","retarget":true}`); code != 200 {
		t.Fatalf("retarget R1: %d %s", code, body)
	}
	if code, body := post("R2", `{"onto":"release/1.x"}`); code != 200 {
		t.Fatalf("rebase R2: %d %s", code, body)
	}
	for _, id := range []string{"R1", "R2"} {
		rev, _, err := storetest.LoadReview(context.Background(), bare, id)
		must2(t, err)
		if rev.BaseBranch != "release/1.x" {
			t.Errorf("%s base = %q, want release/1.x", id, rev.BaseBranch)
		}
	}
	r1, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if parent := mustRevParse(t, bare, r1.Patchsets[len(r1.Patchsets)-1].TipSHA+"^"); parent != release {
		t.Errorf("R1 new tip parent %s, want the release tip %s", parent, release)
	}
	blob := mustRevParse(t, bare, "refs/gitstack/branches/feat/manifest")
	body, err := gitBytes(context.Background(), bare, "cat-file", "-p", blob)
	must2(t, err)
	m, err := manifest.UnmarshalBlob(body)
	must2(t, err)
	if m.Base != "release/1.x" {
		t.Errorf("manifest base = %q, want release/1.x", m.Base)
	}

	// And back to the default: the manifest drops the base again.
	if code, body := post("R1", `{"onto":"main","retarget":true}`); code != 200 {
		t.Fatalf("retarget back to main: %d %s", code, body)
	}
	r1, _, _ = storetest.LoadReview(context.Background(), bare, "R1")
	if r1.BaseBranch != "main" {
		t.Errorf("R1 base after retargeting back = %q, want main", r1.BaseBranch)
	}
	blob = mustRevParse(t, bare, "refs/gitstack/branches/feat/manifest")
	body, err = gitBytes(context.Background(), bare, "cat-file", "-p", blob)
	must2(t, err)
	m, err = manifest.UnmarshalBlob(body)
	must2(t, err)
	if m.Base != "" {
		t.Errorf("manifest base = %q after retargeting to the default, want empty", m.Base)
	}
}

// TestServerRebaseRetargetRefusesStackBranch: a base that carries an open
// stack of its own is refused before anything is rebased.
func TestServerRebaseRetargetRefusesStackBranch(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	otherTip := commitFile(t, bare, base, "o.txt", "o\n")
	mustUpdateRef(t, bare, "refs/heads/other", otherTip)
	r1tip := commitFile(t, bare, base, "a.txt", "a\n")
	mustUpdateRef(t, bare, "refs/heads/feat", r1tip)
	for _, r := range []*store.Review{
		openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, r1tip),
		openReviewWithPatchsetTree(t, bare, "R9", "other", 1, base, otherTip),
	} {
		_, err := storetest.SaveReview(context.Background(), bare, r, "")
		must2(t, err)
	}
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/rebase", `{"onto":"other","retarget":true}`)
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 409 || !strings.Contains(string(b), "open reviews of its own") {
		t.Fatalf("retarget onto a stack branch = %d %s; want 409", res.StatusCode, b)
	}
	r1, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if len(r1.Patchsets) != 1 || r1.BaseBranch != "main" {
		t.Errorf("refused retarget changed R1: %+v", r1)
	}
}
