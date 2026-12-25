package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock/repolocktest"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func authedPost(t *testing.T, url, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestReviewsCreateBranchNotFound(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	body := `{"branch":"feature"}`
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews", body)
	if res.StatusCode != 404 {
		t.Errorf("status %d", res.StatusCode)
	}
}

func TestReviewsCreateAllocatesID(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	// Plant a branch ref so create can find it.
	bare := registeredBare(t, srv, "tester", "demo")
	if err := writeBareBranch(bare, "feature"); err != nil {
		t.Fatal(err)
	}
	body := `{"branch":"feature","title":"hello"}`
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews", body)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	var out struct {
		ReviewID        string `json:"review_id"`
		PositionInStack int    `json:"position_in_stack"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.ReviewID != "R1" || out.PositionInStack != 1 {
		t.Errorf("got %+v", out)
	}
}

func TestReviewsCreateSerializesOnRepoLock(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	if err := writeBareBranch(bare, "feature"); err != nil {
		t.Fatal(err)
	}

	// Simulate an in-flight split/abandon/land: create must not read stack
	// positions until the renumbering verb releases the repo lock.
	unlock := repolocktest.HoldWrite(bare)
	done := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/repos/tester/demo/reviews",
			strings.NewReader(`{"branch":"feature","title":"locked"}`))
		req.Header.Set("Authorization", "Bearer test-token")
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- 0
			return
		}
		done <- res.StatusCode
	}()
	select {
	case code := <-done:
		unlock()
		t.Fatalf("create completed with status %d while the repolock was held", code)
	case <-time.After(300 * time.Millisecond):
	}
	unlock()
	select {
	case code := <-done:
		if code != 200 {
			t.Fatalf("status %d after repolock release", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("create did not complete after repolock release")
	}
}

func TestReviewsAbandonHappyPath(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
	}, ""); err != nil {
		t.Fatal(err)
	}
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/abandon", `{"reason":"bye"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	got, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if got.Status != store.StatusAbandoned {
		t.Errorf("status = %s", got.Status)
	}
}

func TestReviewsAbandonRewritesManifestAndAbsorbsIntoUpper(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c2))
	writeServerManifest(t, bare, &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
		},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c1}},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 2, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: c1, TipSHA: c2}},
	})
	reviewer, _ := ulid.New()
	seedLGTM(t, bare, "R2", reviewer)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/abandon", `{"reason":"absorb"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	gotR1, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if gotR1.Status != store.StatusAbandoned {
		t.Errorf("R1 status = %s", gotR1.Status)
	}
	gotR2, _, _ := storetest.LoadReview(context.Background(), bare, "R2")
	if gotR2.PositionInStack != 1 {
		t.Errorf("R2 position = %d, want 1", gotR2.PositionInStack)
	}
	if len(gotR2.Patchsets) != 2 {
		t.Fatalf("R2 patchsets = %d, want 2", len(gotR2.Patchsets))
	}
	last := gotR2.Patchsets[1]
	if last.Kind != store.PatchsetKindForcePush {
		t.Errorf("R2 patchset 2 kind = %q, want force_push", last.Kind)
	}
	if last.BaseSHA != "" {
		t.Errorf("R2 absorbed patchset base = %q, want bottom sentinel", last.BaseSHA)
	}
	if len(last.CommitSHAs) != 2 || last.CommitSHAs[0] != c1 || last.CommitSHAs[1] != c2 {
		t.Errorf("R2 absorbed patchset commits = %v, want [%s %s]", last.CommitSHAs, c1, c2)
	}
	if last.OldTipSHA != c2 || last.TipSHA != c2 {
		t.Errorf("R2 absorbed patchset old/new tip = %s/%s, want %s/%s", last.OldTipSHA, last.TipSHA, c2, c2)
	}
	pinRef, _ := refs.PatchsetRef("R2", 2)
	if pin, err := refs.ReadTip(context.Background(), bare, pinRef); err != nil || pin != c2 {
		t.Errorf("R2 patchset pin = %q, %v; want %s", pin, err, c2)
	}
	state, err := projection.LGTMState(context.Background(), storetest.MustOpen(t, bare), "R2")
	if err != nil {
		t.Fatalf("lgtm state: %v", err)
	}
	if got := state[reviewer].Status; got != "withdrawn" {
		t.Errorf("R2 LGTM state = %q, want withdrawn", got)
	}
	m := readServerManifest(t, bare, "feat")
	if len(m.Reviews) != 1 || m.Reviews[0].ReviewID != "R2" {
		t.Fatalf("manifest reviews = %+v, want only R2", m.Reviews)
	}
	if m.BranchTip != c2 {
		t.Errorf("manifest branch_tip = %s, want %s", m.BranchTip, c2)
	}
	var body struct {
		Status   string             `json:"status"`
		Manifest *manifest.Manifest `json:"manifest"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.Status != store.StatusAbandoned {
		t.Errorf("response status = %q", body.Status)
	}
	if body.Manifest == nil || len(body.Manifest.Reviews) != 1 || body.Manifest.Reviews[0].ReviewID != "R2" {
		t.Errorf("response manifest = %+v, want only R2", body.Manifest)
	}
}

func TestReviewsAbandonTopMovesSliceToUncoveredTip(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c2))
	writeServerManifest(t, bare, &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
		},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c1}},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 2, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: c1, TipSHA: c2}},
	})

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/abandon", `{"reason":"scrap top"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	gotR2, _, _ := storetest.LoadReview(context.Background(), bare, "R2")
	if gotR2.Status != store.StatusAbandoned {
		t.Errorf("R2 status = %s", gotR2.Status)
	}
	m := readServerManifest(t, bare, "feat")
	if len(m.Reviews) != 1 || m.Reviews[0].ReviewID != "R1" {
		t.Fatalf("manifest reviews = %+v, want only R1", m.Reviews)
	}
	if m.BranchTip != c1 {
		t.Errorf("manifest branch_tip = %s, want %s", m.BranchTip, c1)
	}
}

// TestReviewsAbandonTopMovesBranchRef guards the branch-ref half of the
// abandon-of-top rewrite. Dropping the top review moves the
// manifest's branch_tip down to the review below; the branch ref must move
// with it, because the push hook enforces manifest.branch_tip ==
// refs/heads/<branch> on every push. Leaving the ref at the abandoned tip
// made the server self-inconsistent and every later push was rejected with
// "manifest branch_tip ... != actual branch tip ..." — unrecoverable
// through gs.
func TestReviewsAbandonTopMovesBranchRef(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c2))
	writeServerManifest(t, bare, &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
		},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c1}},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 2, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: c1, TipSHA: c2}},
	})

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/abandon", `{"reason":"scrap top"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	m := readServerManifest(t, bare, "feat")
	if m.BranchTip != c1 {
		t.Errorf("manifest branch_tip = %s, want %s", m.BranchTip, c1)
	}
	ref, err := refs.ReadTip(context.Background(), bare, "refs/heads/feat")
	if err != nil {
		t.Fatalf("read branch ref: %v", err)
	}
	if ref != c1 {
		t.Errorf("refs/heads/feat = %s, want %s (must follow branch_tip or every future push is rejected)", ref, c1)
	}
}

// TestReviewsAbandonTopBranchRefDiverged: when the branch ref already
// disagrees with the manifest's branch_tip (a concurrent push, or damage from
// an earlier bug), abandoning the top review must refuse with a retriable 409
// and mutate nothing — moving the ref from an unexpected value could discard
// a push the manifest never saw.
func TestReviewsAbandonTopBranchRefDiverged(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)
	c3 := commitFile(t, bare, c2, "extra.txt", "diverged\n")
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feat", c3))
	writeServerManifest(t, bare, &manifest.Manifest{
		Branch:    "feat",
		BranchTip: c2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
		},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: baseSHA, TipSHA: c1}},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 2, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: c1, TipSHA: c2}},
	})

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/abandon", `{"reason":"scrap top"}`)
	if res.StatusCode != 409 {
		t.Fatalf("status = %d, want 409", res.StatusCode)
	}
	gotR2, _, _ := storetest.LoadReview(context.Background(), bare, "R2")
	if gotR2.Status != store.StatusOpen {
		t.Errorf("R2 status = %s, want open (nothing mutated on refusal)", gotR2.Status)
	}
	m := readServerManifest(t, bare, "feat")
	if len(m.Reviews) != 2 || m.BranchTip != c2 {
		t.Errorf("manifest mutated on refusal: %+v", m)
	}
	ref, _ := refs.ReadTip(context.Background(), bare, "refs/heads/feat")
	if ref != c3 {
		t.Errorf("refs/heads/feat = %s, want untouched %s", ref, c3)
	}
}

func TestReviewsAbandonRejectsNotOpen(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusLanded, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
	}, "")
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/abandon", `{}`)
	if res.StatusCode != 409 {
		t.Errorf("status %d", res.StatusCode)
	}
}

// TestRebaseAndAbandonRefuseMalformedJSON pins that a body that is not
// JSON is refused rather than read as empty, while an empty body still
// means the defaults.
func TestRebaseAndAbandonRefuseMalformedJSON(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
	}, ""); err != nil {
		t.Fatal(err)
	}
	api := ts.URL + "/api/v1/repos/tester/demo/reviews/R1/"
	for _, route := range []string{"rebase", "abandon", "abandon_stack"} {
		res := authedPost(t, api+route, `{`)
		if res.StatusCode != 400 {
			t.Errorf("%s: status %d, want 400", route, res.StatusCode)
		} else if code := errCode(t, res); code != "bad_request" {
			t.Errorf("%s: code %q, want bad_request", route, code)
		}
	}
	res := authedPost(t, api+"abandon", ``)
	if res.StatusCode != 200 {
		t.Fatalf("abandon with an empty body: status %d, want 200", res.StatusCode)
	}
}

func TestReviewsRetitleHappyPath(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		Title: "", CreatedAt: "2026-05-17T10:00:00Z",
	}, ""); err != nil {
		t.Fatal(err)
	}
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/retitle",
		`{"new_title":"proration service"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	got, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if got.Title != "proration service" {
		t.Errorf("title = %q, want %q", got.Title, "proration service")
	}
}

func TestReviewsRetitleRejectsEmpty(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		Title: "keep", CreatedAt: "2026-05-17T10:00:00Z",
	}, "")
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/retitle", `{"new_title":""}`)
	if res.StatusCode != 400 {
		t.Fatalf("status %d; want 400", res.StatusCode)
	}
	// Title must be unchanged on rejection.
	got, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if got.Title != "keep" {
		t.Errorf("title changed on rejected retitle: %q", got.Title)
	}
}

func TestReviewsRetitleUnknownReview(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R9/retitle", `{"new_title":"x"}`)
	if res.StatusCode != 404 {
		t.Fatalf("status %d; want 404", res.StatusCode)
	}
}

func TestReviewsAddRemoveReviewer(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
	}, "")
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/reviewers",
		`{"reviewer_ulid":"01HPABCDEFGHJKMNPQRSTVWXYZ"}`)
	if res.StatusCode != 200 {
		t.Fatalf("add status %d", res.StatusCode)
	}
	got, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if len(got.ReviewerULIDs) != 1 {
		t.Errorf("reviewers = %v", got.ReviewerULIDs)
	}
	// Remove
	req, _ := http.NewRequest("DELETE",
		ts.URL+"/api/v1/repos/tester/demo/reviews/R1/reviewers/01HPABCDEFGHJKMNPQRSTVWXYZ", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	delRes, _ := http.DefaultClient.Do(req)
	if delRes.StatusCode != 200 {
		t.Fatalf("delete status %d", delRes.StatusCode)
	}
	got, _, _ = storetest.LoadReview(context.Background(), bare, "R1")
	if len(got.ReviewerULIDs) != 0 {
		t.Errorf("reviewers after remove = %v", got.ReviewerULIDs)
	}
}

// TestReviewsReviewerEditsWaitForRepoLock: adding or removing a reviewer
// rewrites the review record, so it waits on the repo lock a land holds
// between its plan snapshot and its CAS apply of that same record.
func TestReviewsReviewerEditsWaitForRepoLock(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
	}, ""); err != nil {
		t.Fatal(err)
	}
	const reviewer = "01HPABCDEFGHJKMNPQRSTVWXYZ"
	url := ts.URL + "/api/v1/repos/tester/demo/reviews/R1/reviewers"
	for _, tc := range []struct{ name, method, url, body string }{
		{"add", "POST", url, `{"reviewer_ulid":"` + reviewer + `"}`},
		{"remove", "DELETE", url + "/" + reviewer, ""},
	} {
		unlock := repolocktest.HoldWrite(bare)
		done := make(chan int, 1)
		go func() {
			req, _ := http.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer test-token")
			req.Header.Set("Content-Type", "application/json")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				done <- 0
				return
			}
			_ = res.Body.Close()
			done <- res.StatusCode
		}()
		select {
		case code := <-done:
			unlock()
			t.Fatalf("%s reviewer finished with status %d while the repo lock was held", tc.name, code)
		case <-time.After(300 * time.Millisecond):
		}
		unlock()
		select {
		case code := <-done:
			if code != 200 {
				t.Fatalf("%s reviewer: status %d after the lock was released", tc.name, code)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s reviewer did not finish after the lock was released", tc.name)
		}
	}
}

// TestReviewsRebaseWithoutPatchsetsRefused pins the refusal for a review
// that has no patchset yet: there is no slice to replay, so the rebase
// answers 409 no_patchsets instead of touching git.
func TestReviewsRebaseWithoutPatchsetsRefused(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
	}, "")
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/rebase", `{}`)
	if res.StatusCode != 409 {
		t.Fatalf("status %d, want 409", res.StatusCode)
	}
	if code := errCode(t, res); code != "no_patchsets" {
		t.Errorf("code %q, want no_patchsets", code)
	}
}

// TestReviewsMergeAdjacentRejectsNonAdjacent pins that folding two reviews
// with one between them (R1 + R3) is refused 400 not_adjacent.
func TestReviewsMergeAdjacentRejectsNonAdjacent(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	for i, id := range []string{"R1", "R2", "R3"} {
		seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
			ReviewID: id, Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
			PositionInStack: i + 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
			CreatedAt: "2026-05-17T10:00:00Z",
		})
	}
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/merge_adjacent",
		`{"lower_review_id":"R1","upper_review_id":"R3"}`)
	if res.StatusCode != 400 {
		t.Fatalf("status %d; want 400", res.StatusCode)
	}
	if code := errCode(t, res); code != "not_adjacent" {
		t.Errorf("code %q; want not_adjacent", code)
	}
}

func TestReviewsReorderRejectsInvertedAncestry(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, c1, c2, _ := seedTwoCommits(t, bare)
	// R1.tip = c1 (older), R2.tip = c2 (newer, descends from c1).
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: c1, CommitSHAs: []string{c1}}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 2, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: c2, CommitSHAs: []string{c2}}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	// Natural order R1,R2 succeeds.
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/reorder",
		`{"branch":"f","order":["R1","R2"]}`)
	if res.StatusCode != 200 {
		t.Errorf("natural order status %d", res.StatusCode)
	}
	// Inverted order R2,R1 fails with 400 invalid_reorder.
	res = authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/reorder",
		`{"branch":"f","order":["R2","R1"]}`)
	if res.StatusCode != 400 {
		t.Fatalf("inverted status %d; want 400", res.StatusCode)
	}
	var body struct {
		Error struct{ Code string } `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&body)
	if body.Error.Code != "invalid_reorder" {
		t.Errorf("error code %q; want invalid_reorder", body.Error.Code)
	}
}

// TestReviewsReorderReportsGitFailure: a tip git cannot read is the
// server's failure, not a wrong order from the caller.
func TestReviewsReorderReportsGitFailure(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, c1, _, _ := seedTwoCommits(t, bare)
	for i, tip := range []string{c1, strings.Repeat("1", 40)} {
		if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
			ReviewID: fmt.Sprintf("R%d", i+1), Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
			PositionInStack: i + 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
			CreatedAt: "2026-05-17T10:00:00Z",
			Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: tip, CommitSHAs: []string{tip}}},
		}, ""); err != nil {
			t.Fatal(err)
		}
	}
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/reorder",
		`{"branch":"f","order":["R1","R2"]}`)
	if code := errCode(t, res); res.StatusCode != 500 || code != "ancestry" {
		t.Errorf("status %d, code %q; want 500 ancestry", res.StatusCode, code)
	}
}

func TestReviewsReorderEqualTipsAccepted(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	_, c1, _, _ := seedTwoCommits(t, bare)
	// Two reviews with the same tip — degenerate but valid.
	storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: c1, CommitSHAs: []string{c1}}},
	}, "")
	storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 2, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: c1, CommitSHAs: []string{c1}}},
	}, "")
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/reorder",
		`{"branch":"f","order":["R2","R1"]}`)
	if res.StatusCode != 200 {
		t.Errorf("equal-tips order should accept; got %d", res.StatusCode)
	}
}

func TestReviewsSplitRejectsPRSyncedReview(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	// A PR-synced review with a multi-commit patchset: native-rules-wise this
	// would be splittable at "sha1", but the github-pr origin must hard-block it.
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "gh-pr/12", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Origin:    "github-pr", OriginRef: "12",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: fakeSHA("tip"), CommitSHAs: []string{fakeSHA("sha1"), fakeSHA("tip")}}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/split",
		`{"at_commit_sha":"`+fakeSHA("sha1")+`","new_title":"split"}`)
	if res.StatusCode != 409 {
		t.Fatalf("status %d; want 409", res.StatusCode)
	}
	var body struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.Error.Code != "pr_synced_review" {
		t.Errorf("error code %q; want pr_synced_review", body.Error.Code)
	}
}

func TestReviewsSplitRenumbersUppers(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	// Burn R1..R3 in the allocator so the split's new review cannot collide
	// with the seeded IDs.
	for range 3 {
		if _, err := storetest.AllocateReviewID(context.Background(), bare); err != nil {
			t.Fatal(err)
		}
	}
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: fakeSHA("tip"), CommitSHAs: []string{fakeSHA("sha1"), fakeSHA("tip")}}},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 2, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R3", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 3, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
	})

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/split",
		`{"at_commit_sha":"`+fakeSHA("sha1")+`","new_title":"carved"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	var out struct {
		NewReviewID     string `json:"new_review_id"`
		PositionInStack int    `json:"position_in_stack"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.PositionInStack != 2 {
		t.Errorf("new review position = %d, want 2", out.PositionInStack)
	}
	// Every open review on the branch must hold a contiguous position: the new
	// review slots in directly above the split source, and the reviews that
	// were above the source shift up by one.
	for id, want := range map[string]int{"R1": 1, out.NewReviewID: 2, "R2": 3, "R3": 4} {
		rec, _, err := storetest.LoadReview(context.Background(), bare, id)
		if err != nil {
			t.Fatalf("load %s: %v", id, err)
		}
		if rec.PositionInStack != want {
			t.Errorf("%s position = %d, want %d", id, rec.PositionInStack, want)
		}
	}
}

func TestReviewsSplitMiddleKeepsLowersInPlace(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	for range 3 {
		if _, err := storetest.AllocateReviewID(context.Background(), bare); err != nil {
			t.Fatal(err)
		}
	}
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R2", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 2, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: fakeSHA("tip"), CommitSHAs: []string{fakeSHA("sha1"), fakeSHA("tip")}}},
	})
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R3", Repo: "tester/demo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 3, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
	})

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/split",
		`{"at_commit_sha":"`+fakeSHA("sha1")+`","new_title":"carved"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	var out struct {
		NewReviewID     string `json:"new_review_id"`
		PositionInStack int    `json:"position_in_stack"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	// Splitting the middle review must leave everything at or below the source
	// untouched and shift only the reviews above it.
	for id, want := range map[string]int{"R1": 1, "R2": 2, out.NewReviewID: 3, "R3": 4} {
		rec, _, err := storetest.LoadReview(context.Background(), bare, id)
		if err != nil {
			t.Fatalf("load %s: %v", id, err)
		}
		if rec.PositionInStack != want {
			t.Errorf("%s position = %d, want %d", id, rec.PositionInStack, want)
		}
	}
}

// writeBareBranch creates a one-commit branch directly in the bare repo so
// tests can exercise branch_not_found vs. valid-branch paths without setting
// up a working tree.
func writeBareBranch(bare, branch string) error {
	// build an empty tree then a commit object pointing at it
	emptyTree := "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	cmd := newGitCmd(bare, "commit-tree", emptyTree, "-m", "seed")
	cmd.Env = append(cmd.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
		"GIT_AUTHOR_DATE=2026-05-17T10:00:00Z",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x",
		"GIT_COMMITTER_DATE=2026-05-17T10:00:00Z",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	commitSHA, err := cmd.Output()
	if err != nil {
		return err
	}
	sha := strings.TrimSpace(string(commitSHA))
	upd := newGitCmd(bare, "update-ref", "refs/heads/"+branch, sha)
	return upd.Run()
}

func writeServerManifest(t *testing.T, bare string, m *manifest.Manifest) {
	t.Helper()
	body, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	hash := newGitCmd(bare, "hash-object", "-w", "--stdin")
	hash.Stdin = strings.NewReader(string(body))
	out, err := hash.Output()
	if err != nil {
		t.Fatalf("hash-object manifest: %v", err)
	}
	ref, err := refs.ManifestRef(m.Branch)
	if err != nil {
		t.Fatalf("manifest ref: %v", err)
	}
	must(t, newGitCmd(bare, "update-ref", ref, strings.TrimSpace(string(out))))
	// A server write records itself, as the server's own manifest writes do.
	storetest.RecordManifest(t, bare, m.Branch)
}

func readServerManifest(t *testing.T, bare, branch string) *manifest.Manifest {
	t.Helper()
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		t.Fatalf("manifest ref: %v", err)
	}
	blob, err := refs.ReadTip(context.Background(), bare, ref)
	if err != nil {
		t.Fatalf("read manifest ref: %v", err)
	}
	body, err := gitBytes(context.Background(), bare, "cat-file", "-p", blob)
	if err != nil {
		t.Fatalf("cat manifest: %v", err)
	}
	m, err := manifest.UnmarshalBlob(body)
	if err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	return m
}

// gs review reviewers --add stores what was typed, usually a handle. The API
// resolves a handle entry to its user for display, and removing by either
// spelling drops it.
func TestReviewsReviewerHandleEntries(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	const rowan = "01HPR0WAN0000000000000000Z"
	if err := srv.users.Add(context.Background(), users.User{ULID: rowan, Handle: "rowan", DisplayName: "Rowan", CreatedAt: "2026-05-17T10:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	bare := registeredBare(t, srv, "tester", "demo")
	storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
	}, "")
	if res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/reviewers", `{"reviewer_ulid":"Rowan"}`); res.StatusCode != 200 {
		t.Fatalf("add status %d", res.StatusCode)
	}
	got, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	ids := srv.toAPIReview(context.Background(), got).Reviewers
	if len(ids) != 1 || ids[0].ULID != rowan || ids[0].Handle != "rowan" || ids[0].Name != "Rowan" {
		t.Fatalf("reviewers = %+v; want the handle entry resolved to rowan", ids)
	}
	req, _ := http.NewRequest("DELETE", ts.URL+"/api/v1/repos/tester/demo/reviews/R1/reviewers/"+rowan, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	delRes, _ := http.DefaultClient.Do(req)
	if delRes.StatusCode != 200 {
		t.Fatalf("delete status %d", delRes.StatusCode)
	}
	got, _, _ = storetest.LoadReview(context.Background(), bare, "R1")
	if len(got.ReviewerULIDs) != 0 {
		t.Errorf("removing by ULID left the handle entry: %v", got.ReviewerULIDs)
	}
}
