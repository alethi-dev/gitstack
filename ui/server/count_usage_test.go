package server_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestSettingsBilling_RendersCountUsage proves the count seam reaches the
// rendered personal billing page (#241). Before this, a namespace at its repo
// ceiling learned about it from a 402 on the create form and nowhere else.
func TestSettingsBilling_RendersCountUsage(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		o.BillingState = func(context.Context, string) (views.BillingState, error) {
			return views.BillingState{Tier: "free", ManagedBy: "manual", Seats: 1}, nil
		}
		o.NamespaceCounts = func(_ context.Context, ns string) views.NamespaceCounts {
			if ns != "joel" {
				t.Errorf("counts read for %q; want the caller's own namespace", ns)
			}
			return views.NamespaceCounts{
				Repos:   views.CountUsage{Known: true, Used: "5", Limit: "5", Percent: 100, AtLimit: true, Enforced: true},
				Members: views.CountUsage{Known: true, Used: "2", Limit: "3", Percent: 66, Enforced: true},
			}
		}
	})
	_, sid := seedInviteUser(t, opts, "joel", false)
	resp, body := getWithSession(t, hs.URL, "/settings/billing", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200, body=%s", resp.StatusCode, body)
	}
	if !containsAll(body, `data-count-usage="repos"`, "5 of 5", `data-count-usage="members"`, "2 of 3") {
		t.Errorf("billing page does not show count usage: %s", body)
	}
	// The handler's job is the SEAM, not the copy: the right namespace was
	// asked, and the rail at its ceiling carried its note element through.
	// The sentence itself is pinned in views.TestCountLimitNotes_EnforcedCopy.
	if !containsAll(body, `data-count-limit="repos"`) {
		t.Errorf("the repo rail reached its ceiling but carried no limit note: %s", body)
	}
	// And the rendered page carries none of the freeze vocabulary
	// views.CountUsage's rule bans on this surface.
	for _, banned := range []string{"read-only", "read only"} {
		if strings.Contains(strings.ToLower(body), banned) {
			t.Errorf("count rows must never claim the namespace is read-only: %s", body)
		}
	}
}

// TestSettingsBilling_NoCountSeamShowsNoRows covers a deployment with no count
// seam wired: the page looks exactly as it did before #241 rather than
// claiming a namespace owns zero repos.
func TestSettingsBilling_NoCountSeamShowsNoRows(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		o.BillingState = func(context.Context, string) (views.BillingState, error) {
			return views.BillingState{Tier: "free", ManagedBy: "manual", Seats: 1}, nil
		}
	})
	_, sid := seedInviteUser(t, opts, "joel", false)
	resp, body := getWithSession(t, hs.URL, "/settings/billing", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200, body=%s", resp.StatusCode, body)
	}
	if containsAll(body, "data-count-usage") {
		t.Errorf("no count seam should mean no count rows: %s", body)
	}
}

// TestOrgSettings_RendersCountUsage proves the org settings page carries the
// same two rows, and that the seat figure in the Members header picks up its
// ceiling from the same seam.
//
// The Members and Seats figures here differ on purpose: 12 accounts can reach
// the org's private repos while 4 rows sit in its membership table. Two gates,
// two populations, one shared cap; see collabQuotaExceeded's block comment.
func TestOrgSettings_RendersCountUsage(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.BillingState = freeBillingState
		o.NamespaceCounts = func(_ context.Context, ns string) views.NamespaceCounts {
			if ns != "acme" {
				t.Errorf("counts read for %q; want the org namespace", ns)
			}
			return views.NamespaceCounts{
				Repos:   views.CountUsage{Known: true, Used: "12", Limit: "200", Percent: 6, Enforced: true},
				Members: views.CountUsage{Known: true, Used: "12", Limit: "10", Percent: 100, AtLimit: true, Enforced: true},
				Seats:   views.CountUsage{Known: true, Used: "4", Limit: "10", Percent: 40, Enforced: true},
			}
		}
	})
	resp := f.get(t, "olivia", "/acme/-/settings")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", resp.StatusCode)
	}
	out := string(body)
	for _, want := range []string{
		`data-count-usage="repos"`, "12 of 200",
		`data-count-usage="members"`, "12 of 10", `data-count-limit="members"`,
		"data-org-seat-count>4 of 10<",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("org settings missing %q: %s", want, out)
		}
	}
}

// TestOrgSettings_SeatFigureFallsBackWithoutTheSeam pins the unwired
// deployment: the seat figure this page has always shown survives, without a
// ceiling it has no way to look up.
func TestOrgSettings_SeatFigureFallsBackWithoutTheSeam(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixtureWithOptions(t, nil)
	resp := f.get(t, "olivia", "/acme/-/settings")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", resp.StatusCode)
	}
	out := string(body)
	if !strings.Contains(out, "data-org-seat-count>") || strings.Contains(out, "data-org-seat-count>unavailable<") {
		t.Errorf("org settings lost its seat figure without the counts seam: %s", out)
	}
	if strings.Contains(out, "data-org-seat-limit") {
		t.Errorf("a seat figure with no ceiling cannot be at one: %s", out)
	}
}

// TestOrgSettings_FailedSeatReadRendersUnavailable pins the case the
// fallback used to swallow. The seam IS wired and the seat read failed,
// so Seats arrives unknown; the page must say so rather than re-reading
// the same store and printing whatever the second attempt returns. The
// fixture org has three members, so a fallback firing here would render
// a bare "3" with no ceiling, beside an add-member form whose gate never
// agreed to it.
func TestOrgSettings_FailedSeatReadRendersUnavailable(t *testing.T) {
	t.Parallel()
	f := newOrgSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.BillingState = freeBillingState
		o.NamespaceCounts = func(context.Context, string) views.NamespaceCounts {
			return views.NamespaceCounts{
				Repos: views.CountUsage{Known: true, Used: "2", Limit: "200", Percent: 1, Enforced: true},
				// Seats zero value: CountByOrg failed.
			}
		}
	})
	resp := f.get(t, "olivia", "/acme/-/settings")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	out := string(body)
	if !strings.Contains(out, "data-org-seat-count>unavailable<") {
		t.Errorf("a failed seat read must render unavailable: %s", out)
	}
	if strings.Contains(out, "data-org-seat-count>3<") {
		t.Errorf("the fallback re-read the store and printed a seat count with no ceiling: %s", out)
	}
	if !strings.Contains(out, `data-count-usage="repos"`) {
		t.Errorf("one failed rail must not blank the others: %s", out)
	}
}

// freeBillingState is a BillingState seam reporting a Free plan: the usage
// rows only render once billing is enabled, as on /settings.
func freeBillingState(context.Context, string) (views.BillingState, error) {
	return views.BillingState{Tier: "free", ManagedBy: "manual"}, nil
}
