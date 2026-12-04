package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestLandRecordsLanderAndSharedLandID pins the land-time record the history
// page reads: every review landed by one land call shares a land_id, a later
// land gets a different one, and landed_by is the calling user on both the
// store row and the API shape.
func TestLandRecordsLanderAndSharedLandID(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	mustAddRepoWriter(t, srv, "tester", "demo", "01HBBBBBBBBBBBBBBBBBBBBBBB")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	seedLandableStack(t, bare, base, 4)

	// Partial land through R2: R1 and R2 land together.
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/land", `{}`)
	if res.StatusCode != 200 {
		t.Fatalf("land R2: status %d: %s", res.StatusCode, errCode(t, res))
	}
	res.Body.Close()
	// Land the rest of the stack in a second call.
	res = authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/land_stack", `{"branch":"feat"}`)
	if res.StatusCode != 200 {
		t.Fatalf("land_stack: status %d: %s", res.StatusCode, errCode(t, res))
	}
	res.Body.Close()

	tester, ok := srv.users.ByHandle(context.Background(), "tester")
	if !ok {
		t.Fatal("tester user missing")
	}
	load := func(id string) *store.Review {
		t.Helper()
		rec, _, err := storetest.LoadReview(context.Background(), bare, id)
		must2(t, err)
		if rec.Status != store.StatusLanded {
			t.Fatalf("%s status %q, want landed", id, rec.Status)
		}
		if rec.LandedByULID != tester.ULID {
			t.Fatalf("%s landed_by_ulid = %q, want tester %q", id, rec.LandedByULID, tester.ULID)
		}
		if rec.LandID == "" {
			t.Fatalf("%s has no land_id", id)
		}
		return rec
	}
	r1, r2, r3, r4 := load("R1"), load("R2"), load("R3"), load("R4")
	if r1.LandID != r2.LandID {
		t.Fatalf("R1/R2 landed together but land ids differ: %q vs %q", r1.LandID, r2.LandID)
	}
	if r3.LandID != r4.LandID {
		t.Fatalf("R3/R4 landed together but land ids differ: %q vs %q", r3.LandID, r4.LandID)
	}
	if r1.LandID == r3.LandID {
		t.Fatalf("separate lands share land id %q", r1.LandID)
	}

	// The API exposes both, with landed_by as an Identity like author.
	get := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews?status=landed")
	defer get.Body.Close()
	var out struct {
		Reviews []struct {
			ReviewID string `json:"review_id"`
			LandID   string `json:"land_id"`
			LandedBy *struct {
				ULID   string `json:"ulid"`
				Handle string `json:"handle"`
			} `json:"landed_by"`
		} `json:"reviews"`
	}
	if err := json.NewDecoder(get.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if len(out.Reviews) != 4 {
		t.Fatalf("got %d landed reviews, want 4", len(out.Reviews))
	}
	want := map[string]string{"R1": r1.LandID, "R2": r2.LandID, "R3": r3.LandID, "R4": r4.LandID}
	for _, rv := range out.Reviews {
		if rv.LandedBy == nil || rv.LandedBy.Handle != "tester" || rv.LandedBy.ULID != tester.ULID {
			t.Fatalf("%s landed_by = %+v, want tester", rv.ReviewID, rv.LandedBy)
		}
		if rv.LandID != want[rv.ReviewID] {
			t.Fatalf("%s land_id = %q, want %q", rv.ReviewID, rv.LandID, want[rv.ReviewID])
		}
	}
}

// TestAutomergeCreditsEachReviewsAuthor pins that an automerge land records
// each review's own author as its lander, not the automerge sentinel, while
// the reviews still share one land id. A review landed by automerge before
// that keeps the sentinel, which the API still labels "automerge".
func TestAutomergeCreditsEachReviewsAuthor(t *testing.T) {
	t.Parallel()
	_, srv, _, am := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	mustAddRepoWriter(t, srv, "tester", "demo", "01HBBBBBBBBBBBBBBBBBBBBBBB")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	seedLandableStack(t, bare, base, 2)
	// R2 has its own author, so the credit is per review, not per land.
	const r2Author = "01HCCCCCCCCCCCCCCCCCCCCCCC"
	r2, r2Ref, err := storetest.LoadReview(context.Background(), bare, "R2")
	must2(t, err)
	r2.AuthorULID = r2Author
	_, err = storetest.SaveReview(context.Background(), bare, r2, r2Ref)
	must2(t, err)
	coverBranch(t, bare, "R2")
	if err := am.SetEnabled(context.Background(), "tester", "demo", "feat", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	srv.evaluateAutomerge(context.Background(), "tester", "demo", "feat")

	var landID string
	for id, author := range map[string]string{"R1": "01HAAAAAAAAAAAAAAAAAAAAAAA", "R2": r2Author} {
		rec, _, err := storetest.LoadReview(context.Background(), bare, id)
		must2(t, err)
		if rec.Status != store.StatusLanded {
			t.Fatalf("%s status = %q, want landed", id, rec.Status)
		}
		if rec.LandedByULID != author {
			t.Fatalf("%s landed_by_ulid = %q, want its author %q", id, rec.LandedByULID, author)
		}
		if landID == "" {
			landID = rec.LandID
		} else if rec.LandID != landID {
			t.Fatalf("automerge landed R1/R2 together but land ids differ")
		}
	}

	legacy := srv.toAPIReview(context.Background(), &store.Review{ReviewID: "R9", Status: store.StatusLanded,
		LandedAt: "2026-10-01T10:00:00Z", LandedByULID: refs.AutomergeULID})
	if legacy.LandedBy == nil || legacy.LandedBy.Handle != "automerge" {
		t.Fatalf("legacy automerge land: API landed_by = %+v, want automerge", legacy.LandedBy)
	}
}

// TestLegacyLandedReviewHasNoLander pins the legacy shape: a review landed
// before landed_by/land_id were recorded omits both from the API.
func TestLegacyLandedReviewHasNoLander(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	api := srv.toAPIReview(context.Background(), &store.Review{ReviewID: "R1", Status: store.StatusLanded,
		LandedAt: "2026-05-17T10:00:00Z"})
	if api.LandedBy != nil || api.LandID != "" {
		t.Fatalf("legacy review: landed_by=%+v land_id=%q, want both absent", api.LandedBy, api.LandID)
	}
	b, err := json.Marshal(api)
	must2(t, err)
	var raw map[string]any
	must2(t, json.Unmarshal(b, &raw))
	if _, ok := raw["landed_by"]; ok {
		t.Fatal("legacy review JSON carries landed_by")
	}
	if _, ok := raw["land_id"]; ok {
		t.Fatal("legacy review JSON carries land_id")
	}
}

// TestLandStampsReviewedOnFromCanonicalURL pins where the Reviewed-on trailer's
// URL comes from: the configured public origin plus the repo's review page,
// and no trailer at all when the server has no configured origin.
func TestLandStampsReviewedOnFromCanonicalURL(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	srv.cfg.CanonicalPublicURL = "https://gitstack.example"
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	seedLandableStack(t, bare, base, 2)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`)
	if res.StatusCode != 200 {
		t.Fatalf("land R1: status %d: %s", res.StatusCode, errCode(t, res))
	}
	res.Body.Close()
	srv.cfg.CanonicalPublicURL = ""
	res = authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/land", `{}`)
	if res.StatusCode != 200 {
		t.Fatalf("land R2: status %d: %s", res.StatusCode, errCode(t, res))
	}
	res.Body.Close()

	message := func(id string) string {
		t.Helper()
		rec, _, err := storetest.LoadReview(context.Background(), bare, id)
		must2(t, err)
		out, err := newGitCmd(bare, "log", "-1", "--format=%B", rec.LandedCommitSHA).Output()
		must2(t, err)
		return strings.TrimSpace(string(out))
	}
	if got := message("R1"); !strings.HasSuffix(got, "\n\nReviewed-on: https://gitstack.example/tester/demo/reviews/R1") {
		t.Errorf("R1 land commit message = %q; want the Reviewed-on trailer", got)
	}
	if got := message("R2"); strings.Contains(got, "Reviewed-on") {
		t.Errorf("R2 landed with no configured origin but carries a trailer: %q", got)
	}
}
