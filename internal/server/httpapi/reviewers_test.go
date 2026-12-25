package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestReviewersStackScope walks the stack list and a review's overrides
// through the API: a stack-scope add reaches every open review, a
// review-scope removal overrides one, a reset puts it back, and a name
// that is no user and no group is refused.
func TestReviewersStackScope(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	for i, id := range []string{"R1", "R2"} {
		if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
			ReviewID: id, Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
			PositionInStack: i + 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
			CreatedAt: "2026-05-17T10:00:00Z",
		}, ""); err != nil {
			t.Fatal(err)
		}
	}
	const dana = "01HPABCDEFGHJKMNPQRSTVWXYZ"
	base := ts.URL + "/api/v1/repos/tester/demo/reviews/"
	edit := func(method, url, body string) (int, reviewerEditResponse) {
		t.Helper()
		res := authedDo(t, method, url, body, "test-token")
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		var out reviewerEditResponse
		_ = json.Unmarshal(b, &out)
		return res.StatusCode, out
	}
	load := func(id string) *store.Review {
		t.Helper()
		r, _, err := storetest.LoadReview(context.Background(), bare, id)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	if code, out := edit("POST", base+"R2/reviewers", `{"reviewer":"`+dana+`","scope":"stack"}`); code != 200 || !slices.Equal(out.Changed, []string{"R1", "R2"}) {
		t.Fatalf("stack add = %d %+v; want R1 and R2 changed", code, out)
	}
	if code, out := edit("POST", base+"R1/reviewers", `{"reviewer":"owners","scope":"stack"}`); code != 200 || out.Reviewer != "owners" {
		t.Fatalf("stack add owners = %d %+v", code, out)
	}
	if r := load("R2"); !slices.Equal(r.ReviewerULIDs, []string{dana}) || !slices.Equal(r.ReviewerGroups, []string{"owners"}) {
		t.Fatalf("R2 reviewers = %v %v", r.ReviewerULIDs, r.ReviewerGroups)
	}

	// R2 alone drops dana: an override.
	if code, out := edit("DELETE", base+"R2/reviewers/"+dana+"?scope=review", ""); code != 200 || !slices.Equal(out.Changed, []string{"R2"}) {
		t.Fatalf("review remove = %d %+v", code, out)
	}
	if r := load("R2"); len(r.ReviewerULIDs) != 0 || r.ReviewerOverrides[dana] != store.OverrideRemove {
		t.Fatalf("R2 after override = %v %v", r.ReviewerULIDs, r.ReviewerOverrides)
	}
	if r := load("R1"); !slices.Equal(r.ReviewerULIDs, []string{dana}) {
		t.Fatalf("R1 lost dana: %v", r.ReviewerULIDs)
	}

	// Reset: R2 follows the stack again.
	if code, _ := edit("DELETE", base+"R2/reviewer-overrides", ""); code != 200 {
		t.Fatalf("reset = %d", code)
	}
	if r := load("R2"); !slices.Equal(r.ReviewerULIDs, []string{dana}) || len(r.ReviewerOverrides) != 0 {
		t.Fatalf("R2 after reset = %v %v", r.ReviewerULIDs, r.ReviewerOverrides)
	}

	// Stack removal takes dana off both.
	if code, out := edit("DELETE", base+"R1/reviewers/"+dana, `{"scope":"stack"}`); code != 200 || len(out.Changed) != 2 {
		t.Fatalf("stack remove = %d %+v", code, out)
	}

	if code, _ := edit("POST", base+"R1/reviewers", `{"reviewer":"nobody-here","scope":"stack"}`); code != http.StatusNotFound {
		t.Fatalf("unknown reviewer = %d; want 404", code)
	}
	if code, _ := edit("POST", base+"R1/reviewers", `{"reviewer":"owners","scope":"everything"}`); code != http.StatusBadRequest {
		t.Fatalf("bad scope = %d; want 400", code)
	}
}

func TestMeReviewerScope(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	// The scope lives in the app database, which newTestServer does not
	// hand the server: give it one holding the tester.
	tester, ok := srv.users.ByHandle(context.Background(), "tester")
	if !ok || tester == nil {
		t.Fatal("no tester")
	}
	srv.sqlDB = dbtest.Open(t)
	if err := users.NewPostgresStore(srv.sqlDB).Add(context.Background(), *tester); err != nil {
		t.Fatal(err)
	}
	scope := func() string {
		res := authedGet(t, ts.URL+"/api/v1/me")
		defer res.Body.Close()
		var me struct {
			Scope string `json:"reviewer_scope"`
		}
		_ = json.NewDecoder(res.Body).Decode(&me)
		return me.Scope
	}
	if got := scope(); got != "stack" {
		t.Fatalf("default scope = %q; want stack", got)
	}
	if res := authedDo(t, "PUT", ts.URL+"/api/v1/me/reviewer-scope", `{"scope":"review"}`, "test-token"); res.StatusCode != 200 {
		t.Fatalf("PUT = %d", res.StatusCode)
	}
	if got := scope(); got != "review" {
		t.Fatalf("scope = %q; want review", got)
	}
	if res := authedDo(t, "PUT", ts.URL+"/api/v1/me/reviewer-scope", `{"scope":"all"}`, "test-token"); res.StatusCode != 400 {
		t.Fatalf("bad PUT = %d; want 400", res.StatusCode)
	}
}
