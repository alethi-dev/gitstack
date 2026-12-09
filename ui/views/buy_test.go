package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/snaptest"
	"github.com/alethi-dev/gitstack/ui/theme"
)

// renderBuyFixture renders a representative /buy page (one eligible personal
// namespace, one ineligible org already on Pro, monthly preselected) and
// returns its <main>.
func renderBuyFixture(t *testing.T, themeValue string) []byte {
	t.Helper()

	d := BuyPageData{
		CSRF: "csrf-token",
		Namespaces: []BuyNamespaceOption{
			{Handle: "alice", Kind: "personal", Seats: 1},
			{Handle: "acme", Kind: "org", Seats: 8, Disabled: true},
		},
		SelectedNamespace: "alice",
		SelectedInterval:  "monthly",
	}
	ctx := theme.WithTheme(context.Background(), themeValue)
	var buf bytes.Buffer
	if err := Buy(d).Render(ctx, &buf); err != nil {
		t.Fatalf("render buy page: %v", err)
	}
	// The golden covers the page's own content. The shell and top bar
	// around it are pinned by the console shell snapshots and the navbar
	// tests, so a navbar change does not rewrite this file.
	return []byte(htmltest.Parse(t, buf.String()).One("main").HTML())
}

// TestBuySnapshot pins the page content. Its colors come from CSS tokens, so
// the content is the same markup in both themes and one golden covers them;
// the theme attribute itself lives on the shell (console shell snapshots).
func TestBuySnapshot(t *testing.T) {
	dark := renderBuyFixture(t, theme.Dark)
	if light := renderBuyFixture(t, theme.Light); !bytes.Equal(dark, light) {
		t.Errorf("buy page content differs between themes:\n--- dark ---\n%s\n--- light ---\n%s", dark, light)
	}
	snaptest.AssertSnapshot(t, dark, "buy.html")
}

// TestBuyDisabled pins the billing-disabled rendering: explanatory copy,
// no form, no namespace radios.
func TestBuyDisabled(t *testing.T) {
	d := BuyPageData{CSRF: "csrf-token", Disabled: true}
	var buf bytes.Buffer
	if err := Buy(d).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := buf.String()
	if !bytes.Contains(buf.Bytes(), []byte("Billing is not enabled on this server.")) {
		t.Fatalf("missing disabled copy:\n%s", out)
	}
	if bytes.Contains(buf.Bytes(), []byte(`data-buy-submit`)) {
		t.Fatalf("disabled page should render no submit button:\n%s", out)
	}
	if bytes.Contains(buf.Bytes(), []byte(`data-buy-namespaces`)) {
		t.Fatalf("disabled page should render no namespace picker:\n%s", out)
	}
}

// TestBuyNamespaceRowDisabled pins the "Current plan" label + disabled radio
// for a namespace already on a paid tier.
func TestBuyNamespaceRowDisabled(t *testing.T) {
	var buf bytes.Buffer
	if err := buyNamespaceRow(BuyNamespaceOption{Handle: "acme", Kind: "org", Seats: 8, Disabled: true}, false).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := buf.String()
	if !bytes.Contains(buf.Bytes(), []byte("Current plan")) {
		t.Fatalf("missing Current plan label:\n%s", out)
	}
	if !bytes.Contains(buf.Bytes(), []byte("disabled")) {
		t.Fatalf("radio should be disabled:\n%s", out)
	}
}

// TestBuyNamespaceRowStaffManaged pins that a staff-managed row is disabled
// and gives its own reason rather than "Current plan".
func TestBuyNamespaceRowStaffManaged(t *testing.T) {
	var buf bytes.Buffer
	if err := buyNamespaceRow(BuyNamespaceOption{Handle: "acme", Kind: "org", Seats: 8, Disabled: true, StaffManaged: true}, false).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "Plan managed by GitStack staff") || strings.Contains(out, "Current plan") {
		t.Fatalf("want the staff-managed reason, not Current plan:\n%s", out)
	}
	if !strings.Contains(out, "disabled") {
		t.Fatalf("radio should be disabled:\n%s", out)
	}
}

// TestBuyNamespaceSummary pins the seats + both-interval-total copy for an
// eligible namespace row.
func TestBuyNamespaceSummary(t *testing.T) {
	got := buyNamespaceSummary(BuyNamespaceOption{Seats: 8})
	want := "8 seats, $96/month or $80/month billed annually"
	if got != want {
		t.Errorf("buyNamespaceSummary = %q; want %q", got, want)
	}
	got = buyNamespaceSummary(BuyNamespaceOption{Seats: 1})
	want = "1 seat, $12/month or $10/month billed annually"
	if got != want {
		t.Errorf("buyNamespaceSummary(1 seat) = %q; want %q", got, want)
	}
}

// renderBuy is the shared render-to-string helper for the Enterprise-lead
// cases below, which all assert on substrings rather than snapshots.
func renderBuy(t *testing.T, d BuyPageData) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Buy(d).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render buy page: %v", err)
	}
	return buf.String()
}

// TestBuyEnterpriseLead pins the Enterprise-first shape: the Enterprise
// contact path is the lead element, it names the limit that was hit, and the
// footer contact line does not repeat it. The purchase form is still there
// because acme is paid but alice is not.
func TestBuyEnterpriseLead(t *testing.T) {
	out := renderBuy(t, BuyPageData{
		CSRF: "csrf-token",
		Namespaces: []BuyNamespaceOption{
			{Handle: "alice", Kind: "personal", Seats: 1},
			{Handle: "acme", Kind: "org", Seats: 8, Disabled: true},
		},
		SelectedNamespace:   "alice",
		SelectedInterval:    "monthly",
		EnterpriseLead:      true,
		EnterpriseNamespace: "acme",
		LimitReason:         plans.FeaturePrivateCollaborators,
	})
	for _, want := range []string{
		"data-buy-enterprise-lead",
		"You have reached the number of members your current plan allows access to your private repos.",
		"acme is already on a paid plan",
		"Raise your limits",
		// The form survives: alice is still buyable.
		"data-buy-submit",
		"data-buy-form-heading",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	// The lead card must come BEFORE the purchase form, or it is not a lead.
	if strings.Index(out, "data-buy-enterprise-lead") > strings.Index(out, "data-buy-submit") {
		t.Error("Enterprise card renders after the purchase form; it is meant to lead")
	}
	// The footer line is the thing this replaces, so it must not also appear.
	if strings.Contains(out, "data-buy-max-contact") {
		t.Error("footer Enterprise line still rendered alongside the lead card")
	}
}

// TestBuyEnterpriseLeadHidesUnusableForm pins that a viewer whose namespaces
// are ALL paid gets no purchase form: every radio would be disabled, so
// submitting it posts an empty ns and 404s. That is a dead end of exactly the
// kind the Enterprise lead exists to remove, not a form kept "reachable".
func TestBuyEnterpriseLeadHidesUnusableForm(t *testing.T) {
	out := renderBuy(t, BuyPageData{
		CSRF:           "csrf-token",
		Namespaces:     []BuyNamespaceOption{{Handle: "alice", Kind: "personal", Seats: 1, Disabled: true}},
		EnterpriseLead: true,
		LimitReason:    plans.FeatureRepoLimit,
	})
	if strings.Contains(out, "data-buy-submit") {
		t.Errorf("purchase form rendered with no selectable namespace:\n%s", out)
	}
	if !strings.Contains(out, "data-buy-enterprise-contact") {
		t.Errorf("Enterprise contact link missing:\n%s", out)
	}
}

// TestBuyLimitSentence pins the reason-to-copy mapping, including the one
// entry that is NOT a count cap. namespace_writable is a write freeze
// (storage), and copy that called it a count limit would repeat the false
// "upgrade for more members" wording that had to be removed.
func TestBuyLimitSentence(t *testing.T) {
	for _, tc := range []struct {
		reason plans.Feature
		want   string
	}{
		{plans.FeatureRepoLimit, "This namespace has reached its fair-use repository limit. Email dev@alethi.dev to raise it."},
		{plans.FeaturePrivateCollaborators, "You have reached the number of members your current plan allows access to your private repos."},
		{plans.FeatureNamespaceWritable, "This namespace is over its plan storage quota, so writes to it are paused. Export repos you want to keep, delete repos to get under the limit, or email dev@alethi.dev to raise it."},
		{plans.FeaturePrivateTrial, "The trial of private repos has ended, so they are read-only. Buy a plan to push to them again, or make them public."},
		{"", ""},
	} {
		if got := buyLimitSentence(tc.reason); got != tc.want {
			t.Errorf("buyLimitSentence(%q) = %q; want %q", tc.reason, got, tc.want)
		}
	}
	// The freeze wording must not borrow the count vocabulary.
	freeze := buyLimitSentence(plans.FeatureNamespaceWritable)
	for _, banned := range []string{"number of", "members", "repositories"} {
		if strings.Contains(freeze, banned) {
			t.Errorf("namespace_writable copy claims a count limit (%q): %q", banned, freeze)
		}
	}
}

// TestBuyLimitSentenceRejectsUnknown proves the render side of the untrusted
// -input guard: even a Feature value that never came through
// plans.ParseFeature produces no sentence, and nothing derived from it.
func TestBuyLimitSentenceRejectsUnknown(t *testing.T) {
	for _, junk := range []plans.Feature{
		"member_cap", `<script>alert(1)</script>`, "repo_limit\x00", "REPO_LIMIT",
	} {
		if got := buyLimitSentence(junk); got != "" {
			t.Errorf("buyLimitSentence(%q) = %q; want \"\"", junk, got)
		}
		out := renderBuy(t, BuyPageData{
			CSRF:           "csrf-token",
			Namespaces:     []BuyNamespaceOption{{Handle: "alice", Kind: "personal", Seats: 1, Disabled: true}},
			EnterpriseLead: true,
			LimitReason:    junk,
		})
		if strings.Contains(out, string(junk)) {
			t.Errorf("raw reason %q reached the page:\n%s", junk, out)
		}
		if strings.Contains(out, "data-buy-limit-reason") {
			t.Errorf("unknown reason %q still rendered a limit sentence:\n%s", junk, out)
		}
	}
}

func TestBuySuccessRenders(t *testing.T) {
	d := BuySuccessData{
		CSRF:               "csrf-token",
		Namespace:          "alice",
		NamespaceURL:       "/alice",
		BillingSettingsURL: "/settings/billing",
	}
	var buf bytes.Buffer
	if err := BuySuccess(d).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"Payment received. Your plan activates as soon as Stripe confirms it, usually under a minute.",
		`href="/alice"`,
		`href="/settings/billing"`,
	} {
		if !bytes.Contains(buf.Bytes(), []byte(want)) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}
