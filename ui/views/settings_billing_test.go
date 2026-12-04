package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/snaptest"
)

// renderSettingsBilling renders the Plan and billing section of /settings
// for d and returns the trimmed HTML, used both by the snapshot tests below
// and by the substring assertions elsewhere in the package.
func renderSettingsBilling(t *testing.T, d SettingsBillingData) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := settingsBillingSection(d).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return bytes.TrimSpace(buf.Bytes())
}

// The five lifecycle states pinned by golden snapshots (acceptance
// criteria: "each lifecycle state renders correctly: free,
// pro-stripe-active, pro-in-grace, manual, disabled"). Run with -update to
// (re)generate testdata/snapshots/settings_billing_*.html; review the diff
// before accepting a change.

func TestSettingsBillingSnapshot_Free(t *testing.T) {
	d := SettingsBillingData{
		Namespace: "joel",
		Enabled:   true,
		State:     BillingState{Tier: "free", ManagedBy: "manual", Seats: 1},
	}
	snaptest.AssertSnapshot(t, renderSettingsBilling(t, d), "settings_billing_free.html")
}

func TestSettingsBillingSnapshot_ProStripeActive(t *testing.T) {
	d := SettingsBillingData{
		Namespace: "joel",
		Enabled:   true,
		State: BillingState{
			Tier: "pro", ManagedBy: "stripe", Seats: 1,
			PeriodEnd: "July 31, 2026", HasCustomer: true,
		},
	}
	snaptest.AssertSnapshot(t, renderSettingsBilling(t, d), "settings_billing_pro_stripe.html")
}

func TestSettingsBillingSnapshot_ProInGrace(t *testing.T) {
	d := SettingsBillingData{
		Namespace: "joel",
		Enabled:   true,
		State: BillingState{
			Tier: "pro", ManagedBy: "stripe", Seats: 1, PeriodEnd: "July 31, 2026",
			InGrace: true, GraceEnds: "July 31, 2026", HasCustomer: true,
		},
	}
	snaptest.AssertSnapshot(t, renderSettingsBilling(t, d), "settings_billing_grace.html")
}

func TestSettingsBillingSnapshot_Manual(t *testing.T) {
	d := SettingsBillingData{
		Namespace: "joel",
		Enabled:   true,
		State:     BillingState{Tier: "max", ManagedBy: "manual", Seats: 1},
	}
	snaptest.AssertSnapshot(t, renderSettingsBilling(t, d), "settings_billing_manual.html")
}

func TestSettingsBillingSnapshot_Disabled(t *testing.T) {
	d := SettingsBillingData{Namespace: "joel", Enabled: false}
	snaptest.AssertSnapshot(t, renderSettingsBilling(t, d), "settings_billing_disabled.html")
}

// TestSettingsBillingErrorBanner asserts the ?err= banner renders above the
// card regardless of lifecycle state.
func TestSettingsBillingErrorBanner(t *testing.T) {
	d := SettingsBillingData{
		Namespace: "joel",
		Enabled:   true,
		State:     BillingState{Tier: "free", ManagedBy: "manual", Seats: 1},
		Error:     "No billing account yet. Upgrade first.",
	}
	out := string(renderSettingsBilling(t, d))
	if !strings.Contains(out, "No billing account yet. Upgrade first.") {
		t.Errorf("body missing error banner: %s", out)
	}
	if !strings.Contains(out, "data-billing-error") {
		t.Errorf("body missing data-billing-error marker: %s", out)
	}
}

// TestSettingsUsageRows_MeterColors pins the meter rule: blue normally,
// amber at 90% or at the limit, red when over, and no meter at all on an
// unlimited tier.
func TestSettingsUsageRows_MeterColors(t *testing.T) {
	d := SettingsBillingData{
		SyncResets: "Oct 1",
		Counts: NamespaceCounts{
			Repos:   CountUsage{Known: true, Used: "34", Limit: "100", Percent: 34},
			Members: CountUsage{Known: true, Used: "9", Limit: "10", Percent: 90},
			SyncOps: CountUsage{Known: true, Used: "10,000", Limit: "10k", Percent: 100, AtLimit: true},
		},
		Storage: StorageUsage{Known: true, Used: "1.3 GiB", Limit: "1.0 GiB", Percent: 100, Over: true},
	}
	rows := SettingsUsageRows(d)
	want := map[string]SettingsTone{"repos": ToneBlue, "members": ToneAmber, "storage": ToneRed, "sync": ToneAmber}
	if len(rows) != len(want) {
		t.Fatalf("rows = %+v; want 4", rows)
	}
	for _, r := range rows {
		if r.Tone != want[r.Key] {
			t.Errorf("%s tone = %s; want %s", r.Key, r.Tone, want[r.Key])
		}
	}
	if rows[1].Note != "You always count as one." || rows[1].NoteTone != ToneGray {
		t.Errorf("members below the limit keeps its subtitle: %+v", rows[1])
	}
	if rows[3].Note != "At the plan limit for this month. It resets on Oct 1." {
		t.Errorf("sync at the limit (unenforced) note = %q", rows[3].Note)
	}

	d.Counts.SyncOps = CountUsage{Known: true, Used: "18,420", Limit: "200k", Percent: 9}
	if got := SettingsUsageRows(d)[3]; got.Note != "This month, resets Oct 1." || got.Figure != "18,420 of 200k" || got.Tone != ToneBlue {
		t.Errorf("sync row = %+v", got)
	}

	d.Counts.Repos = CountUsage{Known: true, Used: "34"}
	html := string(renderSettingsBilling(t, SettingsBillingData{Enabled: true, State: BillingState{Tier: "max"}, Counts: d.Counts}))
	if !strings.Contains(html, "No limit") {
		t.Errorf("unlimited repos row should say No limit\n%s", html)
	}
}

// TestSettingsBilling_OwnedOrgsPanel pins the panel: one row per owned org
// with its actions, and no panel at all without owned orgs.
func TestSettingsBilling_OwnedOrgsPanel(t *testing.T) {
	d := SettingsBillingData{
		Namespace: "joel", Enabled: true, State: BillingState{Tier: "free"},
		Orgs: []SettingsOwnedOrg{
			{Handle: "acme", Tier: "Pro", Line: "4 of 10 seats, renews November 2, 2026", LineTone: ToneGray},
			{Handle: "side", Tier: "Free", Line: "3 of 3 members, at the limit", LineTone: ToneAmber, Upgrade: true},
			{Handle: "shop", Tier: "Pro", Line: "Payment failed, active until October 12, 2026", LineTone: ToneRed, UpdatePayment: true},
		},
	}
	html := string(renderSettingsBilling(t, d))
	for _, want := range []string{
		"Organizations you own", `data-owned-org="acme"`, "4 of 10 seats, renews November 2, 2026",
		`href="/buy?ns=side"`, `hx-post="/shop/-/settings/billing/portal"`, "Update payment",
		`href="/acme/-/settings"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("orgs panel missing %q", want)
		}
	}
	d.Orgs = nil
	if html := string(renderSettingsBilling(t, d)); strings.Contains(html, "data-billing-orgs") {
		t.Error("orgs panel rendered with no owned orgs")
	}
}

// TestSettingsBilling_ReadOnlyCallout: the read-only copy appears only when
// the namespace is really frozen, not merely over its storage cap.
func TestSettingsBilling_ReadOnlyCallout(t *testing.T) {
	d := SettingsBillingData{
		Namespace: "joel", Enabled: true, State: BillingState{Tier: "free"},
		Storage: StorageUsage{Known: true, Used: "1.3 GiB", Limit: "1.0 GiB", Percent: 100, Over: true},
	}
	if html := string(renderSettingsBilling(t, d)); strings.Contains(html, "data-billing-readonly") {
		t.Error("read-only callout shown for a namespace that is not frozen")
	}
	d.ReadOnly = true
	if html := string(renderSettingsBilling(t, d)); !strings.Contains(html, "so repos are read only") {
		t.Error("read-only callout missing for a frozen namespace")
	}
}
