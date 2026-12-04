package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// trialServer is the size-cap git server (alice/demo, private) on the
// hosted service with plans enforced and alice's trial started at start.
func trialServer(t *testing.T, start time.Time) (*Server, *httptest.Server) {
	t.Helper()
	srv, ts := newSizeCapGitTestServer(t, config.LimitsConfig{})
	enforcePlans(t, srv)
	srv.cfg.Hosted = true
	store := billing.NewStore(srv.sqlDB)
	srv.resolver = srv.resolver.WithTrials(store, trialOn)
	if _, err := store.StartTrial(context.Background(), "alice", start); err != nil {
		t.Fatal(err)
	}
	return srv, ts
}

func trialAdvertise(t *testing.T, ts *httptest.Server, service string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", ts.URL+"/alice/demo.git/info/refs?service="+service, nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

var endedTrial = time.Now().Add(-billing.TrialLength - time.Hour)

// An ended trial refuses the push with the /buy link and keeps clone and
// fetch open; making the repo public lifts it on the next push.
func TestTrialEndedRefusesPrivatePush(t *testing.T) {
	t.Parallel()
	_, ts := trialServer(t, endedTrial)
	code, body := trialAdvertise(t, ts, "git-receive-pack")
	if code != http.StatusForbidden {
		t.Fatalf("push advertise = %d; want 403. body=%s", code, body)
	}
	for _, want := range []string{"trial of private repos in alice ended on", "/buy?ns=alice&reason=private_trial", "make the repo public"} {
		if !strings.Contains(body, want) {
			t.Errorf("body = %q; want it to contain %q", body, want)
		}
	}
	if strings.Contains(body, "—") || strings.Contains(body, "over its plan ") {
		t.Errorf("body = %q; want no em dash and no storage wording", body)
	}
	if code, _ := trialAdvertise(t, ts, "git-upload-pack"); code != http.StatusOK {
		t.Fatalf("fetch advertise = %d; want 200", code)
	}
	if res := doAuthPATCH(t, ts, "/api/v1/repos/alice/demo", `{"visibility":"public"}`, aliceToken); res.StatusCode != 200 {
		t.Fatalf("make public = %d; want 200", res.StatusCode)
	}
	if code, body := trialAdvertise(t, ts, "git-receive-pack"); code != http.StatusOK {
		t.Fatalf("push advertise after making it public = %d; want 200. body=%s", code, body)
	}
}

// Buying a plan lifts it as soon as the tier changes.
func TestTrialEndedLiftedByPaying(t *testing.T) {
	t.Parallel()
	srv, ts := trialServer(t, endedTrial)
	if code, _ := trialAdvertise(t, ts, "git-receive-pack"); code != http.StatusForbidden {
		t.Fatalf("push advertise = %d; want 403", code)
	}
	if err := srv.plans.Set(context.Background(), "alice", plans.TierPro); err != nil {
		t.Fatal(err)
	}
	if code, body := trialAdvertise(t, ts, "git-receive-pack"); code != http.StatusOK {
		t.Fatalf("push advertise on pro = %d; want 200. body=%s", code, body)
	}
}

func TestTrialGateLeavesOtherPushesAlone(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		start time.Time
		setup func(*Server)
	}{
		{name: "inside the trial", start: time.Now().Add(-time.Hour)},
		{name: "self-host", start: endedTrial, setup: func(s *Server) { s.cfg.Hosted = false }},
		{name: "enforcement off", start: endedTrial, setup: func(s *Server) { s.cfg.Plans.Enforce = false }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, ts := trialServer(t, tc.start)
			if tc.setup != nil {
				tc.setup(srv)
			}
			if code, body := trialAdvertise(t, ts, "git-receive-pack"); code != http.StatusOK {
				t.Fatalf("push advertise = %d; want 200. body=%s", code, body)
			}
		})
	}
}

// A land on a private repo past its trial is a 402 plan_required naming
// the trial and carrying the /buy link.
func TestTrialEndedRefusesLand(t *testing.T) {
	t.Parallel()
	srv, _ := trialServer(t, endedTrial)
	rec, _ := srv.repos.Get(context.Background(), "alice", "demo")
	alice := aliceUser()
	lerr := srv.landStartGate(context.Background(), rec, &alice, gitserver.LandPlan{})
	if lerr == nil || lerr.Status != http.StatusPaymentRequired || lerr.Code != "plan_required" {
		t.Fatalf("land gate = %+v; want 402 plan_required", lerr)
	}
	if lerr.Details["feature"] != string(plans.FeaturePrivateTrial) ||
		lerr.Details["upgrade_url"] != "/buy?ns=alice&reason=private_trial" || lerr.Details["trial_ended"] == "" {
		t.Errorf("details = %v; want the private_trial feature, its /buy link and the end", lerr.Details)
	}
	if !strings.Contains(lerr.Msg, "trial of private repos in alice ended") {
		t.Errorf("msg = %q; want the trial sentence", lerr.Msg)
	}
	rec.Visibility = registry.VisibilityPublic
	if lerr := srv.landStartGate(context.Background(), rec, &alice, gitserver.LandPlan{}); lerr != nil {
		t.Fatalf("land gate on a public repo = %+v; want nil", lerr)
	}
}

// After the trial, a new private repo (gs repo create and the web create)
// and a public repo turned private are refused with the trial's 402; a
// public create still works.
func TestTrialEndedRefusesPrivateCreates(t *testing.T) {
	t.Parallel()
	_, ts := trialServer(t, endedTrial)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"secret","visibility":"private"}`, aliceToken)
	body := readBody(t, res)
	if res.StatusCode != http.StatusPaymentRequired || !strings.Contains(body, `"plan_required"`) ||
		!strings.Contains(body, "private_trial") ||
		!strings.Contains(body, "trial of private repos in alice ended on") ||
		!strings.Contains(body, "or create the repo public") {
		t.Fatalf("private create = %d %s; want the trial's 402", res.StatusCode, body)
	}
	res = doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site","visibility":"public"}`, aliceToken)
	if res.StatusCode != 200 {
		t.Fatalf("public create = %d %s; want 200", res.StatusCode, readBody(t, res))
	}
	res = doAuthPATCH(t, ts, "/api/v1/repos/alice/site", `{"visibility":"private"}`, aliceToken)
	body = readBody(t, res)
	if res.StatusCode != http.StatusPaymentRequired || !strings.Contains(body, "or keep the repo public") {
		t.Fatalf("flip to private = %d %s; want the trial's 402", res.StatusCode, body)
	}
}

// Inside the trial a private create is allowed, and a namespace's first
// one starts its clock.
func TestPrivateCreateStartsTheTrial(t *testing.T) {
	t.Parallel()
	srv, ts := newSizeCapGitTestServer(t, config.LimitsConfig{})
	enforcePlans(t, srv)
	srv.cfg.Hosted = true
	store := billing.NewStore(srv.sqlDB)
	srv.resolver = srv.resolver.WithTrials(store, trialOn)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"secret","visibility":"private"}`, aliceToken)
	if res.StatusCode != 200 {
		t.Fatalf("private create = %d %s; want 200", res.StatusCode, readBody(t, res))
	}
	if _, ok, err := store.TrialStart(context.Background(), "alice"); err != nil || !ok {
		t.Fatalf("trial start = %v, %v; want the clock started", ok, err)
	}
}

// The import page marks a private GitHub repo as blocked once the
// destination's trial ended, and leaves a public one importable; looking
// never starts a clock.
func TestGitHubImportListingTrialEnded(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	public := ghRepo("alice", "site", 21, 10)
	public.Visibility = registry.VisibilityPublic
	p := &listingProvider{
		insts: []githubapp.UserInstallation{{ID: 1, Account: "alice", AccountType: "User"}},
		repos: map[int64][]githubapp.InstallationRepo{1: {ghRepo("alice", "secret", 20, 10), public}},
	}
	srv := listingServer(t, []users.User{alice}, nil, p)
	enforcePlans(t, srv)
	srv.cfg.Hosted = true
	store := billing.NewStore(srv.sqlDB)
	srv.resolver = srv.resolver.WithTrials(store, trialOn)
	list := func() uiserver.GitHubImportAccount {
		got, err := srv.GitHubImportListing(context.Background(), uiserver.GitHubImportListingRequest{Caller: &alice})
		if err != nil {
			t.Fatal(err)
		}
		return accountByLogin(t, got, "alice")
	}
	if r := repoByName(t, list(), "secret"); r.Blocked != "" {
		t.Fatalf("private repo with no trial yet: %+v; want importable", r)
	}
	if _, ok, _ := store.TrialStart(context.Background(), "alice"); ok {
		t.Fatal("the listing started a clock")
	}
	if _, err := store.StartTrial(context.Background(), "alice", endedTrial); err != nil {
		t.Fatal(err)
	}
	a := list()
	if r := repoByName(t, a, "secret"); r.Blocked != uiserver.ImportRepoTrialEnded {
		t.Errorf("private repo after the trial: %+v; want trial_ended", r)
	}
	if r := repoByName(t, a, "site"); r.Blocked != "" {
		t.Errorf("public repo after the trial: %+v; want importable", r)
	}
}

func readBody(t *testing.T, res *http.Response) string {
	t.Helper()
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A GitHub import of a private repo is refused once the trial ended.
func TestTrialEndedRefusesPrivateImport(t *testing.T) {
	t.Parallel()
	srv, ts, upstreamRoot := importQuotaServer(t, plans.TierFree)
	srv.cfg.GitHubApp.Mode = "local"
	srv.cfg.Hosted = true
	store := billing.NewStore(srv.sqlDB)
	srv.resolver = srv.resolver.WithTrials(store, trialOn)
	if _, err := store.StartTrial(context.Background(), "alice", endedTrial); err != nil {
		t.Fatal(err)
	}
	seedSparseUpstream(t, upstreamRoot, "alice", "small", 1<<10)
	code, body := postImport(t, ts, "alice", "small", aliceToken)
	if code != http.StatusPaymentRequired || !strings.Contains(body, "trial of private repos in alice ended on") ||
		!strings.Contains(body, "or import a public repo") {
		t.Fatalf("private import = %d %s; want the trial's 402", code, body)
	}
	if _, ok := srv.repos.Get(context.Background(), "alice", "small"); ok {
		t.Error("the refused import was registered")
	}
}

// trialOn is the trial switch turned on (settings.PrivateTrial).
func trialOn() bool { return true }
