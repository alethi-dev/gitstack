package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

type checksRunResponse struct {
	ReviewID       string   `json:"review_id"`
	TipSHA         string   `json:"tip_sha"`
	Branch         string   `json:"branch"`
	Checks         []string `json:"checks"`
	AlreadyStarted bool     `json:"already_started"`
}

func postChecksRun(t *testing.T, f checksLandFixture) (int, checksRunResponse, landErr) {
	t.Helper()
	res := doAuthPOST(t, f.ts, "/api/v1/repos/tester/demo/reviews/R1/checks/run", `{}`, "test-token")
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out checksRunResponse
	var env struct {
		Error landErr `json:"error"`
	}
	if res.StatusCode == http.StatusAccepted {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
	} else if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return res.StatusCode, out, env.Error
}

// Without a builder Run checks is refused and not offered: policy.star's
// checks are asked of builders only.
func TestReviewsChecksRunWithoutBuilder(t *testing.T) {
	t.Parallel()
	f := seedChecksLand(t, ciCheckPolicy)
	if status, _, e := postChecksRun(t, f); status != 409 || e.Code != "ci_unavailable" {
		t.Fatalf("checks/run = %d %+v; want 409 ci_unavailable", status, e)
	}
	res := doAuthGET(t, f.ts, "/api/v1/repos/tester/demo/reviews/R1", "test-token")
	defer res.Body.Close()
	var out struct {
		Capabilities struct {
			CanRunChecks bool `json:"can_run_checks"`
		} `json:"capabilities"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Capabilities.CanRunChecks {
		t.Fatal("can_run_checks offered without a builder")
	}
}
