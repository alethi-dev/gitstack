package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// dispatchPolicy requires the ci check and has GitStack start ci.yml.
const dispatchPolicy = "[checks]\nrequired = [\"ci\"]\ndispatch = \"ci.yml\"\n"

type dispatchLandFixture struct {
	ts      *httptest.Server
	srv     *Server
	gh      githubinbound.Store
	am      *automerge.Store
	bare    string
	tip     string
	actions string
}

// seedDispatchLand builds tester/demo with policy (a policy.toml body) on
// main and one review, R1, on feat. R1's tip is feat's head, and GitHub's
// copy of feat is at it.
func seedDispatchLand(t *testing.T, policy string) dispatchLandFixture {
	t.Helper()
	ts, srv, gh, am := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	policyBase := commitFile(t, bare, base, ".gitstack/policy.toml", policy)
	mustUpdateRef(t, bare, "refs/heads/main", policyBase)
	tip := commitFile(t, bare, policyBase, "a.txt", "a\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, policyBase, tip)
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, bare, "refs/heads/feat", tip)
	writeServerManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: tip, Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}})
	_, actions := dispatchTestRepo(t, srv, tip)
	return dispatchLandFixture{ts: ts, srv: srv, gh: gh, am: am, bare: bare, tip: tip, actions: actions}
}

// landErr is a refusal's code, message and details.
type landErr struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

func postLand(t *testing.T, f dispatchLandFixture, body string) (int, landErr) {
	t.Helper()
	res := doAuthPOST(t, f.ts, "/api/v1/repos/tester/demo/reviews/R1/land", body, "test-token")
	defer res.Body.Close()
	var env struct {
		Error landErr `json:"error"`
	}
	if res.StatusCode != http.StatusOK {
		if err := json.NewDecoder(res.Body).Decode(&env); err != nil {
			t.Fatal(err)
		}
	}
	return res.StatusCode, env.Error
}

// A land whose boundary never had its required checks run starts them on
// the branch and is refused checks_started; asking again starts nothing
// new. Once the run reports, pending and passing checks gate as before.
func TestLandStartsMissingChecks(t *testing.T) {
	t.Parallel()
	f := seedDispatchLand(t, dispatchPolicy)
	status, e := postLand(t, f, `{}`)
	if status != 409 || e.Code != "checks_started" {
		t.Fatalf("land = %d %+v; want 409 checks_started", status, e)
	}
	if e.Message != "required checks had not run on this commit; started them" ||
		e.Details["review_id"] != "R1" || e.Details["tip_sha"] != f.tip ||
		!reflect.DeepEqual(e.Details["checks"], []any{"ci"}) ||
		!strings.Contains(e.Details["required_action"].(string), "wait for the checks to pass") {
		t.Fatalf("refusal = %+v", e)
	}
	if got := readDispatches(t, f.actions); got != "ci.yml feat\n" {
		t.Fatalf("dispatches = %q; want ci.yml on feat", got)
	}

	if status, e := postLand(t, f, `{}`); status != 409 || e.Code != "checks_started" {
		t.Fatalf("second land = %d %+v; want checks_started again", status, e)
	}
	if got := readDispatches(t, f.actions); got != "ci.yml feat\n" {
		t.Fatalf("second land dispatched again: %q", got)
	}

	if err := f.gh.UpsertCheck(context.Background(), githubinbound.Check{Namespace: "tester", Name: "demo", CommitSHA: f.tip,
		CheckName: "ci", Kind: "check_run", Status: "in_progress", UpdatedAt: "2026-10-18T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if status, e := postLand(t, f, `{}`); status != 409 || e.Code != "checks_pending" {
		t.Fatalf("running checks: land = %d %+v; want checks_pending", status, e)
	}
	seedCheck(t, f.gh, "tester", "demo", f.tip, "success", "2026-10-18T01:00:00Z")
	if status, e := postLand(t, f, `{}`); status != 200 {
		t.Fatalf("green checks: land = %d %+v; want 200", status, e)
	}
}

// A dispatch GitHub refuses is the land's answer, with GitHub's reason.
func TestLandReportsRefusedDispatch(t *testing.T) {
	t.Parallel()
	f := seedDispatchLand(t, dispatchPolicy)
	if err := os.MkdirAll(f.actions, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.actions, "forbidden"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	status, e := postLand(t, f, `{}`)
	if status != 409 || e.Code != "checks_dispatch_failed" || !strings.Contains(e.Message, "Actions read and write") {
		t.Fatalf("land = %d %+v; want checks_dispatch_failed naming the permission", status, e)
	}
}

// Without a dispatch workflow, with GitHub's copy of the branch behind, or
// with the branch head past the boundary, nothing is started and the land
// is refused checks_missing as before.
func TestLandMissingChecksWithoutDispatch(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		setup func(t *testing.T, f dispatchLandFixture)
		pol   string
	}{
		{name: "no dispatch", pol: "[checks]\nrequired = [\"ci\"]\n"},
		{name: "GitHub behind", pol: dispatchPolicy, setup: func(t *testing.T, f dispatchLandFixture) {
			setGitHubFeat(t, f.srv, "0000000000000000000000000000000000000001")
		}},
		{name: "uncovered commit above", pol: dispatchPolicy, setup: func(t *testing.T, f dispatchLandFixture) {
			head := commitFile(t, f.bare, f.tip, "b.txt", "b\n")
			mustUpdateRef(t, f.bare, "refs/heads/feat", head)
			setGitHubFeat(t, f.srv, head)
		}},
		{name: "some checks reported", pol: "[checks]\nrequired = [\"ci\", \"lint\"]\ndispatch = \"ci.yml\"\n", setup: func(t *testing.T, f dispatchLandFixture) {
			seedCheck(t, f.gh, "tester", "demo", f.tip, "success", "2026-10-18T01:00:00Z")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := seedDispatchLand(t, tt.pol)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			if status, e := postLand(t, f, `{}`); status != 409 || e.Code != "checks_missing" {
				t.Fatalf("land = %d %+v; want checks_missing", status, e)
			}
			if got := readDispatches(t, f.actions); got != "" {
				t.Fatalf("dispatches = %q; want none", got)
			}
		})
	}
}

// Automerge starts the checks a stack's head never had, once however often
// it is evaluated, and lands the stack when they pass.
func TestAutomergeStartsMissingChecks(t *testing.T) {
	t.Parallel()
	f := seedDispatchLand(t, dispatchPolicy)
	ctx := context.Background()
	if err := f.am.SetEnabled(ctx, "tester", "demo", "feat", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	f.srv.evaluateAutomerge(ctx, "tester", "demo", "feat")
	f.srv.evaluateAutomerge(ctx, "tester", "demo", "feat")
	if got := readDispatches(t, f.actions); got != "ci.yml feat\n" {
		t.Fatalf("dispatches = %q; want one ci.yml on feat", got)
	}
	if got := reviewStatus(t, f.bare, "R1"); got != store.StatusOpen {
		t.Fatalf("R1 is %s before its checks ran", got)
	}
	seedCheck(t, f.gh, "tester", "demo", f.tip, "success", "2026-10-18T01:00:00Z")
	f.srv.evaluateAutomerge(ctx, "tester", "demo", "feat")
	if got := reviewStatus(t, f.bare, "R1"); got != store.StatusLanded {
		t.Fatalf("R1 is %s after its checks passed; want landed", got)
	}
}

// reviewChecks is R1's check summary from the review API: its state and
// each required row's state by name.
func reviewChecks(t *testing.T, f dispatchLandFixture) (string, map[string]string) {
	t.Helper()
	res := doAuthGET(t, f.ts, "/api/v1/repos/tester/demo/reviews/R1", "test-token")
	defer res.Body.Close()
	var agg struct {
		Checks *struct {
			State    string `json:"state"`
			Required []struct {
				Name  string `json:"name"`
				State string `json:"state"`
			} `json:"required"`
		} `json:"checks"`
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET review = %d", res.StatusCode)
	}
	if err := json.NewDecoder(res.Body).Decode(&agg); err != nil {
		t.Fatal(err)
	}
	if agg.Checks == nil {
		t.Fatal("review has no check summary")
	}
	rows := map[string]string{}
	for _, r := range agg.Checks.Required {
		rows[r.Name] = r.State
	}
	return agg.Checks.State, rows
}

// upsertCIRun stores one run of the ci check (or name) on f's tip.
func upsertCIRun(t *testing.T, f dispatchLandFixture, name string, id int64, status, conclusion, updated string) {
	t.Helper()
	if err := f.gh.UpsertCheck(context.Background(), githubinbound.Check{Namespace: "tester", Name: "demo", CommitSHA: f.tip,
		CheckName: name, GitHubID: id, Kind: "check_run", Status: status, Conclusion: conclusion, UpdatedAt: updated}); err != nil {
		t.Fatal(err)
	}
}

// The production sequence: the land starts ci.yml on a tip whose push run
// has not reported yet, and the dispatched run cancels the push run. The
// push run's cancelled checks are no result: the land keeps answering
// checks_started without starting a second run (which would cancel the
// first), then checks_pending while the dispatched run works, even when
// the push run's cancellation arrives after the dispatched run started,
// and lands once it passes.
func TestLandCancelledPushRunIsNotAFailure(t *testing.T) {
	t.Parallel()
	f := seedDispatchLand(t, dispatchPolicy)
	if status, e := postLand(t, f, `{}`); status != 409 || e.Code != "checks_started" {
		t.Fatalf("land = %d %+v; want checks_started", status, e)
	}
	upsertCIRun(t, f, "ci", 10, "completed", "cancelled", "2026-10-18T10:00:06Z")
	status, e := postLand(t, f, `{}`)
	if status != 409 || e.Code != "checks_started" || !reflect.DeepEqual(e.Details["checks"], []any{"ci"}) {
		t.Fatalf("cancelled push run: land = %d %+v; want checks_started for ci", status, e)
	}
	if got := readDispatches(t, f.actions); got != "ci.yml feat\n" {
		t.Fatalf("dispatches = %q; want the one run", got)
	}
	// The review's check summary, which gs submit's wait reads, calls the
	// cancelled check not reported.
	if state, rows := reviewChecks(t, f); state != "missing" || rows["ci"] != "missing" {
		t.Fatalf("checks = %s %v; want missing, ci missing", state, rows)
	}

	upsertCIRun(t, f, "ci", 20, "in_progress", "", "2026-10-18T10:00:10Z")
	if state, rows := reviewChecks(t, f); state != "pending" || rows["ci"] != "running" {
		t.Fatalf("checks = %s %v; want pending, ci running", state, rows)
	}
	if status, e := postLand(t, f, `{}`); status != 409 || e.Code != "checks_pending" {
		t.Fatalf("dispatched run working: land = %d %+v; want checks_pending", status, e)
	}
	// A late delivery of the push run's cancellation.
	upsertCIRun(t, f, "ci", 10, "completed", "cancelled", "2026-10-18T10:00:30Z")
	if status, e := postLand(t, f, `{}`); status != 409 || e.Code != "checks_pending" {
		t.Fatalf("late cancellation: land = %d %+v; want checks_pending", status, e)
	}
	upsertCIRun(t, f, "ci", 20, "completed", "success", "2026-10-18T10:05:00Z")
	if status, e := postLand(t, f, `{}`); status != 200 {
		t.Fatalf("dispatched run passed: land = %d %+v; want 200", status, e)
	}
	if got := readDispatches(t, f.actions); got != "ci.yml feat\n" {
		t.Fatalf("dispatches = %q; want the one run", got)
	}
}

// A tip whose required checks have only cancelled runs, or whose missing
// checks all have cancelled runs, never got a result: the land starts the
// checks on it like a tip they never ran on. Once the dispatch window ends
// with nothing running, a land starts them again.
func TestLandStartsChecksOverCancelledRuns(t *testing.T) {
	t.Parallel()
	both := "[checks]\nrequired = [\"ci\", \"lint\"]\ndispatch = \"ci.yml\"\n"
	for _, tt := range []struct {
		name  string
		setup func(t *testing.T, f dispatchLandFixture)
	}{
		{"only cancelled", func(t *testing.T, f dispatchLandFixture) {
			upsertCIRun(t, f, "ci", 10, "completed", "cancelled", "2026-10-18T10:00:06Z")
			upsertCIRun(t, f, "lint", 11, "completed", "cancelled", "2026-10-18T10:00:06Z")
		}},
		{"one passed, one cancelled", func(t *testing.T, f dispatchLandFixture) {
			upsertCIRun(t, f, "ci", 10, "completed", "cancelled", "2026-10-18T10:00:06Z")
			upsertCIRun(t, f, "lint", 11, "completed", "success", "2026-10-18T10:00:03Z")
		}},
		{"one cancelled, one never reported", func(t *testing.T, f dispatchLandFixture) {
			upsertCIRun(t, f, "ci", 10, "completed", "cancelled", "2026-10-18T10:00:06Z")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := seedDispatchLand(t, both)
			tt.setup(t, f)
			if status, e := postLand(t, f, `{}`); status != 409 || e.Code != "checks_started" {
				t.Fatalf("land = %d %+v; want checks_started", status, e)
			}
			if got := readDispatches(t, f.actions); got != "ci.yml feat\n" {
				t.Fatalf("dispatches = %q; want one ci.yml on feat", got)
			}
			// The window ends (as if 10 minutes passed) and the run never
			// reported: the next land starts the checks again.
			rec, ok := f.srv.repos.Get(context.Background(), "tester", "demo")
			if !ok {
				t.Fatal("no repo")
			}
			f.srv.checksStarted.Take(context.Background(), checksDispatchKey(rec, f.tip))
			if status, e := postLand(t, f, `{}`); status != 409 || e.Code != "checks_started" {
				t.Fatalf("land after the window = %d %+v; want checks_started", status, e)
			}
			if got := readDispatches(t, f.actions); got != "ci.yml feat\nci.yml feat\n" {
				t.Fatalf("dispatches = %q; want a second ci.yml after the window", got)
			}
		})
	}
}

// A cancelled check beside one that is still running waits (checks_pending)
// and starts nothing: the running run may yet report the other.
func TestLandCancelledBesideRunningWaits(t *testing.T) {
	t.Parallel()
	f := seedDispatchLand(t, "[checks]\nrequired = [\"ci\", \"lint\"]\ndispatch = \"ci.yml\"\n")
	upsertCIRun(t, f, "ci", 10, "completed", "cancelled", "2026-10-18T10:00:06Z")
	upsertCIRun(t, f, "lint", 21, "queued", "", "2026-10-18T10:00:07Z")
	if status, e := postLand(t, f, `{}`); status != 409 || e.Code != "checks_pending" {
		t.Fatalf("land = %d %+v; want checks_pending", status, e)
	}
	if got := readDispatches(t, f.actions); got != "" {
		t.Fatalf("dispatches = %q; want none", got)
	}
}
