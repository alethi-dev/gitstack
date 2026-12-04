package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func TestCommitReviewLookup(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	srv.cfg.PublicURL = "https://gitstack.example"
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	seedLandableStack(t, bare, base, 2)
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/land", `{}`)
	if res.StatusCode != 200 {
		t.Fatalf("land: status %d: %s", res.StatusCode, errCode(t, res))
	}
	res.Body.Close()
	r2, _, err := storetest.LoadReview(context.Background(), bare, "R2")
	must2(t, err)

	get := func(sha string) (*http.Response, map[string]any) {
		t.Helper()
		res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/commit/"+sha+"/review")
		defer res.Body.Close()
		var body map[string]any
		_ = json.NewDecoder(res.Body).Decode(&body)
		return res, body
	}

	res, body := get(r2.LandedCommitSHA[:12])
	if res.StatusCode != 200 {
		t.Fatalf("lookup R2's landed commit: status %d: %v", res.StatusCode, body)
	}
	rev, _ := body["review"].(map[string]any)
	if body["commit"] != r2.LandedCommitSHA || body["match"] != "landed_commit" ||
		body["url"] != "https://gitstack.example/tester/demo/reviews/R2" ||
		rev["review_id"] != "R2" || rev["status"] != "landed" || rev["title"] != r2.Title {
		t.Errorf("lookup body = %v", body)
	}

	for _, c := range []struct {
		name, sha, code string
		status          int
	}{
		{"pushed straight to main", base, "not_landed", 404},
		{"no such commit", strings.Repeat("e", 40), "commit_not_found", 404},
		{"not hex", "main", "invalid_request", 400},
		{"too short", "abc", "invalid_request", 400},
	} {
		t.Run(c.name, func(t *testing.T) {
			res, body := get(c.sha)
			e, _ := body["error"].(map[string]any)
			if res.StatusCode != c.status || e["code"] != c.code {
				t.Errorf("status %d body %v; want %d %s", res.StatusCode, body, c.status, c.code)
			}
		})
	}

	// The repo is private: a caller without read access learns nothing.
	anon, err := http.Get(ts.URL + "/api/v1/repos/tester/demo/commit/" + r2.LandedCommitSHA + "/review")
	if err != nil {
		t.Fatal(err)
	}
	anon.Body.Close()
	if anon.StatusCode == 200 {
		t.Errorf("anonymous lookup on a private repo = 200; want a refusal")
	}
}
