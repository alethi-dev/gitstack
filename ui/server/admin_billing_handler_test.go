package server_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// adminBillingFixture is a list with one of everything: acme is past due
// (and so paying too), solo pays on its own, and demo is comped.
func adminBillingFixture() *adminstate.BillingList {
	acme := adminstate.PayingNamespace{
		Namespace: "acme", Org: true, Tier: "pro", Status: "past_due",
		SeatsUsed: 4, Seats: 5,
		PeriodEnd: time.Date(2031, 7, 20, 0, 0, 0, 0, time.UTC),
		GraceEnds: time.Date(2031, 7, 31, 0, 0, 0, 0, time.UTC),
		StripeURL: "https://dashboard.stripe.com/test/customers/cus_acme",
	}
	solo := adminstate.PayingNamespace{
		Namespace: "solo", Tier: "max", Status: "active", SeatsUsed: 1, Seats: 1,
		PeriodEnd: time.Date(2031, 8, 2, 0, 0, 0, 0, time.UTC),
		StripeURL: "https://dashboard.stripe.com/test/customers/cus_solo",
	}
	return &adminstate.BillingList{
		Paying:  []adminstate.PayingNamespace{acme, solo},
		PastDue: []adminstate.PayingNamespace{acme},
		Comped:  []adminstate.CompedNamespace{{Namespace: "demo", Org: true, Tier: "max"}, {Namespace: "friend", Tier: "pro"}},
	}
}

// adminBillingServer is a test server with billing on: list is the
// billing page's read and facts the health snapshot's billing facts.
func adminBillingServer(t *testing.T, list func() (*adminstate.BillingList, error), facts *adminhealth.Billing) (string, server.Options) {
	t.Helper()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminBillingList = func(context.Context) (*adminstate.BillingList, error) { return list() }
		o.AdminBilling = func(context.Context) (*adminhealth.Billing, error) { return facts, nil }
	})
	return hs.URL, opts
}

func adminBillingDoc(t *testing.T, url string, cookie *http.Cookie) htmltest.Node {
	t.Helper()
	resp := getWithCookie(t, url+"/admin/billing", cookie)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/admin/billing status = %d; body=%s", resp.StatusCode, body)
	}
	return htmltest.Parse(t, string(body))
}

// TestAdminBillingRequiresAdmin pins the gate: anonymous and non-admin
// requests 404 like any /admin page, and so does an admin's when billing
// is off (no AdminBillingList provider).
func TestAdminBillingRequiresAdmin(t *testing.T) {
	t.Parallel()
	url, opts := adminBillingServer(t, func() (*adminstate.BillingList, error) { return adminBillingFixture(), nil }, &adminhealth.Billing{})
	_, memberCookie := seedFeedbackUser(t, opts)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	anon, err := http.Get(url + "/admin/billing")
	if err != nil {
		t.Fatal(err)
	}
	anon.Body.Close()
	if anon.StatusCode != http.StatusNotFound {
		t.Errorf("anonymous status = %d; want 404", anon.StatusCode)
	}
	member := getWithCookie(t, url+"/admin/billing", memberCookie)
	member.Body.Close()
	if member.StatusCode != http.StatusNotFound {
		t.Errorf("non-admin status = %d; want 404", member.StatusCode)
	}
	admin := getWithCookie(t, url+"/admin/billing", adminCookie)
	admin.Body.Close()
	if admin.StatusCode != http.StatusOK {
		t.Errorf("admin status = %d; want 200", admin.StatusCode)
	}

	_, off, offOpts := testutil.NewTestServer(t)
	_, offAdmin := seedFeedbackAdmin(t, offOpts)
	resp := getWithCookie(t, off.URL+"/admin/billing", offAdmin)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("admin with billing off status = %d; want 404", resp.StatusCode)
	}
}

// TestAdminBillingSections renders every section from one list: Past due
// with its grace line and Stripe button, the Paying table, and Comped.
func TestAdminBillingSections(t *testing.T) {
	t.Parallel()
	url, opts := adminBillingServer(t, func() (*adminstate.BillingList, error) { return adminBillingFixture(), nil }, &adminhealth.Billing{Paying: 2})
	_, adminCookie := seedFeedbackAdmin(t, opts)
	doc := adminBillingDoc(t, url, adminCookie)

	var order []string
	for _, sec := range doc.All(`[data-settings-section]`) {
		order = append(order, sec.Attr("data-settings-section"))
	}
	if got := strings.Join(order, " "); got != "past-due paying comped" {
		t.Fatalf("sections = %q; want past-due paying comped", got)
	}

	past := doc.One(`#past-due`)
	past.AssertText(`#past-due-title`, "Past due")
	past.AssertText(`[data-admin-aside]`, "1 past due")
	row := past.One(`[data-admin-billing-past-due="acme"]`)
	assertTextHas(t, row, "acme")
	row.Assert(`[data-admin-billing-org]`, `[data-tone="red"]`)
	row.AssertText(`[data-admin-row-sub]`, "Pro, 5 seats. Grace ends Jul 31, 2031.")
	stripe := row.One(`a[data-admin-billing-stripe="acme"]`)
	if stripe.Attr("href") != "https://dashboard.stripe.com/test/customers/cus_acme" || stripe.Attr("target") != "_blank" {
		t.Errorf("Open in Stripe = %s", stripe.HTML())
	}
	assertTextHas(t, stripe, "Open in Stripe")
	stripe.Assert(`svg`)

	paying := doc.One(`#paying`)
	paying.AssertText(`[data-admin-aside]`, "2 paying")
	if got := paying.Count(`tbody tr`); got != 2 {
		t.Fatalf("paying rows = %d; want 2", got)
	}
	acme := paying.One(`[data-admin-billing-paying="acme"]`)
	acme.Assert(`[data-admin-billing-org]`, `[data-admin-billing-tier="pro"]`)
	acme.AssertText(`[data-admin-billing-seats]`, "4 of 5")
	acme.AssertText(`[data-admin-billing-status="past_due"]`, "past due")
	acme.AssertText(`[data-admin-billing-renews]`, "Jul 20, 2031")
	acme.Assert(`a[data-admin-billing-stripe="acme"][href="https://dashboard.stripe.com/test/customers/cus_acme"]`)
	solo := paying.One(`[data-admin-billing-paying="solo"]`)
	solo.AssertNone(`[data-admin-billing-org]`)
	solo.AssertText(`[data-admin-billing-tier="max"]`, "Enterprise")
	solo.AssertText(`[data-admin-billing-status="active"]`, "active")
	solo.AssertText(`[data-admin-billing-seats]`, "1 of 1")

	comped := doc.One(`#comped`)
	comped.AssertText(`[data-admin-aside]`, "2 comped")
	comped.One(`[data-admin-billing-comped="demo"]`).Assert(`[data-admin-billing-org]`, `[data-admin-billing-tier="max"]`)
	friend := comped.One(`[data-admin-billing-comped="friend"]`)
	friend.AssertNone(`[data-admin-billing-org]`)
	friend.AssertText(`[data-admin-billing-tier="pro"]`, "Pro")
}

// TestAdminBillingHidesEmptySections pins that a section with nothing in
// it is left out, that a past-due row without a Stripe customer draws no
// button, and that an empty list is one quiet line.
func TestAdminBillingHidesEmptySections(t *testing.T) {
	t.Parallel()
	only := &adminstate.BillingList{Paying: []adminstate.PayingNamespace{{Namespace: "solo", Tier: "pro", Status: "active", Seats: 1}}}
	url, opts := adminBillingServer(t, func() (*adminstate.BillingList, error) { return only, nil }, &adminhealth.Billing{Paying: 1})
	_, adminCookie := seedFeedbackAdmin(t, opts)
	doc := adminBillingDoc(t, url, adminCookie)
	doc.Assert(`#paying`)
	doc.AssertNone(`#past-due`, `#comped`, `#billing`, `[data-admin-billing-stripe]`)
	doc.AssertText(`[data-admin-billing-paying="solo"] [data-admin-billing-seats]`, "1")
	doc.AssertText(`[data-admin-billing-paying="solo"] [data-admin-billing-renews]`, "-")

	noStripe := &adminstate.BillingList{
		Paying:  []adminstate.PayingNamespace{{Namespace: "acme", Tier: "pro", Status: "past_due"}},
		PastDue: []adminstate.PayingNamespace{{Namespace: "acme", Tier: "pro", Status: "past_due"}},
	}
	url, opts = adminBillingServer(t, func() (*adminstate.BillingList, error) { return noStripe, nil }, &adminhealth.Billing{Paying: 1})
	_, adminCookie = seedFeedbackAdmin(t, opts)
	doc = adminBillingDoc(t, url, adminCookie)
	doc.Assert(`[data-admin-billing-past-due="acme"]`)
	doc.AssertNone(`[data-admin-billing-stripe]`, `#comped`)

	for name, list := range map[string]*adminstate.BillingList{"empty": {}, "nil": nil} {
		url, opts := adminBillingServer(t, func() (*adminstate.BillingList, error) { return list, nil }, &adminhealth.Billing{})
		_, adminCookie := seedFeedbackAdmin(t, opts)
		doc := adminBillingDoc(t, url, adminCookie)
		doc.AssertNone(`#past-due`, `#paying`, `#comped`)
		if got := strings.TrimSpace(doc.One(`#billing p`).Text()); got != "Every namespace is on Free." {
			t.Errorf("%s list: empty line = %q", name, got)
		}
	}

	url, opts = adminBillingServer(t, func() (*adminstate.BillingList, error) { return nil, errors.New("db down") }, nil)
	_, adminCookie = seedFeedbackAdmin(t, opts)
	doc = adminBillingDoc(t, url, adminCookie)
	doc.AssertText(`#billing p`, "Billing could not be read.")
}

// TestAdminBillingRailItem pins the rail: Billing sits between Repos and
// Feedback only with billing on, counts paying namespaces from the health
// snapshot, and turns red with a past-due one.
func TestAdminBillingRailItem(t *testing.T) {
	t.Parallel()
	_, off, offOpts := testutil.NewTestServer(t)
	_, offAdmin := seedFeedbackAdmin(t, offOpts)
	adminOverviewDoc(t, off.URL, offAdmin).AssertNone(`[data-settings-rail-item="billing"]`)

	never := func() (*adminstate.BillingList, error) {
		return nil, errors.New("the rail must not read the billing list")
	}
	url, opts := adminBillingServer(t, never, &adminhealth.Billing{Paying: 3})
	_, adminCookie := seedFeedbackAdmin(t, opts)
	doc := adminOverviewDoc(t, url, adminCookie)
	var keys []string
	for _, it := range doc.All(`nav[aria-label="Admin sections"] [data-settings-rail-item]`) {
		keys = append(keys, it.Attr("data-settings-rail-item"))
	}
	if got := strings.Join(keys, " "); !strings.Contains(got, "repos billing feedback") {
		t.Errorf("rail = %q; want billing between repos and feedback", got)
	}
	doc.Assert(`a[data-settings-rail-item="billing"][href="/admin/billing"]`)
	if got := adminRailStatus(doc, "billing"); got != "all current" {
		t.Errorf("rail Billing = %q; want all current", got)
	}
	if got := adminRailCount(doc, "billing"); got != "3" {
		t.Errorf("rail Billing count = %q; want 3", got)
	}
	doc.AssertNone(`[data-settings-rail-item="billing"] [data-tone="red"]`)

	url, opts = adminBillingServer(t, never, &adminhealth.Billing{Paying: 3, PastDue: []adminhealth.PastDue{{Namespace: "acme", GraceEnds: time.Now().Add(72 * time.Hour)}}})
	_, adminCookie = seedFeedbackAdmin(t, opts)
	resp := getWithCookie(t, url+"/admin/billing", adminCookie)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	doc = htmltest.Parse(t, string(body))
	if got := adminRailStatus(doc, "billing"); got != "1 past due" {
		t.Errorf("rail Billing = %q; want 1 past due", got)
	}
	doc.Assert(`[data-settings-rail-item="billing"][aria-current="page"] [data-tone="red"]`)
}
