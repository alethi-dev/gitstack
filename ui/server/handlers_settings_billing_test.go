package server_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestSettingsBilling_AnonymousRedirectsToLogin(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Get(hs.URL + "/settings")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d; want 302", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/login?next=%2Fsettings" {
		t.Errorf("Location = %q", loc)
	}
}

// TestSettingsBilling_DisabledWhenNoProvider asserts a server with billing
// disabled entirely (Options.BillingState nil, matching an install with no
// Stripe secret key) renders the "not enabled" copy rather than calling a
// nil func.
func TestSettingsBilling_DisabledWhenNoProvider(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	u, sid := seedInviteUser(t, opts, "joel", false)
	_ = u
	resp, body := getWithSession(t, hs.URL, "/settings", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200, body=%s", resp.StatusCode, body)
	}
	if !containsAll(body, "Billing is not enabled on this server.") {
		t.Errorf("body missing disabled copy: %s", body)
	}
}

// TestSettingsBilling_RendersFreeState wires Options.BillingState to a free,
// no-customer snapshot and asserts the upgrade CTA renders.
func TestSettingsBilling_RendersFreeState(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.BillingState = func(ctx context.Context, ns string) (views.BillingState, error) {
			return views.BillingState{Tier: "free", ManagedBy: "manual", Seats: 1}, nil
		}
	})
	_, sid := seedInviteUser(t, opts, "joel", false)
	resp, body := getWithSession(t, hs.URL, "/settings", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200, body=%s", resp.StatusCode, body)
	}
	if !containsAll(body, "data-billing-free", "Up to 3 members on private repos. Public repos are free.", "Upgrade to Pro", "/buy?ns=joel") {
		t.Errorf("body missing free-state markup: %s", body)
	}
}

// TestSettingsBillingPortal_AnonymousRedirectsToLogin covers the POST
// route's own auth check (independent of the GET page's).
func TestSettingsBillingPortal_AnonymousRedirectsToLogin(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Post(hs.URL+"/settings/billing/portal", "application/x-www-form-urlencoded", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d; want 302", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/login?next=%2Fsettings" {
		t.Errorf("Location = %q", loc)
	}
}

// TestSettingsBillingPortal_NoCustomerRedirectsWithNotice asserts
// billing.ErrNoBillingCustomer from StartPortal turns into the friendly
// "upgrade first" banner rather than a hard error.
func TestSettingsBillingPortal_NoCustomerRedirectsWithNotice(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.StartPortal = func(ctx context.Context, ns, returnURL string) (string, error) {
			return "", billing.ErrNoBillingCustomer
		}
	})
	_, sid := seedInviteUser(t, opts, "joel", false)
	// currentUser's CSRF token: seedInviteUser sets "csrf-joel".
	resp, _ := postForm(t, hs.URL, "/settings/billing/portal", sid, "csrf-joel", url.Values{}, true)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d; want 204", resp.StatusCode)
	}
	loc := resp.Header.Get("HX-Redirect")
	if loc != "/settings?err=no_customer#billing" {
		t.Fatalf("HX-Redirect = %q; want /settings?err=no_customer#billing", loc)
	}
	_, body := getWithSession(t, hs.URL, loc, sid)
	if !containsAll(body, "No billing account yet. Upgrade first.") {
		t.Errorf("body missing no_customer banner: %s", body)
	}
}

// TestSettingsBillingPortal_SuccessRedirectsToStripe asserts a live portal
// URL from StartPortal comes back as an HX-Redirect straight to Stripe.
func TestSettingsBillingPortal_SuccessRedirectsToStripe(t *testing.T) {
	t.Parallel()
	const portalURL = "https://billing.stripe.com/session/test_abc"
	var gotReturnURL string
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.StartPortal = func(ctx context.Context, ns, returnURL string) (string, error) {
			if ns != "joel" {
				t.Errorf("StartPortal ns = %q; want joel", ns)
			}
			gotReturnURL = returnURL
			return portalURL, nil
		}
	})
	_, sid := seedInviteUser(t, opts, "joel", false)
	resp, _ := postForm(t, hs.URL, "/settings/billing/portal", sid, "csrf-joel", url.Values{}, true)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d; want 204", resp.StatusCode)
	}
	if got := resp.Header.Get("HX-Redirect"); got != portalURL {
		t.Fatalf("HX-Redirect = %q; want %q", got, portalURL)
	}
	if want := hs.URL + "/settings#billing"; gotReturnURL != want {
		t.Fatalf("StartPortal returnURL = %q; want %q", gotReturnURL, want)
	}
}

func TestSettingsBillingPortal_RejectsUntrustedHostWithoutPublicURL(t *testing.T) {
	t.Parallel()
	called := false
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.StartPortal = func(ctx context.Context, ns, returnURL string) (string, error) {
			called = true
			return "https://billing.stripe.com/session/should-not-exist", nil
		}
	})
	_, sid := seedInviteUser(t, opts, "joel", false)

	resp, body := postFormWithHost(t, hs.URL, "/settings/billing/portal", sid, "csrf-joel", url.Values{}, true, "attacker.example")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d; want 204, body=%s", resp.StatusCode, body)
	}
	if called {
		t.Fatal("StartPortal called with an untrusted request host")
	}
	if got := resp.Header.Get("HX-Redirect"); got != "/settings?err=internal#billing" {
		t.Fatalf("HX-Redirect = %q; want internal error redirect", got)
	}
}

func TestSettingsBillingPortal_UsesConfiguredPublicURL(t *testing.T) {
	t.Parallel()
	const portalURL = "https://billing.stripe.com/session/test_configured"
	var gotReturnURL string
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.PublicURL = "https://gitstack.example/"
		o.StartPortal = func(ctx context.Context, ns, returnURL string) (string, error) {
			gotReturnURL = returnURL
			return portalURL, nil
		}
	})
	_, sid := seedInviteUser(t, opts, "joel", false)

	resp, body := postFormWithHost(t, hs.URL, "/settings/billing/portal", sid, "csrf-joel", url.Values{}, true, "attacker.example")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d; want 204, body=%s", resp.StatusCode, body)
	}
	if gotReturnURL != "https://gitstack.example/settings#billing" {
		t.Fatalf("StartPortal returnURL = %q", gotReturnURL)
	}
	if got := resp.Header.Get("HX-Redirect"); got != portalURL {
		t.Fatalf("HX-Redirect = %q; want %q", got, portalURL)
	}
}

// containsAll asserts every substring is present in body.
func containsAll(body string, substrs ...string) bool {
	for _, s := range substrs {
		if !strings.Contains(body, s) {
			return false
		}
	}
	return true
}

// TestSettingsBilling_RendersStorageUsage proves the storage seam reaches the
// rendered page (#229): a web-only user frozen on storage can now read the
// number from the console instead of inferring it from a failed git push.
func TestSettingsBilling_RendersStorageUsage(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.BillingState = func(context.Context, string) (views.BillingState, error) {
			return views.BillingState{Tier: "free", ManagedBy: "manual", Seats: 1}, nil
		}
		o.NamespaceStorage = func(context.Context, string) (views.StorageUsage, error) {
			return views.StorageUsage{Known: true, Used: "3.0 GiB", Limit: "2.0 GiB", Percent: 100, Over: true}, nil
		}
	})
	_, sid := seedInviteUser(t, opts, "joel", false)
	resp, body := getWithSession(t, hs.URL, "/settings", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200, body=%s", resp.StatusCode, body)
	}
	if !containsAll(body, "data-storage-usage", "3.0 GiB of 2.0 GiB", "data-storage-over") {
		t.Errorf("billing page does not show storage usage: %s", body)
	}
}

// TestSettingsBilling_StorageErrorShowsNoRow pins the fail-quiet contract: a
// measurement that could not be completed renders NO storage row. The gate
// reads the same failure as zero bytes (which permits the push); a page
// cannot borrow that answer, because "0 B of 2.0 GiB" would send the user to
// delete nothing while the volume is full.
func TestSettingsBilling_StorageErrorShowsNoRow(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.BillingState = func(context.Context, string) (views.BillingState, error) {
			return views.BillingState{Tier: "free", ManagedBy: "manual", Seats: 1}, nil
		}
		o.NamespaceStorage = func(context.Context, string) (views.StorageUsage, error) {
			// Partial total alongside an error, exactly what a canceled or
			// half-readable namespace rollup returns.
			return views.StorageUsage{Known: true, Used: "12.0 MiB", Limit: "2.0 GiB"}, errors.New("rollup incomplete")
		}
	})
	_, sid := seedInviteUser(t, opts, "joel", false)
	resp, body := getWithSession(t, hs.URL, "/settings", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200, body=%s", resp.StatusCode, body)
	}
	if containsAll(body, "data-storage-usage") {
		t.Errorf("a failed measurement must render no storage row: %s", body)
	}
	if containsAll(body, "12.0 MiB") {
		t.Errorf("a partial total must never reach the page: %s", body)
	}
}

// TestSettingsBilling_NoStorageSeamShowsNoRow covers a deployment with no
// storage seam wired at all: same outcome as a failed measurement, no row.
func TestSettingsBilling_NoStorageSeamShowsNoRow(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.BillingState = func(context.Context, string) (views.BillingState, error) {
			return views.BillingState{Tier: "free", ManagedBy: "manual", Seats: 1}, nil
		}
	})
	_, sid := seedInviteUser(t, opts, "joel", false)
	resp, body := getWithSession(t, hs.URL, "/settings", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200, body=%s", resp.StatusCode, body)
	}
	if containsAll(body, "data-storage-usage") {
		t.Errorf("no storage seam should mean no storage row: %s", body)
	}
}
