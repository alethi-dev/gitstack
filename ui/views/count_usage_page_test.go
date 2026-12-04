package views

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// TestSettingsBilling_RendersCountRows proves the rows are actually mounted on
// the personal billing page, not merely renderable in isolation, and that an
// unwired seam leaves the page exactly as it was before #241 rather than
// showing a pair of zeroes.
func TestSettingsBilling_RendersCountRows(t *testing.T) {
	d := SettingsBillingData{
		Namespace: "joel",
		Enabled:   true,
		State:     BillingState{Tier: "free", ManagedBy: "manual", Seats: 1},
		Counts: NamespaceCounts{
			Repos:   CountUsage{Known: true, Used: "5", Limit: "5", Percent: 100, AtLimit: true, Enforced: true},
			Members: CountUsage{Known: true, Used: "2", Limit: "3", Percent: 66, Enforced: true},
			// A personal namespace has no seat rail; it must not appear even
			// when the seam somehow hands one over.
			Seats: CountUsage{Known: true, Used: "9", Limit: "3", Percent: 100, AtLimit: true, Enforced: true},
		},
	}
	html := string(renderSettingsBilling(t, d))
	for _, want := range []string{
		`data-count-usage="repos"`, "5 of 5", `data-count-limit="repos"`,
		`data-count-usage="members"`, "2 of 3",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("/settings/billing missing %q\n--- HTML ---\n%s", want, html)
		}
	}
	if strings.Contains(html, `data-count-usage="seats"`) {
		t.Errorf("/settings/billing must not show a seat rail: a personal namespace has no org members\n--- HTML ---\n%s", html)
	}

	d.Counts = NamespaceCounts{}
	if html := string(renderSettingsBilling(t, d)); strings.Contains(html, "data-count-usage") {
		t.Errorf("/settings/billing should omit both rows when the counts are unknown\n--- HTML ---\n%s", html)
	}
}

func renderOrgSettingsPage(t *testing.T, d OrgSettingsData) string {
	t.Helper()
	var buf bytes.Buffer
	if err := OrgSettings(d, "csrf-token-xyz").Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

// TestOrgSettings_RendersCountRows proves the org namespace gets the same two
// rows. An org is where both ceilings actually bite.
func TestOrgSettings_RendersCountRows(t *testing.T) {
	html := renderOrgSettingsPage(t, OrgSettingsData{
		Handle:      "acme",
		DisplayName: "Acme Inc",
		Members:     OrgMembersData{Org: "acme", Seats: CountUsage{Known: true, Used: "4", Limit: "10", Enforced: true}},
		Billing: SettingsBillingData{
			Namespace: "acme",
			Org:       true,
			Enabled:   true,
			State:     BillingState{Tier: "pro", ManagedBy: "stripe", Seats: 4},
			Counts: NamespaceCounts{
				Repos:   CountUsage{Known: true, Used: "12", Limit: "200", Percent: 6, Enforced: true},
				Members: CountUsage{Known: true, Used: "10", Limit: "10", Percent: 100, AtLimit: true, Enforced: true},
			},
		},
	})
	for _, want := range []string{
		`data-count-usage="repos"`, "12 of 200",
		`data-count-usage="members"`, "10 of 10", `data-count-limit="members"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("org settings missing %q\n--- HTML ---\n%s", want, html)
		}
	}
}

// TestOrgSettings_SeatFigureCarriesItsCeiling covers the seat rail, which does
// NOT get a row of its own: the seat figure sits in the Members header with
// its denominator, and at the ceiling the add form gives way to the refusal
// callout instead of printing the number twice.
//
// The seat count is a DIFFERENT population from the Members row above it (org
// membership rows versus accounts with private-repo access), which is why they
// stay two figures under one shared cap rather than being folded together.
func TestOrgSettings_SeatFigureCarriesItsCeiling(t *testing.T) {
	html := renderOrgSettingsPage(t, OrgSettingsData{
		Handle: "acme",
		Members: OrgMembersData{
			Org:       "acme",
			Seats:     CountUsage{Known: true, Used: "3", Limit: "3", Percent: 100, AtLimit: true, Enforced: true},
			SeatLimit: true,
		},
	})
	for _, want := range []string{
		"data-org-seat-count>3 of 3<",
		// The at-the-limit callout replaces the add form.
		"data-org-seat-limit",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("org seat figure missing %q\n--- HTML ---\n%s", want, html)
		}
	}
}

// TestOrgSettings_UnknownSeatCountIsNotZero pins the honest answer to a failed
// membership read: the muted "unavailable" the plan tier already uses. A "0"
// there would tell an org with members that it has none.
func TestOrgSettings_UnknownSeatCountIsNotZero(t *testing.T) {
	html := renderOrgSettingsPage(t, OrgSettingsData{Handle: "acme"})
	if !strings.Contains(html, "data-org-seat-count>unavailable<") {
		t.Errorf("unknown seat count did not render as unavailable\n--- HTML ---\n%s", html)
	}
	if strings.Contains(html, "data-org-seat-count>0<") {
		t.Errorf("a seat count the server could not read must never render as 0\n--- HTML ---\n%s", html)
	}
	if strings.Contains(html, "data-org-seat-limit") {
		t.Errorf("a count with no figure cannot be at a ceiling\n--- HTML ---\n%s", html)
	}
}
