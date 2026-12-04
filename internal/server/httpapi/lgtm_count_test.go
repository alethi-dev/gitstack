package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
)

// The stack view's lgtm_count is what the landing policy counts: a
// non-member's LGTM is shown on the review but counted apart, in
// non_member_lgtm_count, never in the count that drives status.
func TestLGTMCountMatchesThePolicy(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	count := func() (int, int) {
		res := doAuthGET(t, d.ts, "/api/v1/repos/acme/site/branches/stack/manifest?signals=1", aliceToken)
		defer res.Body.Close()
		var body struct {
			Reviews []struct {
				ReviewID   string `json:"review_id"`
				LGTMs      *int   `json:"lgtm_count"`
				NonMembers *int   `json:"non_member_lgtm_count"`
			} `json:"reviews"`
		}
		if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		for _, r := range body.Reviews {
			if r.ReviewID == "R2" && r.LGTMs != nil {
				n := 0
				if r.NonMembers != nil {
					n = *r.NonMembers
				}
				return *r.LGTMs, n
			}
		}
		t.Fatalf("no R2 signals in %+v", body)
		return 0, 0
	}
	before, _ := count()
	if status, code := d.post(t, "/reviews/R2/submit", `{"verdict":"lgtm","ops":[]}`, eveToken); status != http.StatusOK {
		t.Fatalf("eve LGTM = %d %s", status, code)
	}
	after, nonMembers := count()
	if after != before || nonMembers != 1 {
		t.Errorf("after a non-member LGTM: lgtm_count %d (was %d), non_member_lgtm_count %d; want %d and 1", after, before, nonMembers, before)
	}
}
