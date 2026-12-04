package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
)

func renderAdminBilling(t *testing.T, d AdminBillingData) htmltest.Node {
	t.Helper()
	var buf bytes.Buffer
	head := AdminHeader{Rail: []SettingsRailItem{{Key: "billing", Label: "Billing", Href: "/admin/billing", Status: "1 past due", Tone: ToneRed}}}
	if err := AdminBillingPage(head, d).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return htmltest.Parse(t, buf.String())
}

func adminBillingSections(doc htmltest.Node) string {
	var keys []string
	for _, sec := range doc.All(`[data-settings-section]`) {
		keys = append(keys, sec.Attr("data-settings-section"))
	}
	return strings.Join(keys, " ")
}

// TestAdminBillingPageSections pins the page's sections: each shows only
// with something in it, in order, and an empty page is one quiet line.
func TestAdminBillingPageSections(t *testing.T) {
	pastDue := AdminBillingPastDue{Namespace: "acme", Org: true, Sub: "Pro, 4 seats. Grace ends Dec 6.", StripeURL: "https://dashboard.stripe.com/customers/cus_1"}
	paying := AdminBillingPaying{Namespace: "acme", Org: true, Tier: "pro", Seats: "4 of 5", Status: "past_due", StatusLabel: "past due", Renews: "Dec 1", StripeURL: "https://dashboard.stripe.com/customers/cus_1"}
	comped := AdminBillingComped{Namespace: "demo", Tier: "max"}

	for _, tc := range []struct {
		name string
		data AdminBillingData
		want string
	}{
		{"all", AdminBillingData{PastDue: []AdminBillingPastDue{pastDue}, Paying: []AdminBillingPaying{paying}, Comped: []AdminBillingComped{comped}}, "past-due paying comped"},
		{"paying only", AdminBillingData{Paying: []AdminBillingPaying{paying}}, "paying"},
		{"comped only", AdminBillingData{Comped: []AdminBillingComped{comped}}, "comped"},
		{"empty", AdminBillingData{}, "billing"},
		{"unavailable", AdminBillingData{Unavailable: true, Comped: []AdminBillingComped{comped}}, "billing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := renderAdminBilling(t, tc.data)
			if got := adminBillingSections(doc); got != tc.want {
				t.Errorf("sections = %q; want %q", got, tc.want)
			}
		})
	}

	doc := renderAdminBilling(t, AdminBillingData{})
	doc.AssertText(`#billing p`, "Every namespace is on Free.")
	doc = renderAdminBilling(t, AdminBillingData{Unavailable: true})
	doc.AssertText(`#billing p`, "Billing could not be read.")
}

// TestAdminBillingPageRows pins what each row carries: the org chip, the
// past-due line and its Stripe button, the plan and status chips (amber
// when not active), and the Paying table's Stripe link.
func TestAdminBillingPageRows(t *testing.T) {
	doc := renderAdminBilling(t, AdminBillingData{
		PastDue:      []AdminBillingPastDue{{Namespace: "acme", Org: true, Sub: "Pro, 4 seats. Grace ends Dec 6.", StripeURL: "https://stripe.test/cus_1"}, {Namespace: "solo", Sub: "Pro, 1 seat. Grace ends Dec 9."}},
		PastDueAside: "2 past due",
		Paying: []AdminBillingPaying{
			{Namespace: "acme", Org: true, Tier: "pro", Seats: "4 of 5", Status: "past_due", StatusLabel: "past due", Renews: "Dec 1", StripeURL: "https://stripe.test/cus_1"},
			{Namespace: "big", Tier: "max", Seats: "1 of 1", Status: "active", StatusLabel: "active", Renews: "Dec 20"},
		},
		PayingAside: "2 paying",
		Comped:      []AdminBillingComped{{Namespace: "demo", Org: true, Tier: "max"}},
		CompedAside: "1 comped",
	})

	doc.AssertText(`#past-due [data-admin-aside]`, "2 past due")
	acme := doc.One(`[data-admin-billing-past-due="acme"]`)
	acme.Assert(`[data-tone="red"]`, `[data-admin-billing-org]`)
	acme.AssertText(`[data-admin-row-sub]`, "Pro, 4 seats. Grace ends Dec 6.")
	btn := acme.One(`a[data-admin-billing-stripe="acme"]`)
	if btn.Attr("href") != "https://stripe.test/cus_1" || btn.Attr("target") != "_blank" || btn.Attr("rel") != "noopener" {
		t.Errorf("Open in Stripe = %s", btn.HTML())
	}
	btn.Assert(`svg[stroke="currentColor"]`)
	solo := doc.One(`[data-admin-billing-past-due="solo"]`)
	solo.AssertNone(`[data-admin-billing-org]`, `a`)

	doc.AssertText(`#paying [data-admin-aside]`, "2 paying")
	doc.Assert(`#paying th .sr-only`)
	row := doc.One(`[data-admin-billing-paying="acme"]`)
	row.AssertText(`[data-admin-billing-tier="pro"]`, "Pro")
	if cls := row.One(`[data-admin-billing-tier]`).Attr("class"); !strings.Contains(cls, "text-console-blue") {
		t.Errorf("Pro chip class = %q; want blue", cls)
	}
	status := row.One(`[data-admin-billing-status="past_due"]`)
	if cls := status.Attr("class"); !strings.Contains(cls, "text-console-amber") || !strings.Contains(cls, "rounded-[3px]") {
		t.Errorf("past due status chip class = %q; want an amber square chip", cls)
	}
	row.Assert(`a[data-admin-billing-stripe="acme"][target="_blank"]`)
	big := doc.One(`[data-admin-billing-paying="big"]`)
	big.AssertText(`[data-admin-billing-tier="max"]`, "Enterprise")
	if cls := big.One(`[data-admin-billing-status="active"]`).Attr("class"); strings.Contains(cls, "amber") {
		t.Errorf("active status chip class = %q; want neutral", cls)
	}
	big.AssertNone(`a[data-admin-billing-stripe]`, `[data-admin-billing-org]`)

	doc.AssertText(`#comped [data-admin-aside]`, "1 comped")
	demo := doc.One(`[data-admin-billing-comped="demo"]`)
	demo.Assert(`[data-admin-billing-org]`)
	demo.AssertText(`[data-admin-billing-tier="max"]`, "Enterprise")

	doc.Assert(`[data-settings-rail-item="billing"][aria-current="page"]`)
	if strings.ContainsAny(doc.Text(), "–—") {
		t.Error("billing page text has an en or em dash")
	}
}
