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
	Workflow       string   `json:"workflow"`
	Checks         []string `json:"checks"`
	AlreadyStarted bool     `json:"already_started"`
}

func postChecksRun(t *testing.T, f dispatchLandFixture) (int, checksRunResponse, landErr) {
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

// runChecksCaps reads R1's run-checks capabilities as the tester sees them.
func runChecksCaps(t *testing.T, f dispatchLandFixture) (canRun, started bool) {
	t.Helper()
	res := doAuthGET(t, f.ts, "/api/v1/repos/tester/demo/reviews/R1", "test-token")
	defer res.Body.Close()
	var out struct {
		Capabilities struct {
			CanRunChecks  bool `json:"can_run_checks"`
			ChecksStarted bool `json:"checks_started"`
		} `json:"capabilities"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Capabilities.CanRunChecks, out.Capabilities.ChecksStarted
}

// Run checks starts the dispatch workflow on the top review's branch and
// answers 202 with the tip; asking again within the window starts nothing.
// The review's capabilities offer it, and then say it was started.
func TestReviewsChecksRun(t *testing.T) {
	t.Parallel()
	f := seedDispatchLand(t, dispatchPolicy)
	if canRun, started := runChecksCaps(t, f); !canRun || started {
		t.Fatalf("before: can_run_checks=%v checks_started=%v; want offered, not started", canRun, started)
	}
	status, out, e := postChecksRun(t, f)
	if status != http.StatusAccepted {
		t.Fatalf("checks/run = %d %+v", status, e)
	}
	if out.ReviewID != "R1" || out.TipSHA != f.tip || out.Branch != "feat" || out.Workflow != "ci.yml" || out.AlreadyStarted || len(out.Checks) != 1 {
		t.Fatalf("response = %+v", out)
	}
	if got := readDispatches(t, f.actions); got != "ci.yml feat\n" {
		t.Fatalf("dispatches = %q", got)
	}
	if canRun, started := runChecksCaps(t, f); !canRun || !started {
		t.Fatalf("after: can_run_checks=%v checks_started=%v; want both", canRun, started)
	}
	if status, out, _ := postChecksRun(t, f); status != http.StatusAccepted || !out.AlreadyStarted {
		t.Fatalf("again = %d %+v; want 202 already_started", status, out)
	}
	if got := readDispatches(t, f.actions); got != "ci.yml feat\n" {
		t.Fatalf("asking again dispatched: %q", got)
	}
}

// Run checks refuses, and the capability is off, when the policy names no
// workflow, the review is not its branch's head, or GitHub's copy of the
// branch is behind.
func TestReviewsChecksRunRefusals(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		pol   string
		setup func(t *testing.T, f dispatchLandFixture)
		code  string
	}{
		{name: "no dispatch", pol: "[checks]\nrequired = [\"ci\"]\n", code: "checks_dispatch_off"},
		{name: "not the branch head", pol: dispatchPolicy, code: "not_branch_head", setup: func(t *testing.T, f dispatchLandFixture) {
			head := commitFile(t, f.bare, f.tip, "b.txt", "b\n")
			mustUpdateRef(t, f.bare, "refs/heads/feat", head)
		}},
		{name: "GitHub behind", pol: dispatchPolicy, code: "mirror_stale", setup: func(t *testing.T, f dispatchLandFixture) {
			setGitHubFeat(t, f.srv, "0000000000000000000000000000000000000001")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := seedDispatchLand(t, tt.pol)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			if status, _, e := postChecksRun(t, f); status != 409 || e.Code != tt.code {
				t.Fatalf("checks/run = %d %+v; want 409 %s", status, e, tt.code)
			}
			if got := readDispatches(t, f.actions); got != "" {
				t.Fatalf("dispatches = %q; want none", got)
			}
			if tt.code != "not_branch_head" {
				if canRun, _ := runChecksCaps(t, f); canRun {
					t.Fatal("can_run_checks offered")
				}
			}
		})
	}
}
