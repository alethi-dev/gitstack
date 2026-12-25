package httpapi

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// TestAdminStatusProvider pins the shared assembly the JSON endpoint and the
// UI stat providers both read: entity counts from adminstate plus the
// process-scoped health facts.
func TestAdminStatusProvider(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	rep, err := srv.AdminStatus(context.Background())
	if err != nil {
		t.Fatalf("AdminStatus: %v", err)
	}
	if rep.Repos != 1 || rep.Users != 2 {
		t.Errorf("counts = %d repos / %d users; want 1/2", rep.Repos, rep.Users)
	}
	if rep.Version == "" {
		t.Error("version is empty")
	}
	if rep.GitHubRateRemaining != -1 {
		t.Errorf("github quota = %d; want -1 (unknown, no provider wired)", rep.GitHubRateRemaining)
	}
}

// TestAdminHealthStatus pins the typed mapping the admin console's health
// roll-up reads: counts and quota carry over from the shared AdminStatus
// assembly, and the reconcile check is marked disabled with no inbound poller.
func TestAdminHealthStatus(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	st, err := srv.AdminHealthStatus(context.Background())
	if err != nil {
		t.Fatalf("AdminHealthStatus: %v", err)
	}
	if st.Repos != 1 || st.Users != 2 {
		t.Errorf("counts = %d repos / %d users; want 1/2", st.Repos, st.Users)
	}
	if st.GitHubRemaining != -1 {
		t.Errorf("github remaining = %d; want -1 (unknown)", st.GitHubRemaining)
	}
	if st.ReconcileEnabled || !st.ReconcileLastRun.IsZero() {
		t.Errorf("reconcile = enabled %v last %v; want disabled and never run without a poller", st.ReconcileEnabled, st.ReconcileLastRun)
	}
	if st.DiskTotalBytes == 0 {
		t.Error("disk total is zero; want the data volume's size")
	}
}

// TestAdminProvidersDisabledWithoutAdminDB pins the unwired posture: every
// provider reports errAdminDisabled rather than nil-panicking, which is what
// lets the UI render an empty state.
func TestAdminProvidersDisabledWithoutAdminDB(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	ctx := context.Background()
	if _, err := srv.AdminStatus(ctx); !errors.Is(err, errAdminDisabled) {
		t.Errorf("AdminStatus err = %v; want errAdminDisabled", err)
	}
	if _, err := srv.AdminListUsers(ctx); !errors.Is(err, errAdminDisabled) {
		t.Errorf("AdminListUsers err = %v; want errAdminDisabled", err)
	}
	if _, err := srv.AdminUserDetail(ctx, "root"); !errors.Is(err, errAdminDisabled) {
		t.Errorf("AdminUserDetail err = %v; want errAdminDisabled", err)
	}
	if _, err := srv.AdminListRepos(ctx); !errors.Is(err, errAdminDisabled) {
		t.Errorf("AdminListRepos err = %v; want errAdminDisabled", err)
	}
	if _, err := srv.AdminRepoDetail(ctx, "a", "b"); !errors.Is(err, errAdminDisabled) {
		t.Errorf("AdminRepoDetail err = %v; want errAdminDisabled", err)
	}
	if _, err := srv.AdminActivity(ctx); !errors.Is(err, errAdminDisabled) {
		t.Errorf("AdminActivity err = %v; want errAdminDisabled", err)
	}
	if _, err := srv.AdminHealthStatus(ctx); !errors.Is(err, errAdminDisabled) {
		t.Errorf("AdminHealthStatus err = %v; want errAdminDisabled", err)
	}
}

func TestAdminSignupCapacityFacts(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	sc := srv.AdminSignupCapacityFacts(context.Background())
	if sc.Mode != "open" {
		t.Errorf("mode = %q; want open (empty mode is gate-open)", sc.Mode)
	}
	// No OAuth client wired: an arbitrary visitor cannot sign up.
	if sc.Open {
		t.Error("signups open = true; want false with no OAuth client")
	}
	if sc.Cap != 0 {
		t.Errorf("cap = %d; want 0 (no cap set)", sc.Cap)
	}
}

// TestAdminSignupCapacityFactsWithCap pins that the configured cap and mode
// carry through.
func TestAdminSignupCapacityFactsWithCap(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	srv.cfg.Auth.SignupUserCap = 50
	srv.cfg.Auth.SignupMode = "allowlist"
	sc := srv.AdminSignupCapacityFacts(context.Background())
	if sc.Cap != 50 || sc.Mode != "allowlist" {
		t.Errorf("facts = %+v; want cap 50, mode allowlist", sc)
	}
}

// TestAdminUserInvitesProvider pins the shared invites assembly against the
// same fixture the JSON endpoint uses.
func TestAdminUserInvitesProvider(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	ctx := context.Background()
	rep, err := srv.AdminUserInvites(ctx, "root")
	if err != nil {
		t.Fatalf("AdminUserInvites: %v", err)
	}
	// root is an admin: unlimited invites, none issued yet.
	if !rep.Unlimited {
		t.Error("root should have unlimited invites")
	}
	if rep.Sent != 0 || len(rep.Rows) != 0 {
		t.Errorf("fresh fixture invites = %+v; want none issued", rep)
	}
	if _, err := srv.AdminUserInvites(ctx, "nobody"); !errors.Is(err, adminstate.ErrUserNotFound) {
		t.Errorf("unknown handle err = %v; want ErrUserNotFound", err)
	}
}

// The admin console reads the failing catch-up count from the same gauge
// server_health does; without the gauge (git mode) it is 0, and a gauge
// that cannot answer leaves it at 0 rather than fail the page.
func TestAdminHealthStatusReviewCatchup(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	ctx := context.Background()
	if st, err := srv.AdminHealthStatus(ctx); err != nil || st.ReviewCatchupFailing != 0 {
		t.Fatalf("git mode: %+v, %v", st, err)
	}
	srv.WithReviewCatchupGauge(func(context.Context) (int, error) { return 2, nil })
	if st, err := srv.AdminHealthStatus(ctx); err != nil || st.ReviewCatchupFailing != 2 {
		t.Errorf("with 2 failing: %d, %v", st.ReviewCatchupFailing, err)
	}
	srv.WithReviewCatchupGauge(func(context.Context) (int, error) { return 0, errors.New("down") })
	if st, err := srv.AdminHealthStatus(ctx); err != nil || st.ReviewCatchupFailing != 0 {
		t.Errorf("gauge down: %d, %v", st.ReviewCatchupFailing, err)
	}
}

// TestAdminHealthStatusNamesReservedNamespaces: a repo from before its
// namespace was reserved for the server's routes is named for the admin
// console's warning; with none, nothing is.
func TestAdminHealthStatusNamesReservedNamespaces(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	st, err := srv.AdminHealthStatus(context.Background())
	if err != nil || len(st.ReservedNamespaces) != 0 {
		t.Fatalf("reserved = %v, %v; want none", st.ReservedNamespaces, err)
	}
	srv.repos.(*registry.PostgresStore).SeedForTest(registry.Repo{ID: repotest.ID("og", "cards"), Namespace: "og", Name: "cards",
		OwnerULID: adminUser().ULID, CreatedAt: "2026-06-10T00:00:00Z", Visibility: registry.VisibilityPublic})
	st, err = srv.AdminHealthStatus(context.Background())
	if err != nil || strings.Join(st.ReservedNamespaces, ",") != "og/cards" {
		t.Fatalf("reserved = %v, %v; want og/cards", st.ReservedNamespaces, err)
	}
}
