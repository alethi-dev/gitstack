package httpapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// seedStrayAndStack seeds tester/demo for issue #301: main at a base commit,
// and on feat two open, LGTM'd reviews branching from it (ids above what the
// allocator hands out first). R11 is a stray, a
// review pushed under an earlier stack whose manifest row a push dropped
// (it adds s.txt); R12 is the stack (it adds a.txt) and the only manifest row.
// strayPos and stackPos are their stored positions.
func seedStrayAndStack(t *testing.T, strayPos, stackPos int) (*httptest.Server, string) {
	t.Helper()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	strayTip := commitFile(t, bare, base, "s.txt", "s\n")
	stackTip := commitFile(t, bare, base, "a.txt", "a\n")
	for _, r := range []*store.Review{
		openReviewWithPatchsetTree(t, bare, "R11", "feat", strayPos, base, strayTip),
		openReviewWithPatchsetTree(t, bare, "R12", "feat", stackPos, base, stackTip),
	} {
		_, err := storetest.SaveReview(context.Background(), bare, r, "")
		must2(t, err)
		seedLGTM(t, bare, r.ReviewID, "01HBBBBBBBBBBBBBBBBBBBBBBB")
	}
	mustUpdateRef(t, bare, "refs/heads/feat", stackTip)
	seedManifestBlob(t, bare, "feat", []manifest.ManifestRow{{ReviewID: "R12", TipSHA: stackTip}}, nil)
	return ts, bare
}

func postStatus(t *testing.T, url, body string) (int, string) {
	t.Helper()
	res := authedPost(t, url, body)
	defer res.Body.Close()
	if res.StatusCode == 200 {
		return 200, ""
	}
	return res.StatusCode, errCode(t, res)
}

func assertStatus(t *testing.T, bare, id, want string) {
	t.Helper()
	r, _, err := storetest.LoadReview(context.Background(), bare, id)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != want {
		t.Errorf("%s status = %s; want %s", id, r.Status, want)
	}
}

// TestLandLeavesStrayOutOfThePlan: a stray below the stack used to be planned
// as the stack's bottom review and landed along with it.
func TestLandLeavesStrayOutOfThePlan(t *testing.T) {
	t.Parallel()
	ts, bare := seedStrayAndStack(t, 1, 2)
	if code, ec := postStatus(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R12/land", `{}`); code != 200 {
		t.Fatalf("land R12: %d %s", code, ec)
	}
	assertStatus(t, bare, "R12", store.StatusLanded)
	assertStatus(t, bare, "R11", store.StatusOpen)
	if _, err := newGitCmd(bare, "cat-file", "-e", "refs/heads/main:s.txt").Output(); err == nil {
		t.Errorf("main carries the stray's s.txt")
	}
	assertCommittedBlob(t, bare, "refs/heads/main", "a.txt", "a\n")
}

// TestLandStrayOnSharedPositionLands: a stray sharing its slot with a stack
// review made the stack read as non-contiguous, refusing every land with
// dependency_not_landed.
func TestLandStrayOnSharedPositionLands(t *testing.T) {
	t.Parallel()
	ts, bare := seedStrayAndStack(t, 1, 1)
	if code, ec := postStatus(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R12/land", `{}`); code != 200 {
		t.Fatalf("land R12 beside a stray on its slot: %d %s", code, ec)
	}
	assertStatus(t, bare, "R12", store.StatusLanded)
	assertStatus(t, bare, "R11", store.StatusOpen)
}

// TestLandStackTopIgnoresStray: land_stack lands through the top of the
// stack, which a stray numbered above it used to be.
func TestLandStackTopIgnoresStray(t *testing.T) {
	t.Parallel()
	ts, bare := seedStrayAndStack(t, 3, 1)
	if code, ec := postStatus(t, ts.URL+"/api/v1/repos/tester/demo/reviews/land_stack", `{"branch":"feat"}`); code != 200 {
		t.Fatalf("land_stack: %d %s", code, ec)
	}
	assertStatus(t, bare, "R12", store.StatusLanded)
	assertStatus(t, bare, "R11", store.StatusOpen)
}

// TestLandStrayRefusedNotInStack: landing the stray itself names why.
func TestLandStrayRefusedNotInStack(t *testing.T) {
	t.Parallel()
	ts, bare := seedStrayAndStack(t, 1, 2)
	if code, ec := postStatus(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R11/land", `{}`); code != 409 || ec != "not_in_stack" {
		t.Fatalf("land stray R11: %d %s; want 409 not_in_stack", code, ec)
	}
	assertStatus(t, bare, "R11", store.StatusOpen)
	assertStatus(t, bare, "R12", store.StatusOpen)
}

// TestReviewsCreatePositionIgnoresStray: a new review goes directly above
// the stack; a stray numbered above it no longer pushes it up.
func TestReviewsCreatePositionIgnoresStray(t *testing.T) {
	t.Parallel()
	ts, _ := seedStrayAndStack(t, 5, 1)
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews", `{"branch":"feat","title":"next"}`)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("create: %d %s", res.StatusCode, errCode(t, res))
	}
	var out struct {
		ReviewID        string `json:"review_id"`
		PositionInStack int    `json:"position_in_stack"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.PositionInStack != 2 {
		t.Errorf("%s position = %d; want 2, directly above R12", out.ReviewID, out.PositionInStack)
	}
}
