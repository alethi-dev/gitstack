package views

import (
	"testing"

	"github.com/alethi-dev/gitstack/ui/snaptest"
)

// The org settings page renders the same Plan and billing section as
// /settings (settings_billing.templ) for the org namespace. These goldens pin
// the org variant of every state: the org copy in the header, the seats in
// the plan card, the org's portal route, and the org-only plan-unavailable
// state. Run with -update to regenerate.

func orgBilling(state BillingState) SettingsBillingData {
	return SettingsBillingData{
		Namespace: "acme",
		Org:       true,
		Enabled:   true,
		State:     state,
		Counts:    NamespaceCounts{Seats: CountUsage{Known: true, Used: "3", Limit: "10", Percent: 30}},
	}
}

func TestOrgSettingsBillingSnapshot_Free(t *testing.T) {
	d := orgBilling(BillingState{Tier: "free", ManagedBy: "manual", Seats: 3})
	snaptest.AssertSnapshot(t, renderSettingsBilling(t, d), "org_settings_billing_free.html")
}

func TestOrgSettingsBillingSnapshot_ProStripeActive(t *testing.T) {
	d := orgBilling(BillingState{Tier: "pro", ManagedBy: "stripe", Seats: 3, PeriodEnd: "July 31, 2026", HasCustomer: true})
	snaptest.AssertSnapshot(t, renderSettingsBilling(t, d), "org_settings_billing_pro_stripe.html")
}

func TestOrgSettingsBillingSnapshot_ProInGrace(t *testing.T) {
	d := orgBilling(BillingState{
		Tier: "pro", ManagedBy: "stripe", Seats: 3, PeriodEnd: "July 31, 2026",
		InGrace: true, GraceEnds: "July 31, 2026", HasCustomer: true,
	})
	snaptest.AssertSnapshot(t, renderSettingsBilling(t, d), "org_settings_billing_grace.html")
}

func TestOrgSettingsBillingSnapshot_Manual(t *testing.T) {
	d := orgBilling(BillingState{Tier: "max", ManagedBy: "manual", Seats: 3})
	snaptest.AssertSnapshot(t, renderSettingsBilling(t, d), "org_settings_billing_manual.html")
}

func TestOrgSettingsBillingSnapshot_Disabled(t *testing.T) {
	d := SettingsBillingData{Namespace: "acme", Org: true}
	snaptest.AssertSnapshot(t, renderSettingsBilling(t, d), "org_settings_billing_disabled.html")
}

func TestOrgSettingsBillingSnapshot_PlanUnavailable(t *testing.T) {
	d := orgBilling(BillingState{})
	d.PlanUnavailable = true
	d.Counts.Seats = CountUsage{}
	snaptest.AssertSnapshot(t, renderSettingsBilling(t, d), "org_settings_billing_unavailable.html")
}
