package httpapi

import (
	"context"
	"errors"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// fakeChecksReader implements only ChecksForCommits; every other method of
// githubinbound.Reader is the embedded nil interface and panics if called,
// which is fine because checksAllowLand touches nothing else.
type fakeChecksReader struct {
	githubinbound.Reader
	checks map[string][]githubinbound.Check
	err    error
}

func TestCanSkipChecks(t *testing.T) {
	t.Parallel()
	rec := &registry.Repo{OwnerULID: "owner", OwnerCollabs: []string{"collab"}}
	for _, tt := range []struct {
		name string
		user *users.User
		want bool
	}{
		{"nil", nil, false}, {"writer", &users.User{ULID: "writer"}, false},
		{"owner", &users.User{ULID: "owner"}, true}, {"owner collaborator", &users.User{ULID: "collab"}, true},
		{"site admin", &users.User{ULID: "admin", IsAdmin: true}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := canSkipChecks(rec, tt.user); got != tt.want {
				t.Fatalf("got %v want %v", got, tt.want)
			}
		})
	}
}

func (f fakeChecksReader) ChecksForCommits(_ context.Context, _, _ string, shas []string) (map[string][]githubinbound.Check, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := map[string][]githubinbound.Check{}
	for _, s := range shas {
		if cs, ok := f.checks[s]; ok {
			out[s] = cs
		}
	}
	return out, nil
}

func reviewAtTip(id, tip string) *store.Review {
	r := &store.Review{ReviewID: id}
	if tip != "" {
		r.Patchsets = []store.Patchset{{Num: 1, TipSHA: tip}}
	}
	return r
}

var (
	checkSuccess = githubinbound.Check{CheckName: "build", Kind: "check_run", Status: "completed", Conclusion: "success"}
	checkPending = githubinbound.Check{CheckName: "test", Kind: "check_run", Status: "in_progress"}
	checkFailure = githubinbound.Check{CheckName: "lint", Kind: "check_run", Status: "completed", Conclusion: "failure"}
)

func TestChecksAllowLand(t *testing.T) {
	t.Parallel()
	plan := &landing.Plan{Landing: []*store.Review{reviewAtTip("R1", "sha1")}}
	buildPolicy := checkpolicy.Policy{Enabled: true, Required: []string{"build"}}

	t.Run("nil reader allows (no github inbound configured)", func(t *testing.T) {
		if lerr := checksAllowLand(context.Background(), nil, checkpolicy.Policy{}, "ns", "name", plan); lerr != nil {
			t.Fatalf("nil reader should allow, got %+v", lerr)
		}
	})

	t.Run("nil reader blocks when explicitly enabled", func(t *testing.T) {
		lerr := checksAllowLand(context.Background(), nil, buildPolicy, "ns", "name", plan)
		if lerr == nil || lerr.Code != "checks_missing" {
			t.Fatalf("got %+v", lerr)
		}
	})

	t.Run("no checks for enabled policy blocks missing", func(t *testing.T) {
		r := fakeChecksReader{checks: map[string][]githubinbound.Check{}}
		lerr := checksAllowLand(context.Background(), ghCheckReader{r}, buildPolicy, "ns", "name", plan)
		if lerr == nil || lerr.Code != "checks_missing" {
			t.Fatalf("no checks should block missing, got %+v", lerr)
		}
	})

	t.Run("all success allows", func(t *testing.T) {
		r := fakeChecksReader{checks: map[string][]githubinbound.Check{"sha1": {checkSuccess, checkSuccess}}}
		if lerr := checksAllowLand(context.Background(), ghCheckReader{r}, buildPolicy, "ns", "name", plan); lerr != nil {
			t.Fatalf("success should allow, got %+v", lerr)
		}
	})

	t.Run("pending blocks checks_pending", func(t *testing.T) {
		r := fakeChecksReader{checks: map[string][]githubinbound.Check{"sha1": {checkSuccess, checkPending}}}
		lerr := checksAllowLand(context.Background(), ghCheckReader{r}, checkpolicy.Policy{Enabled: true, Required: []string{"build", "test"}}, "ns", "name", plan)
		if lerr == nil || lerr.Code != "checks_pending" || lerr.Status != 409 {
			t.Fatalf("pending should block checks_pending, got %+v", lerr)
		}
	})

	t.Run("failure blocks checks_failed", func(t *testing.T) {
		r := fakeChecksReader{checks: map[string][]githubinbound.Check{"sha1": {checkFailure}}}
		lerr := checksAllowLand(context.Background(), ghCheckReader{r}, checkpolicy.Policy{Enabled: true, Required: []string{"lint"}}, "ns", "name", plan)
		if lerr == nil || lerr.Code != "checks_failed" {
			t.Fatalf("failure should block checks_failed, got %+v", lerr)
		}
	})

	// The production case: a dispatched run cancelled the push run on the
	// same tip. Cancelled is no result, never checks_failed.
	cancelled := func(name string, id int64) githubinbound.Check {
		return githubinbound.Check{CheckName: name, GitHubID: id, Kind: "check_run", Status: "completed", Conclusion: "cancelled"}
	}
	bothPolicy := checkpolicy.Policy{Enabled: true, Required: []string{"build-and-test", "lint"}}

	t.Run("only cancelled blocks checks_missing, not checks_failed", func(t *testing.T) {
		r := fakeChecksReader{checks: map[string][]githubinbound.Check{"sha1": {cancelled("build-and-test", 1), cancelled("lint", 2)}}}
		lerr := checksAllowLand(context.Background(), ghCheckReader{r}, bothPolicy, "ns", "name", plan)
		if lerr == nil || lerr.Code != "checks_missing" {
			t.Fatalf("cancelled checks should block checks_missing, got %+v", lerr)
		}
		want := []string{"build-and-test", "lint"}
		if !reflect.DeepEqual(lerr.Details["checks"], want) || !reflect.DeepEqual(lerr.Details["no_result"], want) {
			t.Fatalf("details = %+v; want checks and no_result %v", lerr.Details, want)
		}
	})

	t.Run("cancelled superseded by a running run blocks checks_pending", func(t *testing.T) {
		r := fakeChecksReader{checks: map[string][]githubinbound.Check{"sha1": {
			cancelled("build-and-test", 1), cancelled("lint", 2),
			{CheckName: "build-and-test", GitHubID: 3, Kind: "check_run", Status: "in_progress"},
			{CheckName: "lint", GitHubID: 4, Kind: "check_run", Status: "queued"},
		}}}
		lerr := checksAllowLand(context.Background(), ghCheckReader{r}, bothPolicy, "ns", "name", plan)
		if lerr == nil || lerr.Code != "checks_pending" {
			t.Fatalf("want checks_pending, got %+v", lerr)
		}
	})

	t.Run("cancelled superseded by success allows", func(t *testing.T) {
		r := fakeChecksReader{checks: map[string][]githubinbound.Check{"sha1": {
			cancelled("build-and-test", 1), cancelled("lint", 2),
			{CheckName: "build-and-test", GitHubID: 3, Kind: "check_run", Status: "completed", Conclusion: "success"},
			{CheckName: "lint", GitHubID: 4, Kind: "check_run", Status: "completed", Conclusion: "success"},
		}}}
		if lerr := checksAllowLand(context.Background(), ghCheckReader{r}, bothPolicy, "ns", "name", plan); lerr != nil {
			t.Fatalf("want land allowed, got %+v", lerr)
		}
	})

	t.Run("cancelled superseded by failure blocks checks_failed", func(t *testing.T) {
		r := fakeChecksReader{checks: map[string][]githubinbound.Check{"sha1": {
			cancelled("build-and-test", 1), cancelled("lint", 2),
			{CheckName: "build-and-test", GitHubID: 3, Kind: "check_run", Status: "completed", Conclusion: "failure"},
			{CheckName: "lint", GitHubID: 4, Kind: "check_run", Status: "completed", Conclusion: "success"},
		}}}
		lerr := checksAllowLand(context.Background(), ghCheckReader{r}, bothPolicy, "ns", "name", plan)
		if lerr == nil || lerr.Code != "checks_failed" || !reflect.DeepEqual(lerr.Details["checks"], []string{"build-and-test"}) {
			t.Fatalf("want checks_failed on build-and-test, got %+v", lerr)
		}
	})

	t.Run("blocks on the offending review in a multi-review plan", func(t *testing.T) {
		multi := &landing.Plan{Landing: []*store.Review{
			reviewAtTip("R1", "shaA"),
			reviewAtTip("R2", "shaB"),
		}}
		r := fakeChecksReader{checks: map[string][]githubinbound.Check{
			"shaA": {checkSuccess},
			"shaB": {checkPending},
		}}
		lerr := checksAllowLand(context.Background(), ghCheckReader{r}, checkpolicy.Policy{Enabled: true, Required: []string{"test"}}, "ns", "name", multi)
		if lerr == nil || lerr.Code != "checks_pending" {
			t.Fatalf("expected checks_pending, got %+v", lerr)
		}
		if got := lerr.Details["review_id"]; got != "R2" {
			t.Fatalf("expected blocker to name R2, got %v", got)
		}
	})

	t.Run("bare lower boundary refuses and identifies tested upper boundary", func(t *testing.T) {
		barePlan := &landing.Plan{
			Landing: []*store.Review{reviewAtTip("R1", "shaA")},
			Uppers:  []*store.Review{reviewAtTip("R2", "shaB")},
		}
		r := fakeChecksReader{checks: map[string][]githubinbound.Check{
			"shaB": {checkSuccess},
		}}
		lerr := checksAllowLand(context.Background(), ghCheckReader{r}, buildPolicy, "ns", "name", barePlan)
		if lerr == nil || lerr.Code != "checks_missing" {
			t.Fatalf("bare lower boundary should refuse, got %+v", lerr)
		}
		if got := lerr.Details["review_id"]; got != "R1" {
			t.Fatalf("review_id = %v; want R1", got)
		}
		if got := lerr.Details["tested_boundary_review_id"]; got != "R2" {
			t.Fatalf("tested boundary = %v; want R2", got)
		}
	})

	t.Run("explicit upper boundary lands the prefix after one exact-tip check", func(t *testing.T) {
		explicitUpper := &landing.Plan{Landing: []*store.Review{
			reviewAtTip("R1", "shaA"),
			reviewAtTip("R2", "shaB"),
		}}
		r := fakeChecksReader{checks: map[string][]githubinbound.Check{
			"shaB": {checkSuccess},
		}}
		if lerr := checksAllowLand(context.Background(), ghCheckReader{r}, buildPolicy, "ns", "name", explicitUpper); lerr != nil {
			t.Fatalf("explicit tested upper should allow its prefix, got %+v", lerr)
		}
	})

	t.Run("stack submit uses the same top boundary for the complete plan", func(t *testing.T) {
		stackPlan := &landing.Plan{Landing: []*store.Review{
			reviewAtTip("R1", "shaA"),
			reviewAtTip("R2", "shaB"),
		}}
		r := fakeChecksReader{checks: map[string][]githubinbound.Check{
			"shaA": {checkFailure}, // lower tips are deliberately not evaluated
			"shaB": {checkSuccess},
		}}
		if lerr := checksAllowLand(context.Background(), ghCheckReader{r}, buildPolicy, "ns", "name", stackPlan); lerr != nil {
			t.Fatalf("stack should check only its top exact boundary, got %+v", lerr)
		}
	})

	t.Run("review with no patchsets is skipped", func(t *testing.T) {
		noPS := &landing.Plan{Landing: []*store.Review{reviewAtTip("R1", "")}}
		r := fakeChecksReader{checks: map[string][]githubinbound.Check{}}
		if lerr := checksAllowLand(context.Background(), ghCheckReader{r}, buildPolicy, "ns", "name", noPS); lerr != nil {
			t.Fatalf("no-patchset review should be skipped, got %+v", lerr)
		}
	})

	t.Run("read error fails closed with 500", func(t *testing.T) {
		r := fakeChecksReader{err: errors.New("db down")}
		lerr := checksAllowLand(context.Background(), ghCheckReader{r}, buildPolicy, "ns", "name", plan)
		if lerr == nil || lerr.Status != 500 || lerr.Code != "checks_state" {
			t.Fatalf("read error should fail closed 500 checks_state, got %+v", lerr)
		}
	})
}

func TestDecorateCheckCapabilityUsesExactTip(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	bare := repotest.Path(root, "ns", "repo")
	base, tip, _, _ := seedTwoCommits(t, bare)
	policyTip := commitChecksPolicy(t, bare, base, `["build"]`)
	mustUpdateRef(t, bare, "refs/heads/main", policyTip)
	rev := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip)
	if _, err := storetest.SaveReview(context.Background(), bare, rev, ""); err != nil {
		t.Fatal(err)
	}
	rec := &registry.Repo{ID: repotest.ID("ns", "repo"), Namespace: "ns", Name: "repo", DefaultBranch: "main", GitHubLink: registry.GitHubLink{Owner: "ns", Repo: "repo", InstallationID: 1, MirrorEnabled: true}}
	db := dbtest.Open(t)
	rps := registry.NewSQLiteStore(db)
	if err := rps.Create(context.Background(), *rec); err != nil {
		t.Fatal(err)
	}
	gh := githubinbound.NewSQLiteStore(db)
	if err := gh.UpsertCheck(context.Background(), githubinbound.Check{Namespace: "ns", Name: "repo", CommitSHA: "stale", CheckName: "build", Status: "completed", Conclusion: "success"}); err != nil {
		t.Fatal(err)
	}
	if err := gh.UpsertCheck(context.Background(), githubinbound.Check{Namespace: "ns", Name: "repo", CommitSHA: tip, CheckName: "build", Status: "in_progress"}); err != nil {
		t.Fatal(err)
	}
	if err := gh.UpsertCheck(context.Background(), githubinbound.Check{Namespace: "ns", Name: "repo", CommitSHA: tip, CheckName: "lint", GitHubID: 2, Status: "completed", Conclusion: "success"}); err != nil {
		t.Fatal(err)
	}
	srv := withLocalGit(&Server{cfg: &config.Config{RepoRoot: root}, ghInbound: gh, checks: ghCheckReader{gh}})
	agg := &aggregate.Aggregate{ReviewID: "R1", PositionInStack: 1, Status: store.StatusOpen,
		Patchsets: []aggregate.Patchset{{Num: 1, TipSHA: tip}}, Manifest: &manifest.Manifest{Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}}, Capabilities: aggregate.Capabilities{CanLand: true}}
	// The policy.star's check("build"), as aggChecksPolicy reads it.
	policy := checkpolicy.NewPolicy(true, []string{"build"})
	if _, err := srv.decorateCheckCapability(context.Background(), rec, policy, agg, checks.BuilderRequests{}); err != nil {
		t.Fatal(err)
	}
	if agg.Capabilities.CanLand || agg.Capabilities.LandBlockedBy == nil || *agg.Capabilities.LandBlockedBy != "checks_pending" {
		t.Fatalf("capabilities = %+v", agg.Capabilities)
	}
	// The bar's summary comes from the same exact-tip read: the required
	// check counts, the optional one is listed apart.
	want := &aggregate.Checks{
		State:    "pending",
		Required: []aggregate.CheckRow{{Name: "build", State: aggregate.CheckRunning}},
		Optional: []aggregate.CheckRow{{Name: "lint", State: aggregate.CheckPassing}},
	}
	if !reflect.DeepEqual(agg.Checks, want) {
		t.Fatalf("checks = %+v, want %+v", agg.Checks, want)
	}
}

// A lane's required checks are judged as any stack's, and missing ones
// refuse with checks_missing marked lane: the land's own CI run
// (startLaneCI) is the remedy, never a mirror resync, a dispatch on the
// lane's branch or gs review ci.
func TestChecksAllowLandLane(t *testing.T) {
	t.Parallel()
	lane := reviewAtTip("R1", "sha1")
	lane.BranchName = "@01HPABCDEFGHJKMNPQRSTVWXYZ/fix"
	plan := &landing.Plan{Landing: []*store.Review{lane}}
	policy := checkpolicy.Policy{Enabled: true, Required: []string{"build"}}
	lerr := checksAllowLand(context.Background(), ghCheckReader{fakeChecksReader{checks: map[string][]githubinbound.Check{}}}, policy, "ns", "name", plan)
	if lerr == nil || lerr.Code != "checks_missing" || lerr.Details["lane"] != true {
		t.Fatalf("missing checks on a lane = %+v; want checks_missing marked lane", lerr)
	}
	ok := fakeChecksReader{checks: map[string][]githubinbound.Check{"sha1": {checkSuccess}}}
	if lerr := checksAllowLand(context.Background(), ghCheckReader{ok}, policy, "ns", "name", plan); lerr != nil {
		t.Errorf("a lane tip whose checks passed must land, got %+v", lerr)
	}
	failed := fakeChecksReader{checks: map[string][]githubinbound.Check{"sha1": {{CheckName: "build", Kind: "check_run", Status: "completed", Conclusion: "failure"}}}}
	if lerr := checksAllowLand(context.Background(), ghCheckReader{failed}, policy, "ns", "name", plan); lerr == nil || lerr.Code != "checks_failed" {
		t.Errorf("failed checks on a lane = %+v; want checks_failed", lerr)
	}
}
