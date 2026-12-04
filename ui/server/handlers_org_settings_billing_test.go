package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestOrgSettingsBilling_RendersFreeState wires Options.BillingState to a
// free snapshot and asserts the org settings page renders the upgrade CTA.
func TestOrgSettingsBilling_RendersFreeState(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.BillingState = func(ctx context.Context, ns string) (views.BillingState, error) {
			return views.BillingState{Tier: "free", ManagedBy: "manual", Seats: 1}, nil
		}
	})
	resp := f.get(t, "olivia", "/acme/-/settings")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", resp.StatusCode)
	}
	out := string(body)
	if !strings.Contains(out, `data-billing-state="free"`) || !strings.Contains(out, "/buy?ns=acme") {
		t.Errorf("body missing free-state billing markup: %s", out)
	}
	// The org variant of the shared section: org copy, and the rail line.
	for _, want := range []string{"Plan and usage for the acme namespace.", `id="settings-rail-billing"`} {
		if !strings.Contains(out, want) {
			t.Errorf("body missing %q", want)
		}
	}
}

// TestOrgSettingsBilling_DisabledWhenNoProvider asserts the section renders
// "not enabled" when Options.BillingState is nil, without calling a nil func.
func TestOrgSettingsBilling_DisabledWhenNoProvider(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixture(t)
	resp := f.get(t, "olivia", "/acme/-/settings")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Billing is not enabled on this server.") {
		t.Errorf("body missing disabled copy: %s", body)
	}
}

// TestOrgSettingsBillingPortal_NonAdminIs404 asserts a plain member or an
// outsider gets the same 404 as the rest of the org settings page --
// orgSettingsAccess's existence-hiding posture must cover the new route too.
func TestOrgSettingsBillingPortal_NonAdminIs404(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.StartPortal = func(ctx context.Context, ns, returnURL string) (string, error) {
			t.Fatal("StartPortal must not be called for a non-manager")
			return "", nil
		}
	})
	for _, handle := range []string{"mia", "outsider"} {
		req, _ := http.NewRequest(http.MethodPost, f.base+"/acme/-/settings/billing/portal", nil)
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST as %s: %v", handle, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s POST billing/portal = %d; want 404", handle, resp.StatusCode)
		}
	}
}

// TestOrgSettingsBillingPortal_OwnerAndAdminSucceed asserts both the owner
// and an org admin can open the portal; StartPortal receives the org handle
// and the return URL points back at the org settings page.
func TestOrgSettingsBillingPortal_OwnerAndAdminSucceed(t *testing.T) {
	t.Parallel()
	const portalURL = "https://billing.stripe.com/session/test_org"
	var gotNS, gotReturnURL string
	f := newOrgSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.StartPortal = func(ctx context.Context, ns, returnURL string) (string, error) {
			gotNS, gotReturnURL = ns, returnURL
			return portalURL, nil
		}
	})
	for _, handle := range []string{"olivia", "adam"} {
		loc := f.post(t, handle, "/acme/-/settings/billing/portal", nil)
		if loc != portalURL {
			t.Errorf("%s HX-Redirect = %q; want %q", handle, loc, portalURL)
		}
		if gotNS != "acme" {
			t.Errorf("StartPortal ns = %q; want acme", gotNS)
		}
		if !strings.HasSuffix(gotReturnURL, "/acme/-/settings#billing") {
			t.Errorf("StartPortal returnURL = %q; want suffix /acme/-/settings#billing", gotReturnURL)
		}
	}
}

func TestOrgSettingsBillingPortal_RejectsUntrustedHostBeforeStartingPortal(t *testing.T) {
	t.Parallel()
	called := false
	f := newOrgSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.StartPortal = func(ctx context.Context, ns, returnURL string) (string, error) {
			called = true
			return "https://billing.stripe.com/session/should-not-exist", nil
		}
	})
	req, _ := http.NewRequest(http.MethodPost, f.base+"/acme/-/settings/billing/portal", strings.NewReader(url.Values{}.Encode()))
	req.Host = "attacker.example"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids["olivia"]})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST billing portal: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d; want 204, body=%s", resp.StatusCode, body)
	}
	if called {
		t.Fatal("StartPortal called with an untrusted request host")
	}
	if got := resp.Header.Get("HX-Redirect"); got != "/acme/-/settings?err=portal_failed#billing" {
		t.Fatalf("HX-Redirect = %q; want internal error redirect", got)
	}
}

// TestOrgSettingsBillingPortal_NoCustomerRedirectsWithNotice asserts
// billing.ErrNoBillingCustomer turns into the friendly banner rather than a
// hard error, same as the personal settings billing page.
func TestOrgSettingsBillingPortal_NoCustomerRedirectsWithNotice(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.StartPortal = func(ctx context.Context, ns, returnURL string) (string, error) {
			return "", billing.ErrNoBillingCustomer
		}
	})
	loc := f.post(t, "olivia", "/acme/-/settings/billing/portal", nil)
	if loc != "/acme/-/settings?err=no_customer#billing" {
		t.Fatalf("HX-Redirect = %q; want /acme/-/settings?err=no_customer#billing", loc)
	}
	resp := f.get(t, "olivia", loc)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "No billing account yet. Upgrade first.") {
		t.Errorf("body missing no_customer banner: %s", body)
	}
}

// TestOrgSettings_RendersStorageUsage proves the org settings page carries
// the same storage row as the personal billing page (#229). An org's pool is
// the one a team is most likely to fill, and its owners are the people who
// can act on it.
func TestOrgSettings_RendersStorageUsage(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.BillingState = freeBillingState
		o.NamespaceStorage = func(_ context.Context, ns string) (views.StorageUsage, error) {
			if ns != "acme" {
				t.Errorf("storage measured for %q; want the org namespace", ns)
			}
			return views.StorageUsage{Known: true, Used: "3.0 GiB", Limit: "2.0 GiB", Percent: 100, Over: true}, nil
		}
	})
	resp := f.get(t, "olivia", "/acme/-/settings")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", resp.StatusCode)
	}
	out := string(body)
	for _, want := range []string{"data-storage-usage", "3.0 GiB of 2.0 GiB", "data-storage-over"} {
		if !strings.Contains(out, want) {
			t.Errorf("org settings missing %q: %s", want, out)
		}
	}
}
