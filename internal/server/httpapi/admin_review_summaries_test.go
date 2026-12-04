package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The summary check endpoint runs the check the server was given, with
// the fix asked for, and names each drifted review's repo.
func TestAdminReviewSummaryCheck(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	var asked []bool
	srv.WithReviewSummaryCheck(func(_ context.Context, fix bool) (store.SummaryCheck, error) {
		asked = append(asked, fix)
		return store.SummaryCheck{Repos: 1, Reviews: 2, Fixed: fix, Drift: []store.SummaryDrift{
			{Repo: repotest.ID("acme", "api"), ReviewID: "R2", Got: &store.SummaryState{OpsSeq: 3}},
		}}, nil
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	for _, body := range []string{``, `{"fix":true}`} {
		res := doAuthPOST(t, ts, "/api/v1/admin/review-summaries/check", body, adminToken)
		var rep store.SummaryCheck
		if err := json.NewDecoder(res.Body).Decode(&rep); err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK || len(rep.Drift) != 1 || rep.Drift[0].Name != "acme/api" {
			t.Errorf("%q: %d %+v; want 200 with R2 of acme/api", body, res.StatusCode, rep)
		}
	}
	if len(asked) != 2 || asked[0] || !asked[1] {
		t.Errorf("checks asked with fix = %v, want [false true]", asked)
	}
	res := doAuthPOST(t, ts, "/api/v1/admin/review-summaries/check", ``, bobToken)
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("as a non-admin: %d, want 403", res.StatusCode)
	}
}
