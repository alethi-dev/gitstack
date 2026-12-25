package server_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

func mustSeedDemo(t *testing.T, repoRoot string, us *users.PostgresStore, rs *registry.PostgresStore) {
	t.Helper()
	gs := local.New(repoRoot)
	if err := demoseed.Seed(context.Background(), demoseed.Deps{
		Users:   us,
		Repos:   rs,
		Git:     gs,
		Reviews: gs,
	}); err != nil {
		t.Fatalf("demoseed.Seed: %v", err)
	}
}

// TestDemoNamespaceHome_DashboardForAnon proves the demo namespace renders
// the demo user's dashboard to anonymous visitors: the strip saying whose
// home it is, the queue and repo table the tour points at (with a review
// request waiting on the demo user and every seeded repo), an inert import
// button and create form, and the tour launchers.
func TestDemoNamespaceHome_DashboardForAnon(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	mustSeedDemo(t, opts.RepoRoot, opts.Users.(*users.PostgresStore), opts.Repos.(*registry.PostgresStore))

	resp, body := getBody(t, http.DefaultClient, hs.URL+"/demo")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /demo status = %d; want 200", resp.StatusCode)
	}
	for _, want := range []string{
		`data-testid="demo-strip"`,
		`data-tour="demo-repos"`,
		`id="github-import-link" data-tour="demo-import" class="gs-btn gs-btn-secondary" aria-disabled="true"`,
		`id="github-create-card"`,
		`href="?tour=onboarding"`, // Take a tour launcher (relative: starts at this page's step)
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /demo body missing %q", want)
		}
	}
	// A bare /demo opens the Repositories view, listing every seeded repo,
	// with the (empty) Organizations card beside it.
	for _, want := range []string{`id="organizations-card"`, `data-dashboard-view="repos"`, `data-dashboard-repo="demo/acme-pay"`, `data-dashboard-repo="demo/acme-web"`, `data-dashboard-repo="demo/acme-infra"`} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /demo body missing %q", want)
		}
	}
	// The tour opens Reviews, where its queue step points: its first row
	// is the demo user's next step.
	_, tour := getBody(t, http.DefaultClient, hs.URL+"/demo?tour=onboarding&step=1")
	for _, want := range []string{`data-dashboard-view="reviews"`, `data-tour="demo-queue"`, `data-tour="demo-repos"`, `data-dashboard-review-action="primary"`} {
		if !strings.Contains(tour, want) {
			t.Errorf("GET /demo?tour=onboarding body missing %q", want)
		}
	}
	for _, unwanted := range []string{
		`href="/-/import/github"`,
		`data-testid="readonly-banner"`,
		// The demo's rows are static: no live stream.
		`data-dashboard-live`,
		`dashboard-live.js`,
	} {
		if strings.Contains(body, unwanted) {
			t.Errorf("GET /demo body unexpectedly contains %q", unwanted)
		}
	}
}

// A real account holding the handle "demo" on a server that never ran the
// demo seed is not the demo: its home is not shown to everyone as the demo
// user's dashboard, so its private repos stay private.
func TestDemoHandleWithoutSeedIsNotTheDemo(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID: uid, Handle: "demo", DisplayName: "Dee Mo", CreatedAt: "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	testutil.MustRegisterRepo(t, opts, "demo", "secret-plans", uid)

	resp, body := getBody(t, http.DefaultClient, hs.URL+"/demo")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /demo status = %d; want 200", resp.StatusCode)
	}
	for _, unwanted := range []string{"secret-plans", `data-testid="demo-strip"`, `data-tour="demo-repos"`} {
		if strings.Contains(body, unwanted) {
			t.Errorf("GET /demo (an unseeded real account) body contains %q", unwanted)
		}
	}
}

// TestNamespaceHome_NonDemoNoPanelsForAnon is the regression guard: a normal
// namespace must NOT show the import/create panels (or the tour launcher) to a
// non-owner anonymous visitor.
func TestNamespaceHome_NonDemoNoPanelsForAnon(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        uid,
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}

	resp, body := getBody(t, http.DefaultClient, hs.URL+"/alice")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /alice status = %d; want 200", resp.StatusCode)
	}
	for _, unwanted := range []string{
		`data-tour="demo-import"`,
		`data-tour="demo-create"`,
		`id="github-import-link"`,
		`id="github-import-card"`,
		`id="github-create-card"`,
		`data-demo-tour-launch`,
	} {
		if strings.Contains(body, unwanted) {
			t.Errorf("GET /alice body unexpectedly contains %q", unwanted)
		}
	}
}

// TestDemoRepoHome_TourTargetsForAnon proves the demo repo view exposes the
// branches, files, and reviews tour targets plus the launcher to anon visitors.
func TestDemoRepoHome_TourTargetsForAnon(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	mustSeedDemo(t, opts.RepoRoot, opts.Users.(*users.PostgresStore), opts.Repos.(*registry.PostgresStore))

	resp, body := getBody(t, http.DefaultClient, hs.URL+"/demo/acme-pay")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /demo/acme-pay status = %d; want 200", resp.StatusCode)
	}
	for _, want := range []string{
		`data-tour="demo-branches"`,
		`data-tour="demo-files"`,
		`data-tour="demo-reviews"`,
		`href="?tour=onboarding"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /demo/acme-pay body missing %q", want)
		}
	}
}

// TestDemoReviewPage_FakedActionsForAnon proves the demo review page renders the
// illustrative, disabled LGTM/Land/Abandon actions and all review-page tour
// targets for an anonymous visitor.
func TestDemoReviewPage_FakedActionsForAnon(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	mustSeedDemo(t, opts.RepoRoot, opts.Users.(*users.PostgresStore), opts.Repos.(*registry.PostgresStore))

	resp, body := getBody(t, http.DefaultClient, hs.URL+"/demo/acme-pay/reviews/R23/1")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET demo review status = %d; want 200", resp.StatusCode)
	}
	for _, want := range []string{
		`data-tour="demo-stack-nav"`,
		`data-tour="diff"`,
		`data-tour="demo-base"`,
		`data-tour="demo-actions"`,
		`data-action="lgtm" disabled>LGTM</button>`,
		`class="rv-st" disabled`,
		`href="?tour=onboarding"`, // Take a tour launcher present on the review page
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET demo review body missing %q", want)
		}
	}
}
