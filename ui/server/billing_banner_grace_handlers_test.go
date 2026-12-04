package server_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestRepoHome_GraceBanner proves the grace banner renders for the owner
// with the correct date and the personal settings billing link, and never
// renders alongside the read-only banner.
func TestRepoHome_GraceBanner(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		o.NamespaceReadOnlyReason = func(context.Context, string) *billing.ReadOnlyReason { return nil }
		o.NamespaceGrace = func(context.Context, string) (bool, string) { return true, "July 31, 2026" }
	})
	ownerULID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: ownerULID, Handle: "joel", CreatedAt: "2026-07-17T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	testutil.MustRegisterRepo(t, opts, "joel", "site", ownerULID)
	sid := "sid-joel"
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: ownerULID, CSRFToken: "csrf-joel", ExpiresAt: time.Now().Add(time.Hour)})

	resp, body := getWithSession(t, hs.URL, "/joel/site", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200, body=%s", resp.StatusCode, body)
	}
	if !containsAll(body,
		`data-testid="grace-banner"`,
		"We could not charge your payment method. Your Pro plan stays active until July 31, 2026.",
		`href="/settings#billing"`,
		"data-grace-update-payment",
	) {
		t.Errorf("owner should see the grace banner: %s", body)
	}
	if containsAll(body, `data-testid="readonly-banner"`) {
		t.Errorf("grace and read-only should never render together: %s", body)
	}
}

// TestRepoHome_GraceBanner_SiteAdminOnForeignPersonalNamespace proves the gap
// closed alongside #187's review: canActOnBillingBanner lets a site admin
// act on any namespace, including someone else's PERSONAL namespace, but
// /{ns}/-/settings 404s for a personal handle (orgSettingsAccess is
// org-only) so there is no reachable billing page for ns. The banner still
// renders its informational copy but omits the "Update payment" link/button
// rather than pointing at a dead end.
func TestRepoHome_GraceBanner_SiteAdminOnForeignPersonalNamespace(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		o.NamespaceReadOnlyReason = func(context.Context, string) *billing.ReadOnlyReason { return nil }
		o.NamespaceGrace = func(context.Context, string) (bool, string) { return true, "July 31, 2026" }
	})
	ownerULID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: ownerULID, Handle: "joel", CreatedAt: "2026-07-17T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add owner: %v", err)
	}
	adminULID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: adminULID, Handle: "root", IsAdmin: true, CreatedAt: "2026-07-17T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add admin: %v", err)
	}
	testutil.MustRegisterRepo(t, opts, "joel", "site", ownerULID)
	// Public so the admin's request reaches handleRepoHome regardless of any
	// admin-read-bypass nuance -- banner content, not repo readability, is
	// what this test pins.
	if err := opts.Repos.SetVisibility(context.Background(), "joel", "site", registry.VisibilityPublic); err != nil {
		t.Fatalf("SetVisibility: %v", err)
	}
	sid := "sid-root"
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: adminULID, CSRFToken: "csrf-root", ExpiresAt: time.Now().Add(time.Hour)})

	resp, body := getWithSession(t, hs.URL, "/joel/site", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200, body=%s", resp.StatusCode, body)
	}
	if !containsAll(body,
		`data-testid="grace-banner"`,
		"We could not charge your payment method. Your Pro plan stays active until July 31, 2026.",
	) {
		t.Errorf("site admin should still see the grace banner's informational text: %s", body)
	}
	if containsAll(body, "data-grace-update-payment") {
		t.Errorf("site admin viewing a foreign personal namespace has no reachable billing page and should see no Update payment link: %s", body)
	}
}

// TestRepoHome_GraceBannerFromNamespaceGrace proves the banner reads its
// two fields through NamespaceGrace when it is wired, and never builds the
// settings page's whole BillingState for them.
func TestRepoHome_GraceBannerFromNamespaceGrace(t *testing.T) {
	t.Parallel()
	stateReads := 0
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		o.NamespaceReadOnlyReason = func(context.Context, string) *billing.ReadOnlyReason { return nil }
		o.BillingState = func(context.Context, string) (views.BillingState, error) {
			stateReads++
			return views.BillingState{}, nil
		}
		o.NamespaceGrace = func(context.Context, string) (bool, string) { return true, "July 31, 2026" }
	})
	ownerULID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: ownerULID, Handle: "joel", CreatedAt: "2026-07-17T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	testutil.MustRegisterRepo(t, opts, "joel", "site", ownerULID)
	sid := "sid-joel"
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: ownerULID, CSRFToken: "csrf-joel", ExpiresAt: time.Now().Add(time.Hour)})

	resp, body := getWithSession(t, hs.URL, "/joel/site", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200, body=%s", resp.StatusCode, body)
	}
	if !containsAll(body, `data-testid="grace-banner"`, "Your Pro plan stays active until July 31, 2026.") {
		t.Errorf("owner should see the grace banner: %s", body)
	}
	if stateReads != 0 {
		t.Errorf("the repo home built BillingState %d times for the banner", stateReads)
	}
}
