package httpapi

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestReviewsCreateStackBase pins how review create picks a review's base:
// the first review names it, later reviews inherit it (even without asking),
// and a different or unusable base is refused.
func TestReviewsCreateStackBase(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	for _, b := range []string{"main", "release/1.x", "feature", "other"} {
		if err := writeBareBranch(bare, b); err != nil {
			t.Fatal(err)
		}
	}
	url := ts.URL + "/api/v1/repos/tester/demo/reviews"
	create := func(body string) (int, string) {
		t.Helper()
		res := authedPost(t, url, body)
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	base := func(id string) string {
		t.Helper()
		rev, _, err := storetest.LoadReview(context.Background(), bare, id)
		if err != nil {
			t.Fatal(err)
		}
		return rev.BaseBranch
	}

	if code, body := create(`{"branch":"feature","title":"one","base":"release/1.x"}`); code != 200 {
		t.Fatalf("first create: %d %s", code, body)
	}
	if got := base("R1"); got != "release/1.x" {
		t.Errorf("R1 base = %q, want release/1.x", got)
	}
	if code, body := create(`{"branch":"feature","title":"two"}`); code != 200 {
		t.Fatalf("second create: %d %s", code, body)
	}
	if got := base("R2"); got != "release/1.x" {
		t.Errorf("R2 base = %q, want the stack's release/1.x", got)
	}

	for _, tc := range []struct {
		name, body, want string
	}{
		{"different base on an existing stack", `{"branch":"feature","base":"main"}`, "run gs sync"},
		{"stack on another stack's base", `{"branch":"release/1.x"}`, "base of the open stack on feature"},
		{"missing base", `{"branch":"other","base":"release/9.x"}`, "does not exist"},
		{"own branch", `{"branch":"other","base":"other"}`, "own branch"},
		{"stack branch as base", `{"branch":"other","base":"feature"}`, "open reviews of its own"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body := create(tc.body)
			if code != 409 || !strings.Contains(body, tc.want) {
				t.Errorf("create %s = %d %s; want 409 containing %q", tc.body, code, body, tc.want)
			}
		})
	}
}
